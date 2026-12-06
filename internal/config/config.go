package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// SourceConfig overrides discovery for an individual collector source under [sources.<name>].
type SourceConfig struct {
	Enabled   *bool    `toml:"enabled"`
	ExtraDirs []string `toml:"extra_dirs"`
}

// ClientConfig holds settings loaded from ~/.baton/config.toml for baton daemon, tray, sync, and mcp.
type ClientConfig struct {
	ServerURL                 string                  `toml:"server_url"`
	ServerPubKey              string                  `toml:"server_pubkey"`
	DeviceToken               string                  `toml:"device_token"`
	ListenAddr                string                  `toml:"listen_addr"`
	BriefingPath              string                  `toml:"briefing_path"`
	CursorsPath               string                  `toml:"cursors_path"`
	AntigravityDir            string                  `toml:"antigravity_dir"`
	AntigravityDirs           []string                `toml:"antigravity_dirs"`
	CursorProjectsDir         string                  `toml:"cursor_projects_dir"`
	CursorProjectsDirs        []string                `toml:"cursor_projects_dirs"`
	CursorWorkspaceStorageDir string                  `toml:"cursor_workspace_storage_dir"`
	AutoDiscoverWSL           *bool                   `toml:"auto_discover_wsl"`
	AutoWakeDaemon            *bool                   `toml:"auto_wake_daemon"`
	DisableDefaultSources     bool                    `toml:"disable_default_sources"`
	Sources                   map[string]SourceConfig `toml:"sources"`
	SyncInterval              string                  `toml:"sync_interval"`
}

// DefaultConfigPath returns ~/.baton/config.toml.
func DefaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".baton", "config.toml")
	}
	return filepath.Join(home, ".baton", "config.toml")
}

// DefaultLogPath returns ~/.baton/baton.log.
func DefaultLogPath() string {
	return filepath.Join(filepath.Dir(DefaultConfigPath()), "baton.log")
}

// LoadClientConfig parses a TOML config file and fills OS-specific defaults.
func LoadClientConfig(path string) (ClientConfig, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	path = expandHome(path)

	var cfg ClientConfig
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return ClientConfig{}, fmt.Errorf("load config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	if strings.TrimSpace(cfg.ServerURL) == "" {
		return ClientConfig{}, fmt.Errorf("config %q: server_url is required", path)
	}
	if strings.TrimSpace(cfg.ServerPubKey) == "" {
		return ClientConfig{}, fmt.Errorf("config %q: server_pubkey is required", path)
	}
	if strings.TrimSpace(cfg.DeviceToken) == "" {
		return ClientConfig{}, fmt.Errorf("config %q: device_token is required", path)
	}
	return cfg, nil
}

// LoadClientConfigOptional loads TOML if present and reports whether server_url, server_pubkey, and device_token are all populated.
// When the config file does not exist yet, it returns default-populated ClientConfig with configured=false and err=nil.
func LoadClientConfigOptional(path string) (ClientConfig, bool, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	path = ExpandHome(path)

	var cfg ClientConfig
	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg.ApplyDefaults()
			return cfg, false, nil
		}
		return ClientConfig{}, false, fmt.Errorf("load config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	configured := strings.TrimSpace(cfg.ServerURL) != "" &&
		strings.TrimSpace(cfg.ServerPubKey) != "" &&
		strings.TrimSpace(cfg.DeviceToken) != ""
	return cfg, configured, nil
}

// ApplyDefaults populates missing local paths and expands "~/" prefixes.
func (c *ClientConfig) ApplyDefaults() {
	home, _ := os.UserHomeDir()
	batonDir := filepath.Join(home, ".baton")

	if strings.TrimSpace(c.ListenAddr) == "" {
		c.ListenAddr = "127.0.0.1:7788"
	}
	if strings.TrimSpace(c.BriefingPath) == "" {
		c.BriefingPath = filepath.Join(batonDir, "briefing.md")
	}
	if strings.TrimSpace(c.CursorsPath) == "" {
		c.CursorsPath = filepath.Join(batonDir, "cursors.json")
	}
	if strings.TrimSpace(c.AntigravityDir) == "" {
		c.AntigravityDir = filepath.Join(home, ".gemini", "antigravity")
	}
	if strings.TrimSpace(c.CursorProjectsDir) == "" {
		c.CursorProjectsDir = filepath.Join(home, ".cursor", "projects")
	}
	if strings.TrimSpace(c.CursorWorkspaceStorageDir) == "" {
		c.CursorWorkspaceStorageDir = defaultCursorWorkspaceStorageDir(home)
	}
	if strings.TrimSpace(c.SyncInterval) == "" {
		c.SyncInterval = "15s"
	}

	c.BriefingPath = expandHome(c.BriefingPath)
	c.CursorsPath = expandHome(c.CursorsPath)
	c.AntigravityDir = expandHome(c.AntigravityDir)
	c.CursorProjectsDir = expandHome(c.CursorProjectsDir)
	c.CursorWorkspaceStorageDir = expandHome(c.CursorWorkspaceStorageDir)
	for i := range c.AntigravityDirs {
		c.AntigravityDirs[i] = expandHome(c.AntigravityDirs[i])
	}
	for i := range c.CursorProjectsDirs {
		c.CursorProjectsDirs[i] = expandHome(c.CursorProjectsDirs[i])
	}
	if len(c.Sources) > 0 {
		normalized := make(map[string]SourceConfig, len(c.Sources))
		for name, sc := range c.Sources {
			key := strings.ToLower(strings.TrimSpace(name))
			if key == "" {
				continue
			}
			if len(sc.ExtraDirs) > 0 {
				expanded := make([]string, len(sc.ExtraDirs))
				for i, d := range sc.ExtraDirs {
					expanded[i] = expandHome(d)
				}
				sc.ExtraDirs = expanded
			}
			normalized[key] = sc
		}
		c.Sources = normalized
	}
}

// SourceEnabled reports whether a named collector source is allowed to run.
func (c ClientConfig) SourceEnabled(name string) bool {
	key := strings.ToLower(strings.TrimSpace(name))
	if sc, ok := c.Sources[key]; ok && sc.Enabled != nil {
		return *sc.Enabled
	}
	if len(c.SourceExtraDirs(key)) > 0 {
		return true
	}
	if c.DisableDefaultSources {
		return false
	}
	return true
}

// SourceExtraDirs returns normalized extra directories configured for a source.
func (c ClientConfig) SourceExtraDirs(name string) []string {
	key := strings.ToLower(strings.TrimSpace(name))
	sc, ok := c.Sources[key]
	if !ok || len(sc.ExtraDirs) == 0 {
		return nil
	}
	out := make([]string, 0, len(sc.ExtraDirs))
	for _, d := range sc.ExtraDirs {
		if expanded := expandHome(d); expanded != "" {
			out = append(out, expanded)
		}
	}
	return out
}

// WSLDiscoveryEnabled reports whether Windows should auto-discover Running WSL distros.
func (c ClientConfig) WSLDiscoveryEnabled() bool {
	if c.AutoDiscoverWSL != nil {
		return *c.AutoDiscoverWSL
	}
	return runtime.GOOS == "windows"
}

// AutoWakeEnabled reports whether baton mcp should silently wake the local daemon if offline.
func (c ClientConfig) AutoWakeEnabled() bool {
	if c.AutoWakeDaemon != nil {
		return *c.AutoWakeDaemon
	}
	return true
}

// EffectiveAntigravityDirs returns deduplicated Antigravity root directories to scan.
func (c ClientConfig) EffectiveAntigravityDirs() []string {
	return mergeUniquePaths(c.AntigravityDir, c.AntigravityDirs)
}

// EffectiveCursorProjectsDirs returns deduplicated Cursor projects directories to scan.
func (c ClientConfig) EffectiveCursorProjectsDirs() []string {
	return mergeUniquePaths(c.CursorProjectsDir, c.CursorProjectsDirs)
}

func mergeUniquePaths(single string, extra []string) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(raw string) {
		p := expandHome(raw)
		if p == "" {
			return
		}
		key := p
		if runtime.GOOS == "windows" {
			key = strings.ToLower(p)
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, p)
	}
	add(single)
	for _, p := range extra {
		add(p)
	}
	return out
}

// ParseSyncInterval parses SyncInterval, falling back to 15s on empty or invalid durations.
func (c ClientConfig) ParseSyncInterval() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.SyncInterval))
	if err != nil || d <= 0 {
		return 15 * time.Second
	}
	return d
}

func defaultCursorWorkspaceStorageDir(home string) string {
	switch runtime.GOOS {
	case "windows":
		if appData := os.Getenv("APPDATA"); appData != "" {
			return filepath.Join(appData, "Cursor", "User", "workspaceStorage")
		}
		return filepath.Join(home, "AppData", "Roaming", "Cursor", "User", "workspaceStorage")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Cursor", "User", "workspaceStorage")
	default:
		return filepath.Join(home, ".config", "Cursor", "User", "workspaceStorage")
	}
}

// SaveClientConfig atomically encodes cfg to TOML at path (with private 0600 permissions).
func SaveClientConfig(path string, cfg ClientConfig) error {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	path = ExpandHome(path)

	var buf bytes.Buffer
	buf.WriteString("# Baton client configuration (auto-updated by Baton)\n\n")
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return fmt.Errorf("encode config %q: %w", path, err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir config dir %q: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.toml.tmp")
	if err != nil {
		return fmt.Errorf("create temp config in %q: %w", dir, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp config: %w", err)
	}
	_ = os.Chmod(tmpName, 0o600)
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace config %q: %w", path, err)
	}
	return nil
}

// ExpandHome expands leading "~" / "~/" / "~\" prefixes to the current user's home directory.
func ExpandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return p
		}
		if p == "~" {
			return home
		}
		return filepath.Join(home, p[2:])
	}
	return p
}

func expandHome(p string) string {
	return ExpandHome(p)
}
