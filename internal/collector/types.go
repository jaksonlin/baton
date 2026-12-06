package collector

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// CollectedTurn represents one extracted user/assistant exchange from a local IDE session.
type CollectedTurn struct {
	SourceIDE     string
	SessionID     string
	TurnSeq       int64
	Workspace     string
	GitBranch     string
	ChangedFiles  []string
	UserText      string
	AssistantText string
	CreatedAt     time.Time
}

// CursorEntry tracks incremental read progress for a single IDE session transcript.
type CursorEntry struct {
	LastTurnSeq int64 `json:"last_turn_seq"`
	FileSize    int64 `json:"file_size"`
	ModTimeUnix int64 `json:"mod_time_unix"`
}

// CursorState persists per-session sync cursors across restarts and offline periods.
type CursorState struct {
	Sessions map[string]CursorEntry `json:"sessions"`
}

// LoadCursors reads cursor state from path, returning an empty state if it does not exist.
func LoadCursors(path string) (*CursorState, error) {
	st := &CursorState{Sessions: make(map[string]CursorEntry)}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return st, nil
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, err
	}
	if st.Sessions == nil {
		st.Sessions = make(map[string]CursorEntry)
	}
	return st, nil
}

// SaveCursors atomically writes cursor state to path.
func SaveCursors(path string, st *CursorState) error {
	if st == nil {
		return nil
	}
	if st.Sessions == nil {
		st.Sessions = make(map[string]CursorEntry)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cursors-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// FileURIToPath converts local file:// URIs (including Windows file:///e%3A/baton) to local paths.
func FileURIToPath(uri string) string {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return ""
	}
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	if u.Host != "" {
		return filepath.FromSlash("//" + u.Host + u.Path)
	}
	p := u.Path
	if len(p) >= 3 && p[0] == '/' && ((p[1] >= 'a' && p[1] <= 'z') || (p[1] >= 'A' && p[1] <= 'Z')) && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

// ExtractGitContext returns the current branch and modified file paths (no contents) for a local directory.
func ExtractGitContext(dir string) (branch string, changedFiles []string) {
	if strings.TrimSpace(dir) == "" {
		return "", nil
	}
	if IsWSLUNCPath(dir) {
		return ReadGitBranchFromHeadFile(dir), nil
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	revCmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--abbrev-ref", "HEAD")
	hideCmdWindow(revCmd)
	if out, err := revCmd.Output(); err == nil {
		b := strings.TrimSpace(string(out))
		if b != "" && b != "HEAD" {
			branch = b
		}
	}

	stCmd := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain")
	hideCmdWindow(stCmd)
	if out, err := stCmd.Output(); err == nil {
		seen := make(map[string]struct{})
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimRight(line, "\r")
			if len(line) < 4 {
				continue
			}
			pathPart := strings.TrimSpace(line[3:])
			if idx := strings.Index(pathPart, " -> "); idx >= 0 {
				pathPart = strings.TrimSpace(pathPart[idx+4:])
			}
			pathPart = strings.Trim(pathPart, `"`)
			if pathPart == "" {
				continue
			}
			if _, ok := seen[pathPart]; !ok {
				seen[pathPart] = struct{}{}
				changedFiles = append(changedFiles, pathPart)
				if len(changedFiles) >= 30 {
					break
				}
			}
		}
	}
	return branch, changedFiles
}

func readLines(path string, fn func(line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				if cbErr := fn([]byte(trimmed)); cbErr != nil {
					return cbErr
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func extractTagBody(s, openTag, closeTag string) (string, bool) {
	start := strings.Index(s, openTag)
	if start < 0 {
		return "", false
	}
	rest := s[start+len(openTag):]
	end := strings.Index(rest, closeTag)
	if end < 0 {
		return "", false
	}
	return strings.TrimSpace(rest[:end]), true
}

type gitCacheEntry struct {
	branch string
	files  []string
}

func cachedGitContext(cache map[string]gitCacheEntry, workspace string) (string, []string) {
	if workspace == "" {
		return "", nil
	}
	if cached, ok := cache[workspace]; ok {
		return cached.branch, cached.files
	}
	br, files := ExtractGitContext(workspace)
	cache[workspace] = gitCacheEntry{branch: br, files: files}
	return br, files
}
