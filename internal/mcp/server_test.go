package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/crypto"
	"baton/internal/rpc"
	"baton/internal/store"
)

func TestMCPCrossDeviceStdioFlow(t *testing.T) {
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	_, tokA, _ := st.CreateDeviceToken(ctx, "office-win", "Office", "windows", "cursor")
	_, tokB, _ := st.CreateDeviceToken(ctx, "home-mac", "Home", "darwin", "antigravity")

	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := httptest.NewServer(rpc.NewServer(st, priv, nil, nil).Handler())
	defer httpSrv.Close()

	pubB64 := crypto.EncodePublicKey(priv.PublicKey())
	clientA, err := rpc.NewClient(httpSrv.URL, pubB64, tokA, httpSrv.Client())
	if err != nil {
		t.Fatal(err)
	}
	clientB, err := rpc.NewClient(httpSrv.URL, pubB64, tokB, httpSrv.Client())
	if err != nil {
		t.Fatal(err)
	}

	// Device A logs a checkpoint and an initial decision via encrypted RPC.
	cpRes, err := clientA.AddCheckpoint(ctx, rpc.CheckpointAddRequest{
		TaskTitle: "MCP Cross-Device Verification",
		Project:   "baton",
		Status:    "active",
		Workspace: `e:\baton`,
		Summary:   "Built stdio MCP server on office Windows",
		NextSteps: &[]string{"Verify from Mac Antigravity"},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldMem, err := clientA.Remember(ctx, rpc.MemoryRememberRequest{
		Kind:    "decision",
		Scope:   "project:baton",
		Content: "Initial transport HTTP_PLAINTEXT_ONLY",
		TaskID:  cpRes.Task.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Device B starts stdio MCP server and runs initialize -> tools/list -> all 6 tool calls.
	reqs := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"baton_briefing","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"baton_resume_task","arguments":{"query":"MCP Cross-Device"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"baton_remember","arguments":{"kind":"decision","scope":"project:baton","content":"Final transport XChaCha20_AEAD","supersedes_id":"` + oldMem.Memory.ID + `"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"baton_recall","arguments":{"query":"XChaCha20_AEAD"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"baton_checkpoint","arguments":{"task_id":"` + cpRes.Task.ID + `","summary":"Verified all 6 tools from Mac"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"baton_forget","arguments":{"target_type":"task","id":"` + cpRes.Task.ID + `","task_status":"done"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	mcpSrv := NewServer(clientB, "test-1.0")
	if err := mcpSrv.Serve(ctx, strings.NewReader(reqs), &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 8 {
		t.Fatalf("expected 8 JSON-RPC responses (notification omitted), got %d:\n%s", len(lines), out.String())
	}

	// Verify tools/list returned exact 6 tools.
	var listResp struct {
		ID     int `json:"id"`
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil || len(listResp.Result.Tools) != 6 {
		t.Fatalf("expected 6 tools, got %+v err=%v", listResp, err)
	}

	// Verify briefing, resume, remember+supersede, recall, checkpoint, forget texts.
	if !strings.Contains(lines[2], "MCP Cross-Device Verification") {
		t.Fatalf("briefing response missing task: %s", lines[2])
	}
	if !strings.Contains(lines[3], "office-win") || !strings.Contains(lines[3], "Built stdio MCP server") {
		t.Fatalf("resume response missing device A context: %s", lines[3])
	}
	if !strings.Contains(lines[4], "superseded "+oldMem.Memory.ID) {
		t.Fatalf("remember response missing supersession note: %s", lines[4])
	}
	if !strings.Contains(lines[5], "Final transport XChaCha20_AEAD") {
		t.Fatalf("recall response missing new memory: %s", lines[5])
	}
	if !strings.Contains(lines[6], "device=home-mac") {
		t.Fatalf("checkpoint response missing home-mac attribution: %s", lines[6])
	}
	if !strings.Contains(lines[7], "status=done") {
		t.Fatalf("forget response missing done status: %s", lines[7])
	}
}

func TestMCPStreamableHTTP(t *testing.T) {
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	_, tok, _ := st.CreateDeviceToken(ctx, "win-tray", "Win Tray", "windows", "mixed")
	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	rpcSrv := httptest.NewServer(rpc.NewServer(st, priv, nil, nil).Handler())
	defer rpcSrv.Close()

	client, err := rpc.NewClient(rpcSrv.URL, crypto.EncodePublicKey(priv.PublicKey()), tok, rpcSrv.Client())
	if err != nil {
		t.Fatal(err)
	}
	_, _ = client.AddCheckpoint(ctx, rpc.CheckpointAddRequest{
		TaskTitle: "HTTP MCP Check",
		Project:   "baton",
		Status:    "active",
		Summary:   "Serving MCP over localhost HTTP",
	})

	mcpHTTP := httptest.NewServer(NewServer(client, "test-http").HTTPHandler())
	defer mcpHTTP.Close()

	post := func(body string, origin string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, mcpHTTP.URL, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := mcpHTTP.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// Non-local origin must be blocked.
	if code, _ := post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, "https://evil.example"); code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", code)
	}

	// Notification returns 202.
	if code, _ := post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, ""); code != http.StatusAccepted {
		t.Fatalf("expected 202 for notification, got %d", code)
	}

	// tools/list returns 6 tools.
	code, listBody := post(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "http://127.0.0.1:7788")
	if code != http.StatusOK || !strings.Contains(listBody, "baton_briefing") {
		t.Fatalf("tools/list failed: code=%d body=%s", code, listBody)
	}

	// tools/call baton_briefing succeeds.
	code, briefBody := post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"baton_briefing","arguments":{}}}`, "")
	if code != http.StatusOK || !strings.Contains(briefBody, "HTTP MCP Check") {
		t.Fatalf("tools/call briefing failed: code=%d body=%s", code, briefBody)
	}
}
