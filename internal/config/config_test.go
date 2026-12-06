package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadClientConfigAndDefaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	tomlBody := `
server_url = "https://baton.example.com"
server_pubkey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
device_token = "bt_dev_1234567890abcdef"
antigravity_dir = "~/custom-ag"
antigravity_dirs = ["~/custom-ag", "~/extra-ag"]
cursor_projects_dirs = ["~/extra-cursor"]
auto_discover_wsl = false
auto_wake_daemon = false
`
	if err := os.WriteFile(cfgPath, []byte(tomlBody), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadClientConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadClientConfig: %v", err)
	}
	if cfg.ListenAddr != "127.0.0.1:7788" {
		t.Fatalf("expected default listen_addr 127.0.0.1:7788, got %q", cfg.ListenAddr)
	}
	if cfg.ParseSyncInterval().Seconds() != 15 {
		t.Fatalf("expected default 15s interval, got %v", cfg.ParseSyncInterval())
	}
	if strings.HasPrefix(cfg.AntigravityDir, "~") || !strings.HasSuffix(cfg.AntigravityDir, "custom-ag") {
		t.Fatalf("expected expanded home path, got %q", cfg.AntigravityDir)
	}
	if ag := cfg.EffectiveAntigravityDirs(); len(ag) != 2 {
		t.Fatalf("expected 2 deduplicated antigravity dirs, got %+v", ag)
	}
	if cur := cfg.EffectiveCursorProjectsDirs(); len(cur) != 2 {
		t.Fatalf("expected 2 cursor projects dirs, got %+v", cur)
	}
	if cfg.WSLDiscoveryEnabled() || cfg.AutoWakeEnabled() {
		t.Fatal("expected explicit false booleans respected")
	}
	if cfg.BriefingPath == "" || cfg.CursorsPath == "" || cfg.CursorWorkspaceStorageDir == "" {
		t.Fatalf("expected default paths populated: %+v", cfg)
	}
}
