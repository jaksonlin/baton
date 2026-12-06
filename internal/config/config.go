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

// ClientConfig holds settings loaded from ~/.baton/config.toml for baton sync and baton mcp.
type ClientConfig struct {
	ServerURL                 string `toml:"server_url"`
	ServerPubKey              string `toml:"server_pubkey"`
	DeviceToken               string `toml:"device_token"`
	BriefingPath              string `toml:"briefing_path"`
	CursorsPath               string `toml:"cursors_path"`
	AntigravityDir            string `toml:"antigravity_dir"`
	CursorProjectsDir         string `toml:"cursor_projects_dir"`
	CursorWorkspaceStorageDir string `toml:"cursor_workspace_storage_dir"`
	SyncInterval              string `toml:"sync_interval"`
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
