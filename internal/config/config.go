package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// ClientConfig holds settings loaded from ~/.baton/config.toml for baton daemon, tray, sync, and mcp.
type ClientConfig struct {
	ServerURL                 string   `toml:"server_url"`
	ServerPubKey              string   `toml:"server_pubkey"`
	DeviceToken               string   `toml:"device_token"`
	ListenAddr                string   `toml:"listen_addr"`
	BriefingPath              string   `toml:"briefing_path"`
	CursorsPath               string   `toml:"cursors_path"`
	AntigravityDir            string   `toml:"antigravity_dir"`
	AntigravityDirs           []string `toml:"antigravity_dirs"`
	CursorProjectsDir         string   `toml:"cursor_projects_dir"`
	CursorProjectsDirs        []string `toml:"cursor_projects_dirs"`
	CursorWorkspaceStorageDir string   `toml:"cursor_workspace_storage_dir"`
	AutoDiscoverWSL           *bool    `toml:"auto_discover_wsl"`
	AutoWakeDaemon            *bool    `toml:"auto_wake_daemon"`
	SyncInterval              string   `toml:"sync_interval"`
}

// DefaultConfigPath returns ~/.baton/config.toml.
func DefaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".baton", "config.toml")
	}
	return filepath.Join(home, ".baton", "config.toml")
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

func expandHome(p string) string {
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
