package collector

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type dshSource struct{}

func (dshSource) Name() string { return "dsh" }

func (dshSource) DiscoverDirs(opts Options) []string {
	var candidates []string
	candidates = append(candidates, opts.ExtraDirs["dsh"]...)
	if !opts.DisableDefaultHomeDiscovery {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, ".dsh"))
		}
		candidates = append(candidates, discoverWSLSubdirs(opts.WSLDistros, ".dsh")...)
	}
	return ExistingDirs(candidates)
}

func (dshSource) CollectDir(dir string, _ Options, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	return CollectDSH(dir, cursors)
}

// CollectDSH incrementally collects turns from DeepSeek Harness session_projcache JSON files (~/.dsh).
func CollectDSH(dshDir string, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	if cursors == nil {
		cursors = &CursorState{Sessions: map[string]CursorEntry{}}
	}
	sessionsDir := filepath.Join(dshDir, "storages", "session_projcache", "sessions")
	entries, err := os.ReadDir(sessionsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}

	gitCache := make(map[string]gitCacheEntry)
	updates := make(map[string]CursorEntry)
	var out []CollectedTurn

	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".json") {
			continue
		}
		filePath := filepath.Join(sessionsDir, ent.Name())
		st, err := ent.Info()
		if err != nil {
			continue
		}
		curKey := "dsh:" + filePath
		prev, hasPrev := cursors.Sessions[curKey]
		if hasPrev && prev.FileSize == st.Size() && prev.ModTimeUnix == st.ModTime().Unix() {
			continue
		}

		raw, err := os.ReadFile(filePath)
		if err != nil {
			continue
		}
		var doc dshSessionDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		if doc.Record.Rows.SubagentTiming.Val.DescriptorSeen || doc.Record.Rows.Subagent.Val["identity"] != nil {
			updates[curKey] = CursorEntry{
				LastTurnSeq: prev.LastTurnSeq,
				FileSize:    st.Size(),
				ModTimeUnix: st.ModTime().Unix(),
			}
			continue
		}

		sessionID := firstNonEmpty(
			doc.Record.Identity.SessionID,
			doc.Record.Identity.ID,
			doc.Identity.SessionID,
			strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name())),
		)
		workspace := firstNonEmpty(
			doc.Record.Rows.WorkingDirectory.Val,
			doc.Record.Identity.CWD,
			doc.Identity.CWD,
		)
		branch, changed := cachedGitContext(gitCache, workspace)
		firstPrompt := strings.TrimSpace(doc.Record.Rows.TitleInput.Val.First.Text)
		lastMsgMs := doc.Record.Rows.TimeContext.Val.LastMessageTime

		var maxSeq int64
		for i, t := range doc.Record.Rows.TurnOutline.Val.Turns {
			turnSeq := t.Turn
			if turnSeq <= 0 {
				turnSeq = int64(i + 1)
			}
			if turnSeq > maxSeq {
				maxSeq = turnSeq
			}
			if turnSeq <= prev.LastTurnSeq {
				continue
			}
			prompt := strings.TrimSpace(t.Prompt)
			if i == 0 && firstPrompt != "" && len(firstPrompt) >= len(prompt) {
				prompt = firstPrompt
			}
			out, _ = appendTurnIfValid(
				out, "dsh", sessionID, turnSeq,
				workspace, branch, changed,
				prompt, t.Response,
				lastMsgMs, st.ModTime().Unix(),
			)
		}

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

	return out, updates, nil
}

type dshSessionDoc struct {
	Identity struct {
		SessionID string `json:"sessionId"`
		CWD       string `json:"cwd"`
	} `json:"identity"`
	Record struct {
		Identity struct {
			SessionID string `json:"sessionId"`
			ID        string `json:"id"`
			CWD       string `json:"cwd"`
		} `json:"identity"`
		Rows struct {
			WorkingDirectory struct {
				Val string `json:"val"`
			} `json:"workingDirectory"`
			Subagent struct {
				Val map[string]any `json:"val"`
			} `json:"subagent"`
			SubagentTiming struct {
				Val struct {
					DescriptorSeen bool `json:"descriptorSeen"`
				} `json:"val"`
			} `json:"subagentTiming"`
			TitleInput struct {
				Val struct {
					First struct {
						Text string `json:"text"`
					} `json:"first"`
				} `json:"val"`
			} `json:"titleInput"`
			TurnOutline struct {
				Val struct {
					Turns []struct {
						Turn     int64  `json:"turn"`
						Seq      int64  `json:"seq"`
						Prompt   string `json:"prompt"`
						Response string `json:"response"`
					} `json:"turns"`
				} `json:"val"`
			} `json:"turnOutline"`
			TimeContext struct {
				Val struct {
					LastMessageTime int64 `json:"lastMessageTime"`
				} `json:"val"`
			} `json:"timeContext"`
		} `json:"rows"`
	} `json:"record"`
}
