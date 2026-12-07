package note

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// ParseDistillJSON parses the JSON output emitted by local AI CLI tools, stripping
// decorative bullets (e.g. Kimi's leading "• "), session-resume footers, markdown fences,
// and scanning top-level JSON blocks from last to first.
func ParseDistillJSON(raw string) ([]DistilledNote, error) {
	cleaned := cleanCLIOutput(raw)
	if cleaned == "" {
		return nil, fmt.Errorf("empty model output")
	}

	blocks := extractBalancedJSONBlocks(cleaned)
	// Scan from last block to first so duplicated trailing CLI echoes parse cleanly.
	for i := len(blocks) - 1; i >= 0; i-- {
		blk := blocks[i]
		if notes, ok := tryUnmarshalPayload(blk); ok {
			return normalizeDistilledNotes(notes), nil
		}
	}
	if notes, ok := tryUnmarshalPayload(cleaned); ok {
		return normalizeDistilledNotes(notes), nil
	}
	return nil, fmt.Errorf("no valid distillation JSON found in output (%q)", snippetForErr(cleaned, 240))
}

func cleanCLIOutput(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	var kept []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "To resume this session:") {
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			continue
		}
		if strings.HasPrefix(trimmed, "• ") {
			line = strings.TrimSpace(strings.TrimPrefix(trimmed, "• "))
		} else if trimmed == "•" {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func extractBalancedJSONBlocks(s string) []string {
	var blocks []string
	inString := false
	escaped := false
	stack := make([]byte, 0, 8)
	start := -1

	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}

		switch c {
		case '"':
			inString = true
		case '{':
			if len(stack) == 0 {
				start = i
			}
			stack = append(stack, '}')
		case '[':
			if len(stack) == 0 {
				start = i
			}
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) > 0 && stack[len(stack)-1] == c {
				stack = stack[:len(stack)-1]
				if len(stack) == 0 && start >= 0 {
					blocks = append(blocks, s[start:i+1])
					start = -1
				}
			} else {
				stack = stack[:0]
				start = -1
			}
		}
	}
	return blocks
}

func tryUnmarshalPayload(blk string) ([]DistilledNote, bool) {
	blk = strings.TrimSpace(blk)
	if blk == "" {
		return nil, false
	}
	if strings.HasPrefix(blk, "[") {
		var arr []DistilledNote
		if err := json.Unmarshal([]byte(blk), &arr); err == nil {
			return arr, true
		}
		return nil, false
	}

	var envelope struct {
		Notes *[]DistilledNote `json:"notes"`
	}
	if err := json.Unmarshal([]byte(blk), &envelope); err == nil && envelope.Notes != nil {
		return *envelope.Notes, true
	}

	var single DistilledNote
	if err := json.Unmarshal([]byte(blk), &single); err == nil {
		if strings.TrimSpace(single.Topic) != "" ||
			strings.TrimSpace(single.Title) != "" ||
			strings.TrimSpace(single.Solution) != "" {
			return []DistilledNote{single}, true
		}
	}
	return nil, false
}

func normalizeDistilledNotes(in []DistilledNote) []DistilledNote {
	out := make([]DistilledNote, 0, len(in))
	for _, n := range in {
		if strings.TrimSpace(n.Title) == "" && strings.TrimSpace(n.EntryTitle) == "" && strings.TrimSpace(n.Solution) == "" {
			continue
		}
		n.Topic = NormalizeSlug(firstNonEmpty(n.Topic, n.Title, n.EntryTitle))
		n.Title = strings.TrimSpace(firstNonEmpty(n.Title, n.Topic))
		n.EntryTitle = strings.TrimSpace(firstNonEmpty(n.EntryTitle, n.Title))
		n.Summary = strings.TrimSpace(n.Summary)
		n.Symptoms = strings.TrimSpace(n.Symptoms)
		n.RootCause = strings.TrimSpace(n.RootCause)
		n.Solution = strings.TrimSpace(n.Solution)
		n.Date = strings.TrimSpace(n.Date)
		out = append(out, n)
	}
	return out
}

func snippetForErr(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen]) + "..."
}

// resolveCursorAgentCommand returns executable + prefix arguments for Cursor Agent CLI.
// On Windows, directly invokes node.exe + index.js from %LOCALAPPDATA%\cursor-agent\versions
// to avoid PowerShell wrapper argument quoting issues.
func resolveCursorAgentCommand() (bin string, prefixArgs []string, found bool) {
	if runtime.GOOS == "windows" {
		if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
			versionsDir := filepath.Join(localApp, "cursor-agent", "versions")
			if nodeExe, idxJS, ok := newestCursorAgentVersion(versionsDir); ok {
				return nodeExe, []string{idxJS}, true
			}
		}
	}
	return "", nil, false
}

func newestCursorAgentVersion(versionsDir string) (nodeExe, indexJS string, ok bool) {
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return "", "", false
	}
	type cand struct {
		key  string
		dir  string
		node string
		idx  string
	}
	var cands []cand
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		n := filepath.Join(versionsDir, ent.Name(), "node.exe")
		idx := filepath.Join(versionsDir, ent.Name(), "index.js")
		if info, err := os.Stat(n); err != nil || info.IsDir() {
			continue
		}
		if info, err := os.Stat(idx); err != nil || info.IsDir() {
			continue
		}
		cands = append(cands, cand{
			key:  cursorVersionSortKey(ent.Name()),
			dir:  ent.Name(),
			node: n,
			idx:  idx,
		})
	}
	if len(cands) == 0 {
		return "", "", false
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].key != cands[j].key {
			return cands[i].key > cands[j].key
		}
		return cands[i].dir > cands[j].dir
	})
	return cands[0].node, cands[0].idx, true
}

func cursorVersionSortKey(name string) string {
	datePart := strings.SplitN(name, "-", 2)[0]
	parts := strings.Split(datePart, ".")
	if len(parts) != 3 {
		return name
	}
	y, _ := strconv.Atoi(parts[0])
	m, _ := strconv.Atoi(parts[1])
	d, _ := strconv.Atoi(parts[2])
	return fmt.Sprintf("%04d%02d%02d-%s", y, m, d, name)
}
