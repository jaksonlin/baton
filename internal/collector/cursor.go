package collector

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type cursorLine struct {
	Role    string `json:"role"`
	Type    string `json:"type"`
	Message *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

// CollectCursor incrementally reads Cursor main agent-transcripts JSONL files while skipping subagents/compaction.
func CollectCursor(projectsDir, workspaceStorageDir string, cursors *CursorState, allowTrailingFinal bool) ([]CollectedTurn, map[string]CursorEntry, error) {
	projectsDir = strings.TrimSpace(projectsDir)
	if projectsDir == "" {
		return nil, nil, nil
	}
	projectEntries, err := os.ReadDir(projectsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}

	slugMap := loadCursorWorkspaceMap(workspaceStorageDir)
	projWSLDistro, projInWSL := WSLDistroFromUNC(projectsDir)
	gitCache := make(map[string]gitCacheEntry)
	updates := make(map[string]CursorEntry)
	var turns []CollectedTurn

	for _, projDir := range projectEntries {
		if !projDir.IsDir() {
			continue
		}
		slug := projDir.Name()
		workspace := slug
		gitProbeDir := ""
		if mapped, ok := slugMap[strings.ToLower(slug)]; ok && mapped.workspace != "" {
			workspace = mapped.workspace
			switch {
			case mapped.wslDistro != "" && strings.HasPrefix(mapped.workspace, "/"):
				distro := mapped.wslDistro
				if projInWSL {
					distro = projWSLDistro
				}
				gitProbeDir = filepath.Join(`\\wsl.localhost\`+distro, filepath.FromSlash(strings.TrimLeft(mapped.workspace, "/")))
			case mapped.wslDistro == "":
				gitProbeDir = mapped.workspace
			}
		} else if projInWSL {
			gitProbeDir = ""
		}

		txRoot := filepath.Join(projectsDir, slug, "agent-transcripts")
		sessDirs, err := os.ReadDir(txRoot)
		if err != nil {
			continue
		}
		for _, sessDir := range sessDirs {
			if !sessDir.IsDir() {
				continue
			}
			sid := sessDir.Name()
			txFile := filepath.Join(txRoot, sid, sid+".jsonl")
			info, err := os.Stat(txFile)
			if err != nil {
				continue
			}
			key := "cursor:" + sid
			var prev CursorEntry
			if cursors != nil {
				prev = cursors.Sessions[key]
			}
			if prev.FileSize == info.Size() && prev.ModTimeUnix == info.ModTime().UnixNano() {
				continue
			}

			trailing := allowTrailingFinal || time.Since(info.ModTime()) > 5*time.Second
			parsed, maxSeq, err := parseCursorTranscript(txFile, sid, workspace, gitProbeDir, prev.LastTurnSeq, info.ModTime(), trailing, gitCache)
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
	}
	return turns, updates, nil
}

type cursorWorkspaceMeta struct {
	workspace string
	wslDistro string
}

func loadCursorWorkspaceMap(workspaceStorageDir string) map[string]cursorWorkspaceMeta {
	out := make(map[string]cursorWorkspaceMeta)
	workspaceStorageDir = strings.TrimSpace(workspaceStorageDir)
	if workspaceStorageDir == "" {
		return out
	}
	entries, err := os.ReadDir(workspaceStorageDir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(workspaceStorageDir, entry.Name(), "workspace.json"))
		if err != nil {
			continue
		}
		var meta struct {
			Folder string `json:"folder"`
		}
		if json.Unmarshal(raw, &meta) != nil || meta.Folder == "" {
			continue
		}
		if localPath := FileURIToPath(meta.Folder); localPath != "" {
			if slug := normalizeCursorSlug(localPath); slug != "" {
				out[strings.ToLower(slug)] = cursorWorkspaceMeta{workspace: localPath}
			}
			continue
		}
		if distro, linuxPath, ok := ParseWSLRemoteURI(meta.Folder); ok {
			if slug := normalizeCursorSlug(linuxPath); slug != "" {
				out[strings.ToLower(slug)] = cursorWorkspaceMeta{workspace: linuxPath, wslDistro: distro}
			}
		}
	}
	return out
}

func normalizeCursorSlug(localPath string) string {
	p := strings.TrimLeft(localPath, `/\`)
	var b strings.Builder
	b.Grow(len(p))
	lastHyphen := false
	for i := 0; i < len(p); i++ {
		ch := p[i]
		if ch == ':' || ch == '/' || ch == '\\' {
			if !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
			continue
		}
		b.WriteByte(ch)
		lastHyphen = ch == '-'
	}
	return b.String()
}

func parseCursorTranscript(path, sessionID, workspace, gitProbeDir string, lastTurnSeq int64, fileMtime time.Time, allowTrailing bool, gitCache map[string]gitCacheEntry) ([]CollectedTurn, int64, error) {
	var out []CollectedTurn
	var turnSeq int64
	var pendingUser string
	var bestAssistant string
	var bestWasPureText bool
	var lastAnyAssistant string

	branch, changedFiles := cachedGitContext(gitCache, gitProbeDir)

	flush := func() {
		ans := bestAssistant
		if ans == "" {
			ans = lastAnyAssistant
		}
		if pendingUser == "" || ans == "" {
			return
		}
		turnSeq++
		if turnSeq > lastTurnSeq {
			ts := fileMtime.UTC()
			if ts.IsZero() {
				ts = time.Now().UTC()
			}
			out = append(out, CollectedTurn{
				SourceIDE:     "cursor",
				SessionID:     sessionID,
				TurnSeq:       turnSeq,
				Workspace:     workspace,
				GitBranch:     branch,
				ChangedFiles:  changedFiles,
				UserText:      pendingUser,
				AssistantText: ans,
				CreatedAt:     ts,
			})
		}
		pendingUser = ""
		bestAssistant = ""
		bestWasPureText = false
		lastAnyAssistant = ""
	}

	err := readLines(path, func(line []byte) error {
		var ev cursorLine
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil
		}
		if ev.Type == "turn_ended" {
			flush()
			return nil
		}
		if ev.Message == nil {
			return nil
		}

		var texts []string
		hasToolUse := false
		for _, item := range ev.Message.Content {
			switch item.Type {
			case "text":
				if t := strings.TrimSpace(item.Text); t != "" {
					texts = append(texts, t)
				}
			case "tool_use":
				hasToolUse = true
			}
		}
		joined := strings.TrimSpace(strings.Join(texts, "\n"))

		switch ev.Role {
		case "user":
			if pendingUser != "" && (bestAssistant != "" || lastAnyAssistant != "") {
				flush()
			}
			if u := extractCursorUserText(joined); u != "" {
				pendingUser = u
				bestAssistant = ""
				bestWasPureText = false
				lastAnyAssistant = ""
			}
		case "assistant":
			if pendingUser == "" || joined == "" {
				return nil
			}
			lastAnyAssistant = joined
			if !hasToolUse {
				bestAssistant = joined
				bestWasPureText = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, lastTurnSeq, err
	}
	if allowTrailing && pendingUser != "" && bestWasPureText && bestAssistant != "" {
		flush()
	}
	if turnSeq < lastTurnSeq {
		turnSeq = lastTurnSeq
	}
	return out, turnSeq, nil
}

func extractCursorUserText(raw string) string {
	if inner, ok := extractTagBody(raw, "<user_query>", "</user_query>"); ok {
		return inner
	}
	if _, ok := extractTagBody(raw, "<timestamp>", "</timestamp>"); ok {
		if idx := strings.Index(raw, "</timestamp>"); idx >= 0 {
			raw = raw[idx+len("</timestamp>"):]
		}
	}
	return strings.TrimSpace(raw)
}
