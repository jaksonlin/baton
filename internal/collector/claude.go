package collector

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type claudeSource struct{}

func (claudeSource) Name() string { return "claude" }

func (claudeSource) DiscoverDirs(opts Options) []string {
	var candidates []string
	candidates = append(candidates, opts.ExtraDirs["claude"]...)
	if !opts.DisableDefaultHomeDiscovery {
		if envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); envDir != "" {
			candidates = append(candidates, envDir)
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, discoverClaudeProfilesInHome(home)...)
		}
		for _, wslHome := range wslHomeDirs(opts.WSLDistros) {
			candidates = append(candidates, discoverClaudeProfilesInHome(wslHome)...)
		}
	}
	return ExistingDirs(candidates)
}

func discoverClaudeProfilesInHome(home string) []string {
	entries, err := os.ReadDir(home)
	if err != nil {
		return nil
	}
	var out []string
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		if name != ".claude" && !strings.HasPrefix(name, ".claude-") {
			continue
		}
		cand := filepath.Join(home, name)
		if info, err := os.Stat(filepath.Join(cand, "projects")); err == nil && info.IsDir() {
			out = append(out, cand)
		}
	}
	return out
}

func (claudeSource) CollectDir(dir string, opts Options, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	return CollectClaude(dir, cursors, opts.AllowTrailingFinal)
}

// CollectClaude incrementally collects main-chain turns from a Claude-compatible CLI directory
// ($CLAUDE_CONFIG_DIR, ~/.claude, ~/.claude-ds).
func CollectClaude(claudeDir string, cursors *CursorState, allowTrailingFinal bool) ([]CollectedTurn, map[string]CursorEntry, error) {
	if cursors == nil {
		cursors = &CursorState{Sessions: map[string]CursorEntry{}}
	}
	projectsDir := filepath.Join(claudeDir, "projects")
	projEntries, err := os.ReadDir(projectsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}

	gitCache := make(map[string]gitCacheEntry)
	updates := make(map[string]CursorEntry)
	var out []CollectedTurn

	for _, proj := range projEntries {
		if !proj.IsDir() {
			continue
		}
		projPath := filepath.Join(projectsDir, proj.Name())
		files, err := os.ReadDir(projPath)
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(strings.ToLower(f.Name()), ".jsonl") {
				continue
			}
			jsonlPath := filepath.Join(projPath, f.Name())
			st, err := f.Info()
			if err != nil {
				continue
			}
			curKey := "claude:" + jsonlPath
			prev, hasPrev := cursors.Sessions[curKey]
			if hasPrev && prev.FileSize == st.Size() && prev.ModTimeUnix == st.ModTime().Unix() {
				continue
			}

			defaultSessID := strings.TrimSuffix(f.Name(), filepath.Ext(f.Name()))
			turns, maxSeq, err := parseClaudeJSONL(jsonlPath, defaultSessID, gitCache, prev.LastTurnSeq, st.ModTime().Unix(), allowTrailingFinal)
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
	}

	return out, updates, nil
}

func parseClaudeJSONL(
	jsonlPath, defaultSessionID string,
	gitCache map[string]gitCacheEntry,
	afterSeq, fallbackModUnix int64,
	allowTrailingFinal bool,
) ([]CollectedTurn, int64, error) {
	var turns []CollectedTurn
	var sessionID = defaultSessionID
	var workspace string
	var recordedBranch string
	var turnSeq int64
	var curUser string
	var nonToolAssistant string
	var anyAssistant string
	var curTimeMs int64

	flush := func() {
		reply := nonToolAssistant
		if reply == "" {
			reply = anyAssistant
		}
		if strings.TrimSpace(curUser) == "" || strings.TrimSpace(reply) == "" {
			return
		}
		turnSeq++
		if turnSeq > afterSeq {
			branch, changed := cachedGitContext(gitCache, workspace)
			if branch == "" {
				branch = recordedBranch
			}
			turns, _ = appendTurnIfValid(
				turns, "claude", sessionID, turnSeq,
				workspace, branch, changed,
				curUser, reply, curTimeMs, fallbackModUnix,
			)
		}
		curUser = ""
		nonToolAssistant = ""
		anyAssistant = ""
	}

	err := readLines(jsonlPath, func(line []byte) error {
		var ev struct {
			Type              string `json:"type"`
			IsSidechain       bool   `json:"isSidechain"`
			IsAPIErrorMessage bool   `json:"isApiErrorMessage"`
			SessionID         string `json:"sessionId"`
			CWD               string `json:"cwd"`
			GitBranch         string `json:"gitBranch"`
			Timestamp         any    `json:"timestamp"`
			Attachment        *struct {
				Type     string `json:"type"`
				Snapshot struct {
					WorkingDirectory string `json:"workingDirectory"`
				} `json:"snapshot"`
			} `json:"attachment"`
			Message *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil
		}
		if ev.IsSidechain || ev.IsAPIErrorMessage {
			return nil
		}
		if ev.SessionID != "" {
			sessionID = ev.SessionID
		}
		if workspace == "" && ev.CWD != "" {
			workspace = ev.CWD
		}
		if b := strings.TrimSpace(ev.GitBranch); b != "" {
			recordedBranch = b
		}
		if ev.Type == "attachment" && ev.Attachment != nil && ev.Attachment.Type == "environment" {
			if wd := strings.TrimSpace(ev.Attachment.Snapshot.WorkingDirectory); wd != "" {
				workspace = wd
			}
			return nil
		}
		if ev.Message == nil {
			return nil
		}
		evMs := parseFlexibleTimestampMs(ev.Timestamp)

		switch {
		case ev.Type == "user" || ev.Message.Role == "user":
			userText := extractClaudeUserText(ev.Message.Content)
			if userText == "" {
				return nil
			}
			flush()
			curUser = userText
			nonToolAssistant = ""
			anyAssistant = ""
			curTimeMs = evMs
		case ev.Type == "assistant" || ev.Message.Role == "assistant":
			if curUser == "" {
				return nil
			}
			text, hasTool := extractClaudeAssistantText(ev.Message.Content)
			if text == "" {
				return nil
			}
			anyAssistant = text
			if !hasTool {
				nonToolAssistant = text
			}
			if evMs > curTimeMs {
				curTimeMs = evMs
			}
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

func extractClaudeUserText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var asStr string
	if err := json.Unmarshal(raw, &asStr); err == nil {
		return strings.TrimSpace(asStr)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			if t := strings.TrimSpace(b.Text); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func extractClaudeAssistantText(raw json.RawMessage) (text string, hasTool bool) {
	if len(raw) == 0 {
		return "", false
	}
	var asStr string
	if err := json.Unmarshal(raw, &asStr); err == nil {
		return strings.TrimSpace(asStr), false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", false
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				parts = append(parts, t)
			}
		case "tool_use":
			hasTool = true
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), hasTool
}
