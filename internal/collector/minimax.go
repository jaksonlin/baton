package collector

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type minimaxSource struct{}

func (minimaxSource) Name() string { return "minimax" }

func (minimaxSource) DiscoverDirs(opts Options) []string {
	var candidates []string
	candidates = append(candidates, opts.ExtraDirs["minimax"]...)
	if !opts.DisableDefaultHomeDiscovery {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, ".minimax"))
		}
		candidates = append(candidates, discoverWSLSubdirs(opts.WSLDistros, ".minimax")...)
	}
	return ExistingDirs(candidates)
}

func (minimaxSource) CollectDir(dir string, _ Options, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	return CollectMiniMax(dir, cursors)
}

// CollectMiniMax incrementally collects turns from a MiniMax Agent directory (~/.minimax).
func CollectMiniMax(minimaxDir string, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	if cursors == nil {
		cursors = &CursorState{Sessions: map[string]CursorEntry{}}
	}
	dbPath := resolveMiniMaxDBPath(minimaxDir)
	if dbPath == "" {
		return nil, nil, nil
	}

	sizeTag, modUnix, ok := sqliteFileFingerprint(dbPath)
	if !ok {
		return nil, nil, nil
	}
	fpKey := "minimax-db:" + dbPath
	if prev, exists := cursors.Sessions[fpKey]; exists && prev.FileSize == sizeTag && prev.ModTimeUnix == modUnix {
		return nil, nil, nil
	}

	db, cleanup, err := openSQLiteSnapshot(dbPath)
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()

	type mmSession struct {
		id          string
		workspace   string
		updatedAtMs int64
	}
	sessRows, err := db.Query(`
		SELECT session_id, COALESCE(workspace_dir, ''), COALESCE(updated_at_ms, 0)
		FROM local_runtime_sessions
		WHERE (parent_session_id IS NULL OR parent_session_id = '')
		  AND COALESCE(archived, 0) = 0
		ORDER BY updated_at_ms ASC
	`)
	if err != nil {
		return nil, nil, fmt.Errorf("minimax query sessions: %w", err)
	}
	var sessions []mmSession
	sessMap := make(map[string]mmSession)
	for sessRows.Next() {
		var s mmSession
		if err := sessRows.Scan(&s.id, &s.workspace, &s.updatedAtMs); err != nil {
			_ = sessRows.Close()
			return nil, nil, fmt.Errorf("minimax scan session: %w", err)
		}
		sessions = append(sessions, s)
		sessMap[s.id] = s
	}
	if err := sessRows.Err(); err != nil {
		_ = sessRows.Close()
		return nil, nil, fmt.Errorf("minimax session rows: %w", err)
	}
	_ = sessRows.Close()

	if len(sessions) == 0 {
		return nil, map[string]CursorEntry{
			fpKey: {FileSize: sizeTag, ModTimeUnix: modUnix},
		}, nil
	}

	msgRows, err := db.Query(`
		SELECT session_id, role, COALESCE(turn_id, ''), COALESCE(created_at_ms, 0), data_json
		FROM local_runtime_message_rows
		WHERE source = 'api' AND role IN ('user', 'assistant')
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, nil, fmt.Errorf("minimax query messages: %w", err)
	}
	type mmMsg struct {
		role      string
		turnID    string
		text      string
		createdMs int64
	}
	msgsBySession := make(map[string][]mmMsg)
	for msgRows.Next() {
		var sessID, role, turnID, dataJSON string
		var createdMs int64
		if err := msgRows.Scan(&sessID, &role, &turnID, &createdMs, &dataJSON); err != nil {
			_ = msgRows.Close()
			return nil, nil, fmt.Errorf("minimax scan message: %w", err)
		}
		if _, ok := sessMap[sessID]; !ok {
			continue
		}
		var payload struct {
			MsgType    int    `json:"msg_type"`
			MsgContent string `json:"msg_content"`
		}
		if err := json.Unmarshal([]byte(dataJSON), &payload); err != nil {
			continue
		}
		if payload.MsgType != 1 {
			continue
		}
		text := strings.TrimSpace(payload.MsgContent)
		if text == "" {
			continue
		}
		msgsBySession[sessID] = append(msgsBySession[sessID], mmMsg{
			role:      role,
			turnID:    turnID,
			text:      text,
			createdMs: createdMs,
		})
	}
	if err := msgRows.Err(); err != nil {
		_ = msgRows.Close()
		return nil, nil, fmt.Errorf("minimax message rows: %w", err)
	}
	_ = msgRows.Close()

	gitCache := make(map[string]gitCacheEntry)
	updates := map[string]CursorEntry{
		fpKey: {FileSize: sizeTag, ModTimeUnix: modUnix},
	}
	var out []CollectedTurn

	for _, sess := range sessions {
		msgs := msgsBySession[sess.id]
		if len(msgs) == 0 {
			continue
		}
		sessKey := "minimax:" + dbPath + "::" + sess.id
		prevSeq := cursors.Sessions[sessKey].LastTurnSeq
		branch, changed := cachedGitContext(gitCache, sess.workspace)

		var turnSeq int64
		var curUser, curTurnID string
		var assistantParts []string
		var turnCreatedMs int64

		flushTurn := func() {
			if strings.TrimSpace(curUser) == "" || len(assistantParts) == 0 {
				return
			}
			turnSeq++
			if turnSeq > prevSeq {
				out, _ = appendTurnIfValid(
					out, "minimax", sess.id, turnSeq,
					sess.workspace, branch, changed,
					curUser, strings.Join(assistantParts, "\n\n"),
					turnCreatedMs, sess.updatedAtMs/1000,
				)
			}
		}

		for _, msg := range msgs {
			switch msg.role {
			case "user":
				flushTurn()
				curUser = msg.text
				curTurnID = msg.turnID
				assistantParts = nil
				turnCreatedMs = msg.createdMs
			case "assistant":
				if curUser == "" {
					continue
				}
				if curTurnID != "" && msg.turnID != "" && msg.turnID != curTurnID {
					continue
				}
				if len(assistantParts) == 0 || assistantParts[len(assistantParts)-1] != msg.text {
					assistantParts = append(assistantParts, msg.text)
				}
				if msg.createdMs > turnCreatedMs {
					turnCreatedMs = msg.createdMs
				}
			}
		}
		flushTurn()

		if turnSeq > prevSeq {
			updates[sessKey] = CursorEntry{
				LastTurnSeq: turnSeq,
				FileSize:    sizeTag,
				ModTimeUnix: modUnix,
			}
		}
	}

	return out, updates, nil
}

func resolveMiniMaxDBPath(dir string) string {
	for _, cand := range []string{
		filepath.Join(dir, "v2", "sqlite", "runtime-state.sqlite"),
		filepath.Join(dir, "runtime-state.sqlite"),
	} {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}
