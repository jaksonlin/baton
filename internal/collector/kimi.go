package collector

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type kimiSource struct{}

func (kimiSource) Name() string { return "kimi" }

func (kimiSource) DiscoverDirs(opts Options) []string {
	var candidates []string
	candidates = append(candidates, opts.ExtraDirs["kimi"]...)
	if !opts.DisableDefaultHomeDiscovery {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, ".kimi-code"))
		}
		candidates = append(candidates, discoverWSLSubdirs(opts.WSLDistros, ".kimi-code")...)
	}
	return ExistingDirs(candidates)
}

func (kimiSource) CollectDir(dir string, opts Options, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	return CollectKimi(dir, cursors, opts.AllowTrailingFinal)
}

// CollectKimi incrementally collects main-agent turns from ~/.kimi-code.
func CollectKimi(kimiDir string, cursors *CursorState, allowTrailingFinal bool) ([]CollectedTurn, map[string]CursorEntry, error) {
	if cursors == nil {
		cursors = &CursorState{Sessions: map[string]CursorEntry{}}
	}
	sessionsDir := filepath.Join(kimiDir, "sessions")
	if info, err := os.Stat(sessionsDir); err != nil || !info.IsDir() {
		return nil, nil, nil
	}

	sessionWorkDirs := loadKimiSessionIndex(filepath.Join(kimiDir, "session_index.jsonl"))
	wsRoots := loadKimiWorkspaces(filepath.Join(kimiDir, "workspaces.json"))

	var wireFiles []string
	_ = filepath.WalkDir(sessionsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		slash := filepath.ToSlash(path)
		if strings.HasSuffix(slash, "/agents/main/wire.jsonl") {
			wireFiles = append(wireFiles, path)
		}
		return nil
	})
	if len(wireFiles) == 0 {
		return nil, nil, nil
	}

	gitCache := make(map[string]gitCacheEntry)
	updates := make(map[string]CursorEntry)
	var out []CollectedTurn

	for _, wirePath := range wireFiles {
		st, err := os.Stat(wirePath)
		if err != nil {
			continue
		}
		curKey := "kimi:" + wirePath
		prev, hasPrev := cursors.Sessions[curKey]
		if hasPrev && prev.FileSize == st.Size() && prev.ModTimeUnix == st.ModTime().Unix() {
			continue
		}

		// wirePath = <kimiDir>/sessions/<wsKey>/session_<id>/agents/main/wire.jsonl
		sessionDir := filepath.Dir(filepath.Dir(filepath.Dir(wirePath)))
		wsKey := filepath.Base(filepath.Dir(sessionDir))
		sessionFolder := filepath.Base(sessionDir)
		sessionID := strings.TrimPrefix(sessionFolder, "session_")

		workspace := sessionWorkDirs[sessionID]
		if workspace == "" {
			workspace = sessionWorkDirs[sessionFolder]
		}
		if workspace == "" {
			workspace = wsRoots[wsKey]
		}
		branch, changed := cachedGitContext(gitCache, workspace)

		turns, maxSeq, err := parseKimiWire(wirePath, sessionID, workspace, branch, changed, prev.LastTurnSeq, st.ModTime().Unix(), allowTrailingFinal)
		if err != nil {
			continue
		}
		out = append(out, turns...)
		if maxSeq > prev.LastTurnSeq || !hasPrev {
			lastSeq := maxSeq
			if lastSeq < prev.LastTurnSeq {
				lastSeq = prev.LastTurnSeq
			}
			updates[curKey] = CursorEntry{
				LastTurnSeq: lastSeq,
				FileSize:    st.Size(),
				ModTimeUnix: st.ModTime().Unix(),
			}
		}
	}

	return out, updates, nil
}

func parseKimiWire(
	wirePath, sessionID, workspace, branch string,
	changed []string,
	afterSeq, fallbackModUnix int64,
	allowTrailingFinal bool,
) ([]CollectedTurn, int64, error) {
	var turns []CollectedTurn
	var turnSeq int64
	var curUser string
	var assistantParts []string
	var curTimeMs int64

	flush := func() {
		if strings.TrimSpace(curUser) == "" || len(assistantParts) == 0 {
			curUser = ""
			assistantParts = nil
			return
		}
		turnSeq++
		if turnSeq > afterSeq {
			turns, _ = appendTurnIfValid(
				turns, "kimi", sessionID, turnSeq,
				workspace, branch, changed,
				curUser, strings.Join(assistantParts, "\n\n"),
				curTimeMs, fallbackModUnix,
			)
		}
		curUser = ""
		assistantParts = nil
	}

	err := readLines(wirePath, func(line []byte) error {
		var ev struct {
			Type      string `json:"type"`
			Time      any    `json:"time"`
			Timestamp any    `json:"timestamp"`
			TS        any    `json:"ts"`
			Input     []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"input"`
			Message struct {
				Message struct {
					Role    string `json:"role"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"message"`
			} `json:"message"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil
		}
		evMs := parseFlexibleTimestampMs(ev.Time)
		if evMs == 0 {
			evMs = parseFlexibleTimestampMs(ev.Timestamp)
		}
		if evMs == 0 {
			evMs = parseFlexibleTimestampMs(ev.TS)
		}
		switch ev.Type {
		case "turn.prompt":
			flush()
			var parts []string
			for _, in := range ev.Input {
				if in.Type == "text" {
					if t := strings.TrimSpace(in.Text); t != "" {
						parts = append(parts, t)
					}
				}
			}
			curUser = strings.Join(parts, "\n")
			curTimeMs = evMs
		case "agent.message.appended":
			if curUser == "" || ev.Message.Message.Role != "assistant" {
				return nil
			}
			var msgTexts []string
			for _, c := range ev.Message.Message.Content {
				if c.Type == "text" {
					if t := strings.TrimSpace(c.Text); t != "" {
						msgTexts = append(msgTexts, t)
					}
				}
			}
			if len(msgTexts) > 0 {
				assistantParts = append(assistantParts, strings.Join(msgTexts, "\n"))
				if evMs > curTimeMs {
					curTimeMs = evMs
				}
			}
		case "turn.ended", "prompt.completed":
			if evMs > curTimeMs {
				curTimeMs = evMs
			}
			flush()
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if allowTrailingFinal {
		flush()
	}
	return turns, turnSeq, nil
}

func loadKimiSessionIndex(path string) map[string]string {
	out := make(map[string]string)
	_ = readLines(path, func(line []byte) error {
		var row struct {
			SessionID    string `json:"sessionId"`
			SessionIDAlt string `json:"session_id"`
			ID           string `json:"id"`
			WorkDir      string `json:"workDir"`
			WorkDirAlt   string `json:"work_dir"`
			Workspace    string `json:"workspace"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			return nil
		}
		sid := firstNonEmpty(row.SessionID, row.SessionIDAlt, row.ID)
		wd := firstNonEmpty(row.WorkDir, row.WorkDirAlt, row.Workspace)
		if sid != "" && wd != "" {
			out[sid] = wd
		}
		return nil
	})
	return out
}

func loadKimiWorkspaces(path string) map[string]string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Workspaces map[string]struct {
			Root string `json:"root"`
		} `json:"workspaces"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	out := make(map[string]string, len(doc.Workspaces))
	for k, v := range doc.Workspaces {
		if v.Root != "" {
			out[k] = v.Root
		}
	}
	return out
}

func parseFlexibleTimestampMs(v any) int64 {
	switch x := v.(type) {
	case float64:
		if x <= 0 {
			return 0
		}
		if x > 1_000_000_000_000 {
			return int64(x)
		}
		return int64(x * 1000)
	case string:
		x = strings.TrimSpace(x)
		if x == "" {
			return 0
		}
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return parseFlexibleTimestampMs(float64(n))
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if t, err := time.Parse(layout, x); err == nil {
				return t.UnixMilli()
			}
		}
	}
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
