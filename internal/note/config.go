package note

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	DefaultVaultDirName   = "baton-notes"
	DefaultStateDirName   = ".baton-note"
	DefaultOpenAIBaseURL  = "http://127.0.0.1:11434/v1"
	DefaultOpenAIKeyEnv   = "BATON_NOTE_API_KEY"
	DefaultTimeoutSeconds = 180
	DefaultMaxTurnsBatch  = 25
	DefaultMaxCharsBatch  = 24000
)

// Config controls local-only session collection, pre-sanitization, LLM distillation, and Markdown vault output.
type Config struct {
	VaultDir                    string              `toml:"vault_dir"`
	StateDir                    string              `toml:"state_dir"`
	Runner                      string              `toml:"runner"`
	Model                       string              `toml:"model"`
	RunnerBin                   string              `toml:"runner_bin"`
	RunnerArgs                  []string            `toml:"runner_args"`
	OpenAIBaseURL               string              `toml:"openai_base_url"`
	OpenAIAPIKeyEnv             string              `toml:"openai_api_key_env"`
	TimeoutSeconds              int                 `toml:"timeout_seconds"`
	Sources                     []string            `toml:"sources"`
	AutoDiscoverWSL             *bool               `toml:"auto_discover_wsl"`
	CursorWorkspaceStorageDir   string              `toml:"cursor_workspace_storage_dir"`
	ExtraDirs                   map[string][]string `toml:"extra_dirs"`
	DisableDefaultHomeDiscovery bool                `toml:"disable_default_home_discovery"`
	RedactTerms                 []string            `toml:"redact_terms"`
	AutoApprove                 bool                `toml:"auto_approve"`
	MaxTurnsPerBatch            int                 `toml:"max_turns_per_batch"`
	MaxCharsPerBatch            int                 `toml:"max_chars_per_batch"`
}

// DefaultConfigPath returns ~/.baton-note/config.toml.
func DefaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(DefaultStateDirName, "config.toml")
	}
	return filepath.Join(home, DefaultStateDirName, "config.toml")
}

// DefaultConfig returns sensible local-only defaults with zero cloud dependencies.
func DefaultConfig() Config {
	var cfg Config
	cfg.ApplyDefaults()
	return cfg
}

// ApplyDefaults populates unset fields and expands leading ~ paths.
func (c *Config) ApplyDefaults() {
	home, _ := os.UserHomeDir()

	if strings.TrimSpace(c.StateDir) == "" {
		if home != "" {
			c.StateDir = filepath.Join(home, DefaultStateDirName)
		} else {
			c.StateDir = DefaultStateDirName
		}
	}
	c.StateDir = ExpandHome(c.StateDir)

	if strings.TrimSpace(c.VaultDir) == "" {
		if home != "" {
			c.VaultDir = filepath.Join(home, DefaultVaultDirName)
		} else {
			c.VaultDir = DefaultVaultDirName
		}
	}
	c.VaultDir = ExpandHome(c.VaultDir)

	if strings.TrimSpace(c.Runner) == "" {
		c.Runner = "auto"
	} else {
		c.Runner = strings.ToLower(strings.TrimSpace(c.Runner))
	}

	if strings.TrimSpace(c.OpenAIBaseURL) == "" {
		c.OpenAIBaseURL = DefaultOpenAIBaseURL
	}
	c.OpenAIBaseURL = strings.TrimRight(strings.TrimSpace(c.OpenAIBaseURL), "/")

	if strings.TrimSpace(c.OpenAIAPIKeyEnv) == "" {
		c.OpenAIAPIKeyEnv = DefaultOpenAIKeyEnv
	}
	if c.TimeoutSeconds <= 0 {
		c.TimeoutSeconds = DefaultTimeoutSeconds
	}
	if c.MaxTurnsPerBatch <= 0 {
		c.MaxTurnsPerBatch = DefaultMaxTurnsBatch
	}
	if c.MaxCharsPerBatch <= 0 {
		c.MaxCharsPerBatch = DefaultMaxCharsBatch
	}
	if strings.TrimSpace(c.RunnerBin) != "" {
		c.RunnerBin = ExpandHome(c.RunnerBin)
	}
	if strings.TrimSpace(c.CursorWorkspaceStorageDir) == "" && home != "" {
		c.CursorWorkspaceStorageDir = defaultCursorWorkspaceStorageDir(home)
	} else {
		c.CursorWorkspaceStorageDir = ExpandHome(c.CursorWorkspaceStorageDir)
	}

	if c.AutoDiscoverWSL == nil {
		v := runtime.GOOS == "windows"
		c.AutoDiscoverWSL = &v
	}

	if len(c.ExtraDirs) > 0 {
		normalized := make(map[string][]string, len(c.ExtraDirs))
		for k, dirs := range c.ExtraDirs {
			var clean []string
			for _, d := range dirs {
				if p := ExpandHome(d); p != "" {
					clean = append(clean, p)
				}
			}
			if len(clean) > 0 {
				normalized[strings.ToLower(strings.TrimSpace(k))] = clean
			}
		}
		c.ExtraDirs = normalized
	}
}

// CursorsPath returns <StateDir>/cursors.json.
func (c Config) CursorsPath() string {
	return filepath.Join(c.StateDir, "cursors.json")
}

// WSLAutoEnabled reports whether Windows WSL session auto-discovery is enabled.
func (c Config) WSLAutoEnabled() bool {
	if c.AutoDiscoverWSL == nil {
		return runtime.GOOS == "windows"
	}
	return *c.AutoDiscoverWSL
}

// LoadConfig loads TOML config from path, returning defaults anchored to path's directory if missing.
func LoadConfig(path string) (Config, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	path = ExpandHome(path)

	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg.StateDir = filepath.Dir(path)
			cfg.ApplyDefaults()
			return cfg, nil
		}
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	rawTOML := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	if _, err := toml.Decode(rawTOML, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	if strings.TrimSpace(cfg.StateDir) == "" {
		cfg.StateDir = filepath.Dir(path)
	}
	cfg.ApplyDefaults()
	return cfg, nil
}

// SaveConfig atomically writes cfg to path with private 0600 permissions.
func SaveConfig(path string, cfg Config) error {
	if strings.TrimSpace(path) == "" {
		path = DefaultConfigPath()
	}
	path = ExpandHome(path)
	cfg.ApplyDefaults()

	var buf bytes.Buffer
	buf.WriteString("# baton-note local offline configuration (zero cloud sync)\n\n")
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

// ExpandHome expands leading "~", "~/", or "~\" prefixes using os.UserHomeDir.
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
