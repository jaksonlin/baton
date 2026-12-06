package private_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"baton/internal/config"
	"baton/internal/crypto"
	"baton/internal/daemon"
	"baton/internal/domain"
	"baton/internal/private"
	"baton/internal/rpc"
	"baton/internal/store"
)

func TestReadOnlyPrivateModeNeverSendsWritesOverWire(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. Real remote Baton cloud server seeded with one personal cloud memory.
	remoteDir := t.TempDir()
	remoteSt, err := store.Open(filepath.Join(remoteDir, "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer remoteSt.Close()

	_, remoteTok, err := remoteSt.CreateDeviceToken(ctx, "home-pc", "Home PC", "windows", "antigravity")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := remoteSt.SaveMemory(ctx, domain.Memory{
		Kind:           domain.MemoryKindDecision,
		Scope:          "global",
		Content:        "HOME_CLOUD_DECISION: Prefer single Go binary with SQLite WAL",
		SourceDeviceID: "home-pc",
	}, ""); err != nil {
		t.Fatal(err)
	}

	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(remoteDir, "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	rpcEngine := rpc.NewServer(remoteSt, priv, nil, nil)
	spyReplay := crypto.NewReplayCache(crypto.DefaultTTL, 1000)

	var (
		wireMu  sync.Mutex
		seenOps []string
	)
	spyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()

		if r.URL.Path == "/api/v1/rpc" {
			var env crypto.WireEnvelope
			if err := json.Unmarshal(bodyBytes, &env); err == nil {
				req, _, openErr := crypto.OpenRequest(priv, env, time.Now().UTC(), spyReplay)
				if openErr == nil {
					wireMu.Lock()
					seenOps = append(seenOps, req.Op)
					wireMu.Unlock()
					if !rpc.IsReadOnlyOp(req.Op) {
						t.Errorf("SECURITY VIOLATION: remote server received non-readonly RPC op %q", req.Op)
					}
					bodyStr := string(req.Body)
					if strings.Contains(bodyStr, "KINGDEE_INTERNAL_CANARY_999") || strings.Contains(bodyStr, "git.kingdee.internal") {
						t.Errorf("SECURITY VIOLATION: unredacted canary leaked to remote op %s body: %s", req.Op, bodyStr)
					}
				}
			}
		} else {
			t.Errorf("SECURITY VIOLATION: unexpected remote path %s %s", r.Method, r.URL.Path)
		}

		r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		rpcEngine.Handler().ServeHTTP(w, r)
	})
	remoteSrv := httptest.NewServer(spyHandler)
	defer remoteSrv.Close()

	// 2. Local daemon in readonly-private mode with remote_read_enabled = true.
	localDir := t.TempDir()
	agLog := filepath.Join(localDir, "ag", "brain", "conv-work", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(agLog), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(agLog, []byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:10:00Z","content":"<USER_REQUEST>\nFix test harness on git.kingdee.internal\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:10:05Z","content":"Updated runner for KINGDEE_INTERNAL_CANARY_999 cleanly."}`,
	}, "\n")+"\n"), 0o644)

	disableWSL := false
	enableSource := true
	enableRemoteRead := true
	cfg := config.ClientConfig{
		Mode:                  config.ModeReadOnlyPrivate,
		ServerURL:             remoteSrv.URL,
		ServerPubKey:          crypto.EncodePublicKey(priv.PublicKey()),
		DeviceToken:           remoteTok,
		PrivateDBPath:         filepath.Join(localDir, "private.db"),
		RemoteReadEnabled:     &enableRemoteRead,
		RedactTerms:           []string{"KINGDEE_INTERNAL_CANARY_999", "git.kingdee.internal"},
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
	cfg.ApplyDefaults()

	backend, localSt, closeBackend, err := private.OpenBackend(cfg, nil)
	if err != nil {
		t.Fatalf("OpenBackend failed: %v", err)
	}

	d := daemon.New(cfg, backend, "test", nil)
	d.SetLocalBackend(localSt, closeBackend)
	d.SetConfigPath(filepath.Join(localDir, "config.toml"))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	errCh := make(chan error, 1)
	go func() { errCh <- d.ServeListener(ctx, ln) }()

	for i := 0; i < 40; i++ {
		if st, ok := daemon.CheckHealth(addr); ok && st.LastSyncAt != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 3. Exercise every possible write path (Web / MCP / Ingest / Sync / Device admin).
	postOK(t, "http://"+addr+"/api/sync", `{}`)
	postOK(t, "http://"+addr+"/api/ingest", `{"source_ide":"codex","user_text":"LOCAL_INGEST_WORK KINGDEE_INTERNAL_CANARY_999 sk-proj-secret1234567890abcdef","assistant_text":"done"}`)
	memResp := postOK(t, "http://"+addr+"/api/memories", `{"kind":"pitfall","scope":"global","content":"WORK_LOCAL_PITFALL: Always bound HTTP readers; found via KINGDEE_INTERNAL_CANARY_999"}`)
	var createdMem struct {
		Memory struct {
			ID string `json:"ID"`
		} `json:"memory"`
	}
	_ = json.Unmarshal(memResp, &createdMem)
	postOK(t, "http://"+addr+"/api/memories/"+createdMem.Memory.ID+"/retract", `{}`)
	postOK(t, "http://"+addr+"/api/memories/"+createdMem.Memory.ID+"/restore", `{}`)

	// MCP writes + reads.
	postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"baton_remember","arguments":{"kind":"decision","scope":"global","content":"MCP_LOCAL_DECISION: Isolate company turns locally"}}}`)
	postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"baton_checkpoint","arguments":{"task_title":"Test Framework Work","summary":"KINGDEE_INTERNAL_CANARY_999 checkpoint"}}}`)
	briefBytes := postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"baton_briefing","arguments":{}}}`)
	if !strings.Contains(string(briefBytes), "HOME_CLOUD_DECISION") || !strings.Contains(string(briefBytes), "MCP_LOCAL_DECISION") {
		t.Fatalf("expected merged cloud+local briefing, got: %s", string(briefBytes))
	}

	// Recall/resume with canary queries or projects must stay scrubbed and never leak canaries to remote.
	recallBytes := postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"baton_recall","arguments":{"query":"git.kingdee.internal"}}}`)
	if strings.TrimSpace(string(recallBytes)) == "" {
		t.Fatal("empty recall response")
	}
	recallProjBytes := postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":41,"method":"tools/call","params":{"name":"baton_recall","arguments":{"query":"runner","project":"KINGDEE_INTERNAL_CANARY_999"}}}`)
	if strings.TrimSpace(string(recallProjBytes)) == "" {
		t.Fatal("empty project-scoped recall response")
	}
	resumeCanaryBytes := postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"baton_resume_task","arguments":{"query":"KINGDEE_INTERNAL_CANARY_999"}}}`)
	if strings.TrimSpace(string(resumeCanaryBytes)) == "" || strings.Contains(string(resumeCanaryBytes), "unknown tool") {
		t.Fatalf("unexpected baton_resume_task (canary) response: %s", string(resumeCanaryBytes))
	}
	resumeMixedBytes := postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":43,"method":"tools/call","params":{"name":"baton_resume_task","arguments":{"query":"runner git.kingdee.internal"}}}`)
	if strings.TrimSpace(string(resumeMixedBytes)) == "" || strings.Contains(string(resumeMixedBytes), "unknown tool") {
		t.Fatalf("unexpected baton_resume_task (mixed) response: %s", string(resumeMixedBytes))
	}

	// Cloud device admin must fail rather than mutate remote.
	badDevRes, err := http.Post("http://"+addr+"/api/devices", "application/json", strings.NewReader(`{"id":"evil-dev"}`))
	if err != nil || badDevRes.StatusCode == http.StatusOK {
		t.Fatalf("expected error on /api/devices in readonly-private mode, got err=%v status=%v", err, badDevRes)
	}
	if badDevRes != nil {
		_ = badDevRes.Body.Close()
	}

	// 4. Verify zero canary leakage or local writes in remote DB.
	allRemoteHits, err := remoteSt.Recall(ctx, store.RecallQuery{Query: "", Limit: 100})
	if err != nil || len(allRemoteHits) != 1 || !strings.Contains(allRemoteHits[0].Snippet, "HOME_CLOUD_DECISION") {
		t.Fatalf("unexpected remote search_index entries (expected only seeded home memory): hits=%v err=%v", allRemoteHits, err)
	}
	remoteHits, err := remoteSt.Recall(ctx, store.RecallQuery{Query: "KINGDEE_INTERNAL_CANARY_999", Limit: 10})
	if err != nil || len(remoteHits) != 0 {
		t.Fatalf("canary leaked into remote DB: hits=%v err=%v", remoteHits, err)
	}
	localOnlyHits, err := remoteSt.Recall(ctx, store.RecallQuery{Query: "LOCAL_INGEST_WORK", Limit: 10})
	if err != nil || len(localOnlyHits) != 0 {
		t.Fatalf("local ingest leaked into remote DB: hits=%v err=%v", localOnlyHits, err)
	}
	remoteMems, err := remoteSt.ListMemories(ctx, "all", "", 50)
	if err != nil || len(remoteMems) != 1 || !strings.Contains(remoteMems[0].Content, "HOME_CLOUD_DECISION") {
		t.Fatalf("remote memories modified unexpectedly: %+v err=%v", remoteMems, err)
	}

	wireMu.Lock()
	if len(seenOps) == 0 {
		t.Fatal("expected at least 1 read-only remote call during briefing/overview")
	}
	wireMu.Unlock()

	// 5. Export NotebookLM Markdown and assert redaction + no duplicate cloud memory.
	expRes, err := http.Get("http://" + addr + "/api/export/markdown?include_tasks=1")
	if err != nil || expRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/export/markdown failed: %v %v", err, expRes)
	}
	var expOut struct {
		Markdown string `json:"markdown"`
		Count    int    `json:"count"`
	}
	_ = json.NewDecoder(expRes.Body).Decode(&expOut)
	_ = expRes.Body.Close()
	if expOut.Count != 2 {
		t.Fatalf("expected 2 local curated memories exported, got count=%d md:\n%s", expOut.Count, expOut.Markdown)
	}
	if strings.Contains(expOut.Markdown, "KINGDEE_INTERNAL_CANARY_999") || strings.Contains(expOut.Markdown, "HOME_CLOUD_DECISION") {
		t.Fatalf("export leaked redacted canary or duplicated cloud memory:\n%s", expOut.Markdown)
	}
	if !strings.Contains(expOut.Markdown, "WORK_LOCAL_PITFALL") || !strings.Contains(expOut.Markdown, "[REDACTED]") {
		t.Fatalf("unexpected exported markdown:\n%s", expOut.Markdown)
	}

	// Read-only update check over RPC stays read-only (spyHandler asserts IsReadOnlyOp + zero canary).
	updRes := postOK(t, "http://"+addr+"/api/update/check", `{}`)
	if !strings.Contains(string(updRes), `"available":false`) {
		t.Fatalf("expected clean no-release update response, got: %s", string(updRes))
	}

	// Merging two local private tasks stays strictly inside private.db (zero remote writes).
	postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":44,"method":"tools/call","params":{"name":"baton_checkpoint","arguments":{"task_title":"Frag Local Task","summary":"to merge"}}}`)
	ovRes, err := http.Get("http://" + addr + "/api/overview")
	if err != nil || ovRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/overview failed: %v %v", err, ovRes)
	}
	var ovData struct {
		Tasks       []domain.Task       `json:"tasks"`
		Projects    []store.ProjectRollup `json:"projects"`
		TaskMetrics map[string]store.TaskMetrics `json:"task_metrics"`
	}
	_ = json.NewDecoder(ovRes.Body).Decode(&ovData)
	_ = ovRes.Body.Close()
	if len(ovData.Tasks) < 2 || len(ovData.Projects) == 0 || len(ovData.TaskMetrics) == 0 {
		t.Fatalf("expected local tasks + rollups in overview, got tasks=%d projects=%d metrics=%d", len(ovData.Tasks), len(ovData.Projects), len(ovData.TaskMetrics))
	}
	postOK(t, "http://"+addr+"/api/tasks/"+ovData.Tasks[0].ID+"/merge", `{"target_task_id":"`+ovData.Tasks[1].ID+`"}`)

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("daemon exited with error: %v", err)
	}
}

func TestOfflinePrivateModeZeroNetworkTrafficAndHotSwitch(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Trap server that fails immediately if ANY network request arrives.
	trapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("SECURITY VIOLATION: zero-outbound offline private mode sent HTTP %s %s", r.Method, r.URL.Path)
	}))
	defer trapSrv.Close()

	localDir := t.TempDir()
	disableWSL := false
	cfgPath := filepath.Join(localDir, "config.toml")
	cfg := config.ClientConfig{
		ServerURL:             trapSrv.URL,
		ServerPubKey:          "lKYkWUt9T6zXTVNdtjuAiHoK6ZAApaMXXotTs4evpEM=",
		DeviceToken:           "bt_dev_unused_token",
		PrivateDBPath:         filepath.Join(localDir, "private.db"),
		RedactTerms:           []string{"InternalOnlyTerm"},
		ListenAddr:            "127.0.0.1:0",
		BriefingPath:          filepath.Join(localDir, "briefing.md"),
		CursorsPath:           filepath.Join(localDir, "cursors.json"),
		AntigravityDir:        filepath.Join(localDir, "ag"),
		CursorProjectsDir:     filepath.Join(localDir, "cur"),
		AutoDiscoverWSL:       &disableWSL,
		DisableDefaultSources: true,
	}
	cfg.ApplyDefaults()

	// Start unconfigured -> hot-switch to offline readonly-private via POST /api/mode!
	d := daemon.New(cfg, nil, "test", nil)
	d.SetConfigPath(cfgPath)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	errCh := make(chan error, 1)
	go func() { errCh <- d.ServeListener(ctx, ln) }()

	for i := 0; i < 40; i++ {
		if _, ok := daemon.CheckHealth(addr); ok {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	modeRes := postOK(t, "http://"+addr+"/api/mode", `{"mode":"readonly-private","remote_read_enabled":false,"redact_terms":["InternalOnlyTerm"]}`)
	if !strings.Contains(string(modeRes), `"mode":"readonly-private"`) {
		t.Fatalf("unexpected POST /api/mode response: %s", string(modeRes))
	}

	stNow, ok := daemon.CheckHealth(addr)
	if !ok || stNow.Status != "ok" || stNow.Mode != config.ModeReadOnlyPrivate || stNow.RemoteReadEnabled {
		t.Fatalf("unexpected /health after offline mode switch: ok=%v st=%+v", ok, stNow)
	}

	// Verify reads & writes succeed with 0 outbound HTTP calls to trapSrv.
	postOK(t, "http://"+addr+"/api/sync", `{}`)
	postOK(t, "http://"+addr+"/api/ingest", `{"source_ide":"kimi","user_text":"offline check InternalOnlyTerm","assistant_text":"ok"}`)
	postOK(t, "http://"+addr+"/api/memories", `{"kind":"fact","scope":"global","content":"OFFLINE_FACT_1"}`)
	postOK(t, "http://"+addr+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"baton_briefing","arguments":{}}}`)

	imp1 := postOK(t, "http://"+addr+"/api/import/markdown", `{"markdown":"- **[decision | global]** Imported from NotebookLM InternalOnlyTerm\n- Simple bullet note\n"}`)
	if !strings.Contains(string(imp1), `"imported":2`) {
		t.Fatalf("expected 2 imported items, got: %s", string(imp1))
	}
	imp2 := postOK(t, "http://"+addr+"/api/import/markdown", `{"markdown":"- **[decision | global]** Imported from NotebookLM InternalOnlyTerm\n"}`)
	if !strings.Contains(string(imp2), `"skipped":1`) {
		t.Fatalf("expected idempotent skip=1 on duplicate import, got: %s", string(imp2))
	}

	// Offline private mode must also check updates with 0 outbound HTTP calls to trapSrv.
	updRes := postOK(t, "http://"+addr+"/api/update/check", `{}`)
	if !strings.Contains(string(updRes), `"available":false`) {
		t.Fatalf("expected offline update check available=false, got: %s", string(updRes))
	}

	reloaded, err := config.LoadClientConfig(cfgPath)
	if err != nil || !reloaded.IsReadOnlyPrivate() || reloaded.RemoteReadAllowed() {
		t.Fatalf("saved config.toml mismatch: err=%v cfg=%+v", err, reloaded)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("daemon exited with error: %v", err)
	}
}

func postOK(t *testing.T, url, body string) []byte {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s failed: %v", url, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST %s HTTP %d: %s", url, res.StatusCode, string(raw))
	}
	return raw
}
