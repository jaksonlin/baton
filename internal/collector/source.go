package collector

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Options configures directory discovery and collection across all built-in Sources.
type Options struct {
	// DisableDefaultHomeDiscovery prevents probing $HOME and ENV defaults.
	// Only directories listed in ExtraDirs / AntigravityDirs / CursorProjectsDirs are scanned.
	DisableDefaultHomeDiscovery bool
	AntigravityDirs             []string
	CursorProjectsDirs          []string
	CursorWorkspaceStorageDir   string
	AllowTrailingFinal          bool
	WSLDistros                  []string
	ExtraDirs                   map[string][]string
}

// Source represents a pluggable local AI tool session collector.
type Source interface {
	Name() string
	DiscoverDirs(opts Options) []string
	CollectDir(dir string, opts Options, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error)
}

// DefaultSources returns all built-in local collector adapters in deterministic order.
func DefaultSources() []Source {
	return []Source{
		antigravitySource{},
		cursorSource{},
		zcodeSource{},
		minimaxSource{},
		kimiSource{},
		dshSource{},
		claudeSource{},
	}
}

type antigravitySource struct{}

func (antigravitySource) Name() string { return "antigravity" }

func (antigravitySource) DiscoverDirs(opts Options) []string {
	var candidates []string
	candidates = append(candidates, opts.AntigravityDirs...)
	candidates = append(candidates, opts.ExtraDirs["antigravity"]...)
	if !opts.DisableDefaultHomeDiscovery {
		if len(opts.AntigravityDirs) == 0 {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				candidates = append(candidates, filepath.Join(home, ".gemini", "antigravity"))
			}
		}
		if len(opts.WSLDistros) > 0 {
			wslAG, _ := DiscoverWSLIDEPaths(opts.WSLDistros)
			candidates = append(candidates, wslAG...)
		}
	}
	return ExistingDirs(candidates)
}

func (antigravitySource) CollectDir(dir string, _ Options, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	return CollectAntigravity(dir, cursors)
}

type cursorSource struct{}

func (cursorSource) Name() string { return "cursor" }

func (cursorSource) DiscoverDirs(opts Options) []string {
	var candidates []string
	candidates = append(candidates, opts.CursorProjectsDirs...)
	candidates = append(candidates, opts.ExtraDirs["cursor"]...)
	if !opts.DisableDefaultHomeDiscovery {
		if len(opts.CursorProjectsDirs) == 0 {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				candidates = append(candidates, filepath.Join(home, ".cursor", "projects"))
			}
		}
		if len(opts.WSLDistros) > 0 {
			_, wslCur := DiscoverWSLIDEPaths(opts.WSLDistros)
			candidates = append(candidates, wslCur...)
		}
	}
	return ExistingDirs(candidates)
}

func (cursorSource) CollectDir(dir string, opts Options, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	return CollectCursor(dir, opts.CursorWorkspaceStorageDir, cursors, opts.AllowTrailingFinal)
}

// ExistingDirs deduplicates candidates, resolves symlinks lightly via Clean, and keeps existing directories.
func ExistingDirs(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if _, ok := seen[key]; ok {
			continue
		}
		info, err := os.Stat(clean)
		if err != nil || !info.IsDir() {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}
	return out
}

// discoverWSLSubdirs probes /home/*/<relPath> and /root/<relPath> across running WSL distros on Windows.
func discoverWSLSubdirs(distros []string, relPaths ...string) []string {
	homes := wslHomeDirs(distros)
	if len(homes) == 0 || len(relPaths) == 0 {
		return nil
	}
	var out []string
	for _, h := range homes {
		for _, rel := range relPaths {
			rel = strings.TrimSpace(rel)
			if rel == "" {
				continue
			}
			cand := filepath.Join(h, filepath.FromSlash(rel))
			if info, err := os.Stat(cand); err == nil && info.IsDir() {
				out = append(out, cand)
			}
		}
	}
	sort.Strings(out)
	return ExistingDirs(out)
}

func wslHomeDirs(distros []string) []string {
	if runtime.GOOS != "windows" || len(distros) == 0 {
		return nil
	}
	var homes []string
	for _, distro := range distros {
		distro = strings.TrimSpace(distro)
		if distro == "" {
			continue
		}
		rootHome := `\\wsl.localhost\` + distro + `\root`
		if info, err := os.Stat(rootHome); err == nil && info.IsDir() {
			homes = append(homes, rootHome)
		}
		homeBase := `\\wsl.localhost\` + distro + `\home`
		if entries, err := os.ReadDir(homeBase); err == nil {
			for _, ent := range entries {
				if ent.IsDir() {
					homes = append(homes, filepath.Join(homeBase, ent.Name()))
				}
			}
		}
	}
	return homes
}

// sqliteFileFingerprint returns a combined size and max modtime across dbPath and its -wal sidecar.
func sqliteFileFingerprint(dbPath string) (sizeTag, modUnix int64, ok bool) {
	st, err := os.Stat(dbPath)
	if err != nil || st.IsDir() {
		return 0, 0, false
	}
	sizeTag = st.Size()
	modUnix = st.ModTime().Unix()
	if walSt, err := os.Stat(dbPath + "-wal"); err == nil && !walSt.IsDir() {
		// Weight WAL differently so checkpointing bytes from -wal to main DB always changes the fingerprint.
		sizeTag += walSt.Size()*131 + 1
		if wm := walSt.ModTime().Unix(); wm > modUnix {
			modUnix = wm
		}
	}
	return sizeTag, modUnix, true
}

// openSQLiteSnapshot copies dbPath (and optional -wal/-shm sidecars) into a temp directory
// and opens it read-safe with modernc.org/sqlite so active writers and WSL 9p shares never lock.
func openSQLiteSnapshot(dbPath string) (*sql.DB, func(), error) {
	tmpDir, err := os.MkdirTemp("", "baton-sqlite-snap-*")
	if err != nil {
		return nil, nil, fmt.Errorf("mkdir temp: %w", err)
	}
	cleanup := func() {
		_ = os.RemoveAll(tmpDir)
	}

	base := filepath.Base(dbPath)
	if err := copyFileToDir(dbPath, filepath.Join(tmpDir, base)); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("copy sqlite %s: %w", dbPath, err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		src := dbPath + suffix
		if info, err := os.Stat(src); err == nil && !info.IsDir() {
			_ = copyFileToDir(src, filepath.Join(tmpDir, base+suffix))
		}
	}

	snapPath := filepath.Join(tmpDir, base)
	db, err := sql.Open("sqlite", snapPath)
	if err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("open sqlite snapshot: %w", err)
	}
	return db, func() {
		_ = db.Close()
		cleanup()
	}, nil
}

func copyFileToDir(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func appendTurnIfValid(
	out []CollectedTurn,
	sourceIDE, sessionID string,
	turnSeq int64,
	workspace, gitBranch string,
	changedFiles []string,
	userText, assistantText string,
	createdAtUnixMs int64,
	fallbackCreatedAtUnix int64,
) ([]CollectedTurn, bool) {
	userText = strings.TrimSpace(userText)
	assistantText = strings.TrimSpace(assistantText)
	if userText == "" || assistantText == "" {
		return out, false
	}
	return append(out, CollectedTurn{
		SourceIDE:     sourceIDE,
		SessionID:     sessionID,
		TurnSeq:       turnSeq,
		Workspace:     workspace,
		GitBranch:     gitBranch,
		ChangedFiles:  changedFiles,
		UserText:      userText,
		AssistantText: assistantText,
		CreatedAt:     unixTimeFromMsOrSec(createdAtUnixMs, fallbackCreatedAtUnix),
	}), true
}

func unixTimeFromMsOrSec(ms int64, fallbackSec int64) time.Time {
	if ms > 0 {
		if ms > 1_000_000_000_000 {
			return time.UnixMilli(ms).UTC()
		}
		return time.Unix(ms, 0).UTC()
	}
	if fallbackSec > 0 {
		return time.Unix(fallbackSec, 0).UTC()
	}
	return time.Now().UTC()
}
