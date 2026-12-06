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

func TestSourceConfigOverrides(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.toml")
	raw := `
server_url = "https://baton.example.com"
server_pubkey = "testpubkey"
device_token = "testtoken"
disable_default_sources = true

[sources.zcode]
enabled = true
extra_dirs = ["~/custom-zcode"]

[sources.kimi]
enabled = false

[sources.dsh]
extra_dirs = ["/opt/dsh-cache"]
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadClientConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadClientConfig failed: %v", err)
	}
	if !cfg.SourceEnabled("zcode") {
		t.Fatal("expected zcode to be explicitly enabled")
	}
	if cfg.SourceEnabled("kimi") {
		t.Fatal("expected kimi to be explicitly disabled")
	}
	if cfg.SourceEnabled("minimax") {
		t.Fatal("expected minimax to be disabled when disable_default_sources=true")
	}
	if !cfg.SourceEnabled("dsh") {
		t.Fatal("expected dsh with extra_dirs to be enabled")
	}
	zDirs := cfg.SourceExtraDirs("zcode")
	home, _ := os.UserHomeDir()
	want := filepath.Join(home, "custom-zcode")
	if len(zDirs) != 1 || zDirs[0] != want {
		t.Fatalf("SourceExtraDirs(zcode) = %v, want [%s]", zDirs, want)
	}
}

func TestSaveAndReloadClientConfig(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "sub", "config.toml")
	disableWSL := false
	enableZ := true
	disableK := false

	in := ClientConfig{
		ServerURL:       "https://baton.example.com:8443",
		ServerPubKey:    "pub_key_base64_value",
		DeviceToken:     "bt_dev_secret_token",
		ListenAddr:      "127.0.0.1:7799",
		AutoDiscoverWSL: &disableWSL,
		Sources: map[string]SourceConfig{
			"zcode": {
				Enabled:   &enableZ,
				ExtraDirs: []string{`C:\Users\alice\.zcode`, `~/custom-zcode`},
			},
			"kimi": {
				Enabled: &disableK,
			},
		},
	}
	in.ApplyDefaults()

	if err := SaveClientConfig(cfgPath, in); err != nil {
		t.Fatalf("SaveClientConfig 1 failed: %v", err)
	}
	// Overwrite existing config cleanly (Windows MoveFileExW replace test).
	enableK := true
	in.Sources["kimi"] = SourceConfig{Enabled: &enableK, ExtraDirs: []string{`C:\Users\alice\.claude-glm`}}
	if err := SaveClientConfig(cfgPath, in); err != nil {
		t.Fatalf("SaveClientConfig 2 (overwrite) failed: %v", err)
	}

	got, err := LoadClientConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadClientConfig failed: %v", err)
	}
	if got.ServerURL != in.ServerURL || got.ListenAddr != "127.0.0.1:7799" {
		t.Fatalf("unexpected reloaded fields: %+v", got)
	}
	if got.WSLDiscoveryEnabled() {
		t.Fatal("expected AutoDiscoverWSL=false after reload")
	}
	if !got.SourceEnabled("zcode") || !got.SourceEnabled("kimi") {
		t.Fatalf("unexpected source enable flags: zcode=%v kimi=%v", got.SourceEnabled("zcode"), got.SourceEnabled("kimi"))
	}
	zDirs := got.SourceExtraDirs("zcode")
	if len(zDirs) != 2 || zDirs[0] != `C:\Users\alice\.zcode` {
		t.Fatalf("unexpected reloaded zcode extra_dirs: %v", zDirs)
	}
}

func TestLoadClientConfigOptionalMissingAndIncomplete(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist.toml")
	cfg, configured, err := LoadClientConfigOptional(missing)
	if err != nil {
		t.Fatalf("unexpected err for missing config: %v", err)
	}
	if configured || cfg.ListenAddr != "127.0.0.1:7788" {
		t.Fatalf("expected unconfigured default config, got configured=%v cfg=%+v", configured, cfg)
	}

	partial := filepath.Join(t.TempDir(), "partial.toml")
	if err := os.WriteFile(partial, []byte("server_url = \"http://10.66.66.1:8080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, configured, err = LoadClientConfigOptional(partial)
	if err != nil || configured {
		t.Fatalf("expected configured=false err=nil for partial config, got configured=%v err=%v", configured, err)
	}
}

func TestReadOnlyPrivateModeConfigWithoutServer(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.toml")
	raw := `
mode = "readonly-private"
redact_terms = ["Kingdee", "erp.internal", "kingdee"]
`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadClientConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadClientConfig in readonly-private without server failed: %v", err)
	}
	if !cfg.IsReadOnlyPrivate() || cfg.HasRemoteServer() || cfg.RemoteReadAllowed() || !cfg.IsReady() {
		t.Fatalf("unexpected mode state: %+v", cfg)
	}
	if len(cfg.RedactTerms) != 2 {
		t.Fatalf("expected deduplicated RedactTerms, got %v", cfg.RedactTerms)
	}
	_, configured, err := LoadClientConfigOptional(cfgPath)
	if err != nil || !configured {
		t.Fatalf("LoadClientConfigOptional = configured:%v err:%v, want true/nil", configured, err)
	}
}
