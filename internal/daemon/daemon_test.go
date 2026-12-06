package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"baton/internal/config"
	"baton/internal/crypto"
	"baton/internal/rpc"
	"baton/internal/store"
)

func TestDaemonUnifiedSyncWebAndMCP(t *testing.T) {
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	_, tok, _ := st.CreateDeviceToken(ctx, "win-tray", "Win Tray", "windows", "mixed")
	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	rpcSrv := httptest.NewServer(rpc.NewServer(st, priv, nil, nil).Handler())
	defer rpcSrv.Close()

	localDir := t.TempDir()
	agLog := filepath.Join(localDir, "ag", "brain", "conv-d1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(agLog), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(agLog, []byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:10:00Z","content":"<USER_REQUEST>\n实现托盘一体化 Daemon\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:10:05Z","content":"已在一个进程中挂载 sync、Web UI 和 /mcp。"}`,
	}, "\n")+"\n"), 0o644)

	disableWSL := false
	enableSource := true
	cfg := config.ClientConfig{
		ServerURL:             rpcSrv.URL,
		ServerPubKey:          crypto.EncodePublicKey(priv.PublicKey()),
		DeviceToken:           tok,
		ListenAddr:            "127.0.0.1:0",
		BriefingPath:          filepath.Join(localDir, "briefing.md"),
		CursorsPath:           filepath.Join(localDir, "cursors.json"),
		AntigravityDir:        filepath.Join(localDir, "ag"),
		CursorProjectsDir:     filepath.Join(localDir, "cur"),
		AutoDiscoverWSL:       &disableWSL,
		DisableDefaultSources: true,
		Sources: map[string]config.SourceConfig{
			"antigravity": {Enabled: &enableSource},
		},
	}

	client, err := rpc.NewClient(cfg.ServerURL, cfg.ServerPubKey, cfg.DeviceToken, rpcSrv.Client())
	if err != nil {
		t.Fatal(err)
	}

	d := New(cfg, client, "test", nil)
	cfgPath := filepath.Join(localDir, "config.toml")
	d.SetConfigPath(cfgPath)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()

	errCh := make(chan error, 1)
	go func() { errCh <- d.ServeListener(ctx, ln) }()

	// Wait briefly until /health responds.
	var ok bool
	for i := 0; i < 40; i++ {
		if _, ok = CheckHealth(addr); ok {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ok {
		t.Fatal("daemon /health did not come up")
	}

	// Trigger manual sync through HTTP API and verify turns reached server.
	syncRes, err := http.Post("http://"+addr+"/api/sync", "application/json", strings.NewReader("{}"))
	if err != nil || syncRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/sync failed: %v %v", err, syncRes)
	}
	var syncSt struct {
		ActiveSources []string `json:"active_sources"`
	}
	_ = json.NewDecoder(syncRes.Body).Decode(&syncSt)
	_ = syncRes.Body.Close()
	if len(syncSt.ActiveSources) != 1 || syncSt.ActiveSources[0] != "antigravity" {
		t.Fatalf("expected active_sources=[antigravity], got %v", syncSt.ActiveSources)
	}

	// Verify embedded Web UI serves index.html.
	uiRes, err := http.Get("http://" + addr + "/")
	if err != nil || uiRes.StatusCode != http.StatusOK {
		t.Fatalf("GET / failed: %v %v", err, uiRes)
	}
	uiBody, _ := io.ReadAll(uiRes.Body)
	_ = uiRes.Body.Close()
	if !strings.Contains(string(uiBody), "Baton") {
		t.Fatalf("unexpected UI body: %s", string(uiBody))
	}

	// Verify /mcp returns briefing populated by the synced turn.
	mcpRes, err := http.Post("http://"+addr+"/mcp", "application/json",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"baton_briefing","arguments":{}}}`))
	if err != nil || mcpRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp failed: %v %v", err, mcpRes)
	}
	var mcpOut map[string]any
	_ = json.NewDecoder(mcpRes.Body).Decode(&mcpOut)
	_ = mcpRes.Body.Close()
	rawMCP, _ := json.Marshal(mcpOut)
	if !strings.Contains(string(rawMCP), "sync、Web UI") {
		t.Fatalf("expected synced turn in MCP briefing, got: %s", string(rawMCP))
	}

	// Verify GET /api/discover lists 7 sources and exposes config_path.
	discRes, err := http.Get("http://" + addr + "/api/discover")
	if err != nil || discRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/discover failed: %v %v", err, discRes)
	}
	var discOut struct {
		ConfigPath string `json:"config_path"`
		Sources    []any  `json:"sources"`
	}
	_ = json.NewDecoder(discRes.Body).Decode(&discOut)
	_ = discRes.Body.Close()
	if discOut.ConfigPath != cfgPath || len(discOut.Sources) != 7 {
		t.Fatalf("unexpected discover output: %+v", discOut)
	}

	// Invalid extra_dirs rejected with 400 and does not write config.toml.
	missingDir := filepath.Join(localDir, "does-not-exist")
	badPayload, _ := json.Marshal(map[string]any{
		"sources": map[string]any{
			"zcode": map[string]any{"enabled": true, "extra_dirs": []string{missingDir}},
		},
	})
	badRes, err := http.Post("http://"+addr+"/api/sources", "application/json", strings.NewReader(string(badPayload)))
	if err != nil || badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-existent extra_dir, got %v %v", err, badRes)
	}
	_ = badRes.Body.Close()
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("config.toml should not exist after failed validation, err=%v", err)
	}

	// Valid extra_dir saves config.toml atomically, hot-reloads Syncer, and updates /health active_sources.
	zcodeCustom := filepath.Join(localDir, "custom-zcode")
	if err := os.MkdirAll(zcodeCustom, 0o755); err != nil {
		t.Fatal(err)
	}
	goodPayload, _ := json.Marshal(map[string]any{
		"auto_discover_wsl": false,
		"sources": map[string]any{
			"zcode": map[string]any{"enabled": true, "extra_dirs": []string{zcodeCustom}},
		},
	})
	goodRes, err := http.Post("http://"+addr+"/api/sources", "application/json", strings.NewReader(string(goodPayload)))
	if err != nil || goodRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/sources failed: %v %v", err, goodRes)
	}
	_ = goodRes.Body.Close()

	reloaded, err := config.LoadClientConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadClientConfig after save failed: %v", err)
	}
	if !reloaded.SourceEnabled("zcode") || len(reloaded.SourceExtraDirs("zcode")) != 1 || reloaded.SourceExtraDirs("zcode")[0] != zcodeCustom {
		t.Fatalf("unexpected reloaded zcode config: %+v", reloaded.Sources["zcode"])
	}
	hs, hok := CheckHealth(addr)
	if !hok {
		t.Fatal("/health failed after UpdateSources")
	}
	foundZCode := false
	for _, s := range hs.ActiveSources {
		if s == "zcode" {
			foundZCode = true
		}
	}
	if !foundZCode {
		t.Fatalf("expected zcode in /health active_sources, got %v", hs.ActiveSources)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("daemon exited with error: %v", err)
	}
}
