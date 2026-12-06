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
	cfg := config.ClientConfig{
		ServerURL:         rpcSrv.URL,
		ServerPubKey:      crypto.EncodePublicKey(priv.PublicKey()),
		DeviceToken:       tok,
		ListenAddr:        "127.0.0.1:0",
		BriefingPath:      filepath.Join(localDir, "briefing.md"),
		CursorsPath:       filepath.Join(localDir, "cursors.json"),
		AntigravityDir:    filepath.Join(localDir, "ag"),
		CursorProjectsDir: filepath.Join(localDir, "cur"),
		AutoDiscoverWSL:   &disableWSL,
	}

	client, err := rpc.NewClient(cfg.ServerURL, cfg.ServerPubKey, cfg.DeviceToken, rpcSrv.Client())
	if err != nil {
		t.Fatal(err)
	}

	d := New(cfg, client, "test", nil)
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
	_ = syncRes.Body.Close()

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

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("daemon exited with error: %v", err)
	}
}
