package collector

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type agConvMeta struct {
	workspace  string
	isSubagent bool
}

type agEvent struct {
	StepIndex int               `json:"step_index"`
	Source    string            `json:"source"`
	Type      string            `json:"type"`
	Status    string            `json:"status"`
	CreatedAt string            `json:"created_at"`
	Content   string            `json:"content"`
	ToolCalls []json.RawMessage `json:"tool_calls"`
}

// CollectAntigravity incrementally reads Antigravity brain transcripts and filters out tool-output noise.
func CollectAntigravity(agDir string, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	agDir = strings.TrimSpace(agDir)
	if agDir == "" {
		return nil, nil, nil
	}
	if _, err := os.Stat(agDir); errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}

	metaMap := loadAntigravityMeta(filepath.Join(agDir, "conversation_summaries.db"))
	pattern := filepath.Join(agDir, "brain", "*", ".system_generated", "logs", "transcript.jsonl")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return nil, nil, err
	}

	gitCache := make(map[string]gitCacheEntry)
	updates := make(map[string]CursorEntry)
	var turns []CollectedTurn

	for _, path := range files {
		sessionID := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
		meta := metaMap[sessionID]
		if meta.isSubagent {
			continue
		}

		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		key := "antigravity:" + sessionID
		var prev CursorEntry
		if cursors != nil {
			prev = cursors.Sessions[key]
		}
		if prev.FileSize == info.Size() && prev.ModTimeUnix == info.ModTime().UnixNano() {
			continue
		}

		parsed, maxSeq, err := parseAntigravityTranscript(path, sessionID, meta.workspace, prev.LastTurnSeq, gitCache)
		if err != nil {
			continue
		}
		turns = append(turns, parsed...)
		updates[key] = CursorEntry{
			LastTurnSeq: maxSeq,
			FileSize:    info.Size(),
			ModTimeUnix: info.ModTime().UnixNano(),
		}
	}
	return turns, updates, nil
}

func loadAntigravityMeta(dbPath string) map[string]agConvMeta {
	out := make(map[string]agConvMeta)
	if _, err := os.Stat(dbPath); err != nil {
		return out
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return out
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, _ = db.Exec("PRAGMA busy_timeout=2000;")
	_, _ = db.Exec("PRAGMA query_only=ON;")

	rows, err := db.Query(`SELECT conversation_id, workspace_uris, parent_conversation_id FROM conversation_summaries`)
	if err != nil {
		return out
	}
	defer rows.Close()

	for rows.Next() {
		var convID, urisJSON, parentID string
		if err := rows.Scan(&convID, &urisJSON, &parentID); err != nil {
			continue
		}
		ws := ""
		var uris []string
		if json.Unmarshal([]byte(urisJSON), &uris) == nil && len(uris) > 0 {
			if p := FileURIToPath(uris[0]); p != "" {
				ws = p
			} else {
				ws = uris[0]
			}
		}
		out[convID] = agConvMeta{
			workspace:  ws,
			isSubagent: strings.TrimSpace(parentID) != "",
		}
	}
	return out
}

func parseAntigravityTranscript(path, sessionID, workspace string, lastTurnSeq int64, gitCache map[string]gitCacheEntry) ([]CollectedTurn, int64, error) {
	var out []CollectedTurn
	var turnSeq int64
	var pendingUser string
	var pendingAssistant string
	var pendingTime time.Time

	branch, changedFiles := cachedGitContext(gitCache, workspace)

	flush := func() {
		if pendingUser == "" || pendingAssistant == "" {
			return
		}
		turnSeq++
		if turnSeq > lastTurnSeq {
			ts := pendingTime
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			out = append(out, CollectedTurn{
				SourceIDE:     "antigravity",
				SessionID:     sessionID,
				TurnSeq:       turnSeq,
				Workspace:     workspace,
				GitBranch:     branch,
				ChangedFiles:  changedFiles,
				UserText:      pendingUser,
				AssistantText: pendingAssistant,
				CreatedAt:     ts,
			})
		}
		pendingUser = ""
		pendingAssistant = ""
		pendingTime = time.Time{}
	}

	err := readLines(path, func(line []byte) error {
		var ev agEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil
		}
		switch ev.Type {
		case "USER_INPUT":
			flush()
			userTxt := extractAntigravityUserText(ev.Content)
			if userTxt == "" {
				return nil
			}
			pendingUser = userTxt
			pendingAssistant = ""
			if t, err := time.Parse(time.RFC3339Nano, ev.CreatedAt); err == nil {
				pendingTime = t.UTC()
			}
		case "PLANNER_RESPONSE":
			if pendingUser == "" {
				return nil
			}
			if ev.Status != "" && ev.Status != "DONE" {
				return nil
			}
			txt := strings.TrimSpace(ev.Content)
			if txt == "" {
				return nil
			}
			pendingAssistant = txt
			if t, err := time.Parse(time.RFC3339Nano, ev.CreatedAt); err == nil {
				pendingTime = t.UTC()
			}
			if len(ev.ToolCalls) == 0 {
				flush()
			}
		}
		return nil
	})
	if err != nil {
		return nil, lastTurnSeq, err
	}
	if turnSeq < lastTurnSeq {
		turnSeq = lastTurnSeq
	}
	return out, turnSeq, nil
}

func extractAntigravityUserText(raw string) string {
	if inner, ok := extractTagBody(raw, "<USER_REQUEST>", "</USER_REQUEST>"); ok {
		return inner
	}
	return strings.TrimSpace(raw)
}
