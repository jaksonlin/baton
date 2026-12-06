package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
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

func TestDaemonUnconfiguredToPairedFlow(t *testing.T) {
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	rpcEngine := rpc.NewServer(st, priv, nil, nil)
	code, _, err := rpcEngine.IssueBootstrapPairing(10 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	rpcSrv := httptest.NewServer(rpcEngine.Handler())
	defer rpcSrv.Close()

	localDir := t.TempDir()
	agLog := filepath.Join(localDir, "ag", "brain", "conv-pair", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(agLog), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(agLog, []byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:10:00Z","content":"<USER_REQUEST>\nPAIRED_SYNC_MARKER 自动配对测试\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:10:05Z","content":"配对后立即完成首次加密同步。"}`,
	}, "\n")+"\n"), 0o644)

	disableWSL := false
	enableSource := true
	cfgPath := filepath.Join(localDir, "config.toml")
	cfg := config.ClientConfig{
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

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := New(cfg, nil, "test", nil)
	d.SetConfigPath(cfgPath)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	errCh := make(chan error, 1)
	go func() { errCh <- d.ServeListener(ctx, ln) }()

	var hs *webStatusSnapshot
	var ok bool
	for i := 0; i < 40; i++ {
		if stRes, hok := CheckHealth(addr); hok {
			hs = &webStatusSnapshot{Status: stRes.Status}
			ok = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ok || hs.Status != "unconfigured" {
		t.Fatalf("expected unconfigured health status, ok=%v hs=%+v", ok, hs)
	}

	// /mcp returns 503 while unconfigured.
	preMCP, err := http.Post("http://"+addr+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil || preMCP.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /mcp while unconfigured, got %v %v", err, preMCP)
	}
	_ = preMCP.Body.Close()

	// Probe server URL & complete pairing.
	probeRes, err := http.Post("http://"+addr+"/api/pair/probe", "application/json",
		strings.NewReader(`{"input":"`+rpcSrv.URL+`"}`))
	if err != nil || probeRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/pair/probe failed: %v %v", err, probeRes)
	}
	var probeOut struct {
		ServerPubKey string `json:"server_pubkey"`
		Fingerprint  string `json:"fingerprint"`
	}
	_ = json.NewDecoder(probeRes.Body).Decode(&probeOut)
	_ = probeRes.Body.Close()
	if probeOut.ServerPubKey == "" || probeOut.Fingerprint == "" {
		t.Fatalf("unexpected probe response: %+v", probeOut)
	}

	compBody, _ := json.Marshal(map[string]any{
		"server_url":    rpcSrv.URL,
		"server_pubkey": probeOut.ServerPubKey,
		"code":          code,
		"device_name":   "Paired Win Box",
	})
	compRes, err := http.Post("http://"+addr+"/api/pair/complete", "application/json", strings.NewReader(string(compBody)))
	if err != nil || compRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/pair/complete failed: %v %v", err, compRes)
	}
	_ = compRes.Body.Close()

	savedCfg, err := config.LoadClientConfig(cfgPath)
	if err != nil || savedCfg.ServerURL != rpcSrv.URL || !strings.HasPrefix(savedCfg.DeviceToken, "bt_dev_") {
		t.Fatalf("saved config.toml invalid: err=%v cfg=%+v", err, savedCfg)
	}
	if stNow, okNow := CheckHealth(addr); !okNow || stNow.Status != "ok" {
		t.Fatalf("expected status ok immediately after pairing, got ok=%v st=%+v", okNow, stNow)
	}

	// Wait briefly for woken syncLoop to push initial turn, then query /mcp without daemon restart.
	var synced bool
	for i := 0; i < 40; i++ {
		mcpRes, err := http.Post("http://"+addr+"/mcp", "application/json",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"baton_briefing","arguments":{}}}`))
		if err == nil && mcpRes.StatusCode == http.StatusOK {
			raw, _ := io.ReadAll(mcpRes.Body)
			_ = mcpRes.Body.Close()
			if strings.Contains(string(raw), "PAIRED_SYNC_MARKER") {
				synced = true
				break
			}
		} else if mcpRes != nil {
			_ = mcpRes.Body.Close()
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !synced {
		t.Fatal("expected synced turn in hot-swapped /mcp briefing without restarting daemon")
	}

	// Create invite for a second device from Web API and claim it directly.
	invRes, err := http.Post("http://"+addr+"/api/pair/create", "application/json", strings.NewReader(`{}`))
	if err != nil || invRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/pair/create failed: %v %v", err, invRes)
	}
	var invOut struct {
		Code    string `json:"code"`
		PairURI string `json:"pair_uri"`
	}
	_ = json.NewDecoder(invRes.Body).Decode(&invOut)
	_ = invRes.Body.Close()
	if invOut.Code == "" || !strings.HasPrefix(invOut.PairURI, "baton://pair?") {
		t.Fatalf("unexpected /api/pair/create output: %+v", invOut)
	}
	u, pub, c, err := rpc.ParsePairURI(invOut.PairURI)
	if err != nil {
		t.Fatalf("ParsePairURI failed: %v", err)
	}
	if _, err := rpc.ClaimPairing(ctx, u, pub, rpc.PairClaimRequest{Code: c, DeviceName: "Second Device"}, rpcSrv.Client()); err != nil {
		t.Fatalf("ClaimPairing from generated invite failed: %v", err)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("daemon exited with error: %v", err)
	}
}

type webStatusSnapshot struct {
	Status string
}

func TestLogFileRotateAndReadTail(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "baton.log")

	// Seed an oversized (>2 MiB) log file to verify single-backup rotation.
	big := make([]byte, maxLogBytes+128)
	for i := range big {
		big[i] = 'A'
	}
	if err := os.WriteFile(logPath, big, 0o600); err != nil {
		t.Fatal(err)
	}

	f, resolved, err := OpenLogFile(logPath)
	if err != nil {
		t.Fatalf("OpenLogFile failed: %v", err)
	}
	if resolved != logPath {
		t.Fatalf("resolved = %q, want %q", resolved, logPath)
	}
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(f, "line-%02d ok\n", i)
	}
	_ = f.Close()

	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup %s.1: %v", logPath, err)
	}
	tail, err := ReadLogTail(logPath, 3)
	if err != nil {
		t.Fatalf("ReadLogTail failed: %v", err)
	}
	if tail != "line-08 ok\nline-09 ok\nline-10 ok\n" {
		t.Fatalf("unexpected tail:\n%q", tail)
	}

	// Verify /api/logs on a running unconfigured Daemon returns written log content.
	f2, _, err := OpenLogFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()

	d := New(config.ClientConfig{ListenAddr: "127.0.0.1:0"}, nil, "test", log.New(f2, "", 0))
	d.SetLogPath(logPath)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- d.ServeListener(ctx, ln) }()

	addr := ln.Addr().String()
	for i := 0; i < 40; i++ {
		if _, ok := CheckHealth(addr); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	res, err := http.Get("http://" + addr + "/api/logs?lines=5")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/logs failed: %v %v", err, res)
	}
	var out struct {
		LogPath string `json:"log_path"`
		Content string `json:"content"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	_ = res.Body.Close()
	if out.LogPath != logPath || !strings.Contains(out.Content, "baton daemon listening") {
		t.Fatalf("unexpected /api/logs response: %+v", out)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("daemon exited with error: %v", err)
	}
}
