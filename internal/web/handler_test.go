package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"baton/internal/config"
	"baton/internal/crypto"
	"baton/internal/rpc"
	"baton/internal/store"
)

type fakeSyncCtrl struct {
	status SyncStatus
}

func (f *fakeSyncCtrl) Status() SyncStatus { return f.status }
func (f *fakeSyncCtrl) TriggerSync(context.Context) (SyncStatus, error) {
	f.status.LastInserted = 2
	f.status.TotalPushed += 2
	return f.status, nil
}

func TestWebHandlerRoutesAndGuards(t *testing.T) {
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	_, tok, _ := st.CreateDeviceToken(ctx, "office-win", "Office", "windows", "mixed")
	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	rpcSrv := httptest.NewServer(rpc.NewServer(st, priv, nil, nil).Handler())
	defer rpcSrv.Close()

	pub := crypto.EncodePublicKey(priv.PublicKey())
	client, err := rpc.NewClient(rpcSrv.URL, pub, tok, rpcSrv.Client())
	if err != nil {
		t.Fatal(err)
	}

	cpRes, err := client.AddCheckpoint(ctx, rpc.CheckpointAddRequest{
		TaskTitle: "Web Console Task",
		Project:   "baton",
		Status:    "active",
		Summary:   "Initial checkpoint",
	})
	if err != nil {
		t.Fatal(err)
	}

	ctrl := &fakeSyncCtrl{status: SyncStatus{Status: "ok", ListenAddr: "127.0.0.1:7788", WSLDistros: []string{"Ubuntu-26.04"}, ActiveSources: []string{"zcode", "claude"}}}
	disableWSL := false
	cfg := config.ClientConfig{
		ServerURL:             rpcSrv.URL,
		ServerPubKey:          pub,
		DeviceToken:           tok,
		ListenAddr:            "127.0.0.1:7788",
		AutoDiscoverWSL:       &disableWSL,
		DisableDefaultSources: true,
	}
	webSrv := httptest.NewServer(NewHandler(client, cfg, ctrl))
	defer webSrv.Close()

	// Embedded index page loads.
	res, err := http.Get(webSrv.URL + "/")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET / failed: %v %v", err, res)
	}
	_ = res.Body.Close()

	// Non-local origin POST rejected with 403.
	evilReq, _ := http.NewRequest(http.MethodPost, webSrv.URL+"/api/sync", strings.NewReader("{}"))
	evilReq.Header.Set("Origin", "https://evil.example")
	evilRes, err := webSrv.Client().Do(evilReq)
	if err != nil || evilRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin POST, got %v %v", err, evilRes)
	}
	_ = evilRes.Body.Close()

	// Trigger sync works.
	syncRes, err := http.Post(webSrv.URL+"/api/sync", "application/json", strings.NewReader("{}"))
	if err != nil || syncRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/sync failed: %v %v", err, syncRes)
	}
	_ = syncRes.Body.Close()

	// Create memory -> retract -> restore.
	memRes, err := http.Post(webSrv.URL+"/api/memories", "application/json",
		strings.NewReader(`{"kind":"decision","scope":"global","content":"WEB_MEMORY_1"}`))
	if err != nil || memRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/memories failed: %v %v", err, memRes)
	}
	var created struct {
		Memory struct {
			ID string `json:"ID"`
		} `json:"memory"`
	}
	_ = json.NewDecoder(memRes.Body).Decode(&created)
	_ = memRes.Body.Close()

	retRes, _ := http.Post(webSrv.URL+"/api/memories/"+created.Memory.ID+"/retract", "application/json", strings.NewReader("{}"))
	if retRes.StatusCode != http.StatusOK {
		t.Fatalf("retract failed: %d", retRes.StatusCode)
	}
	_ = retRes.Body.Close()

	restRes, _ := http.Post(webSrv.URL+"/api/memories/"+created.Memory.ID+"/restore", "application/json", strings.NewReader("{}"))
	if restRes.StatusCode != http.StatusOK {
		t.Fatalf("restore failed: %d", restRes.StatusCode)
	}
	_ = restRes.Body.Close()

	// Update task.
	updRes, _ := http.Post(webSrv.URL+"/api/tasks/"+cpRes.Task.ID, "application/json",
		strings.NewReader(`{"status":"done","current_state":"Finished via web"}`))
	if updRes.StatusCode != http.StatusOK {
		t.Fatalf("update task failed: %d", updRes.StatusCode)
	}
	_ = updRes.Body.Close()

	// Overview rollups + task merge route.
	fragRes, err := client.AddCheckpoint(ctx, rpc.CheckpointAddRequest{
		TaskTitle: "Frag Web Task",
		Project:   "baton",
		Status:    "active",
		Summary:   "Sub step",
	})
	if err != nil {
		t.Fatal(err)
	}
	ovHttp, err := http.Get(webSrv.URL + "/api/overview")
	if err != nil || ovHttp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/overview failed: %v %v", err, ovHttp)
	}
	var ovData rpc.OverviewGetResponse
	_ = json.NewDecoder(ovHttp.Body).Decode(&ovData)
	_ = ovHttp.Body.Close()
	if len(ovData.Projects) == 0 || ovData.TaskMetrics[cpRes.Task.ID].CheckpointCount != 1 {
		t.Fatalf("expected project rollup & task metrics, got projects=%+v metrics=%+v", ovData.Projects, ovData.TaskMetrics)
	}
	mrgRes, err := http.Post(webSrv.URL+"/api/tasks/"+fragRes.Task.ID+"/merge", "application/json",
		strings.NewReader(`{"target_task_id":"`+cpRes.Task.ID+`"}`))
	if err != nil || mrgRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/tasks/.../merge failed: %v %v", err, mrgRes)
	}
	_ = mrgRes.Body.Close()
	taskRes, _ := http.Get(webSrv.URL + "/api/tasks/" + cpRes.Task.ID)
	var resumeOut rpc.TaskResumeResponse
	_ = json.NewDecoder(taskRes.Body).Decode(&resumeOut)
	_ = taskRes.Body.Close()
	if len(resumeOut.Checkpoints) != 2 {
		t.Fatalf("expected 2 merged checkpoints, got %d", len(resumeOut.Checkpoints))
	}

	// Create device + snippets.
	devRes, err := http.Post(webSrv.URL+"/api/devices", "application/json",
		strings.NewReader(`{"id":"home-mac","name":"Mac","os":"darwin","default_client":"antigravity"}`))
	if err != nil || devRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/devices failed: %v %v", err, devRes)
	}
	var devOut map[string]any
	_ = json.NewDecoder(devRes.Body).Decode(&devOut)
	_ = devRes.Body.Close()
	if !strings.Contains(devOut["config_toml"].(string), "bt_dev_") || !strings.Contains(devOut["mcp_http_json"].(string), "127.0.0.1:7788/mcp") {
		t.Fatalf("missing generated snippets: %+v", devOut)
	}

	// Cross-origin POST /api/ingest rejected with 403.
	badIngestReq, _ := http.NewRequest(http.MethodPost, webSrv.URL+"/api/ingest",
		strings.NewReader(`{"source_ide":"codex","user_text":"hi","assistant_text":"ok"}`))
	badIngestReq.Header.Set("Origin", "https://evil.example")
	badIngestRes, err := webSrv.Client().Do(badIngestReq)
	if err != nil || badIngestRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin POST /api/ingest, got %v %v", err, badIngestRes)
	}
	_ = badIngestRes.Body.Close()

	// Missing source_ide rejected with 400.
	missRes, err := http.Post(webSrv.URL+"/api/ingest", "application/json",
		strings.NewReader(`{"user_text":"hi","assistant_text":"ok"}`))
	if err != nil || missRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when source_ide is missing, got %v %v", err, missRes)
	}
	_ = missRes.Body.Close()

	// POST /api/ingest redacts secrets locally before RPC push and stores in SQLite.
	ingRes, err := http.Post(webSrv.URL+"/api/ingest", "application/json",
		strings.NewReader(`{"source_ide":"codex","session_id":"cx-hook-1","workspace":"/tmp/ws","user_text":"WEB_INGEST_MARKER key sk-proj-secret1234567890abcdef","assistant_text":"WEB_INGEST_MARKER reply AIzaSyDummySecretKey1234567890"}`))
	if err != nil || ingRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/ingest failed: %v %v", err, ingRes)
	}
	var ingOut struct {
		Inserted int `json:"inserted"`
		Skipped  int `json:"skipped"`
	}
	_ = json.NewDecoder(ingRes.Body).Decode(&ingOut)
	_ = ingRes.Body.Close()
	if ingOut.Inserted != 1 {
		t.Fatalf("expected inserted=1 from /api/ingest, got %+v", ingOut)
	}

	hits, err := st.Recall(ctx, store.RecallQuery{Query: "WEB_INGEST_MARKER", Limit: 5})
	if err != nil || len(hits) == 0 {
		t.Fatalf("expected WEB_INGEST_MARKER in store, hits=%d err=%v", len(hits), err)
	}
	foundRedacted := false
	for _, h := range hits {
		if strings.Contains(h.Snippet, "sk-proj-secret") || strings.Contains(h.Snippet, "AIzaSyDummySecret") {
			t.Fatalf("secret leaked in store snippet: %q", h.Snippet)
		}
		if strings.Contains(h.Snippet, "[REDACTED") {
			foundRedacted = true
		}
	}
	if !foundRedacted {
		t.Fatalf("expected [REDACTED token marker in stored snippet, got: %#v", hits)
	}

	// Verify /api/status exposes active_sources.
	stRes, err := http.Get(webSrv.URL + "/api/status")
	if err != nil || stRes.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/status failed: %v %v", err, stRes)
	}
	var stOut SyncStatus
	_ = json.NewDecoder(stRes.Body).Decode(&stOut)
	_ = stRes.Body.Close()
	if len(stOut.ActiveSources) != 2 || stOut.ActiveSources[0] != "zcode" || stOut.ActiveSources[1] != "claude" {
		t.Fatalf("unexpected active_sources in /api/status: %v", stOut.ActiveSources)
	}

	// Verify GET and POST /api/discover work and cross-origin POST /api/sources is rejected with 403.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req, _ := http.NewRequest(method, webSrv.URL+"/api/discover", strings.NewReader("{}"))
		dRes, err := webSrv.Client().Do(req)
		if err != nil || dRes.StatusCode != http.StatusOK {
			t.Fatalf("%s /api/discover failed: %v %v", method, err, dRes)
		}
		var rep struct {
			Sources []any `json:"sources"`
		}
		_ = json.NewDecoder(dRes.Body).Decode(&rep)
		_ = dRes.Body.Close()
		if len(rep.Sources) != 7 {
			t.Fatalf("%s /api/discover got %d sources, want 7", method, len(rep.Sources))
		}
	}

	evilSrcReq, _ := http.NewRequest(http.MethodPost, webSrv.URL+"/api/sources", strings.NewReader(`{}`))
	evilSrcReq.Header.Set("Origin", "https://evil.example")
	evilSrcRes, err := webSrv.Client().Do(evilSrcReq)
	if err != nil || evilSrcRes.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin POST /api/sources, got %v %v", err, evilSrcRes)
	}
	_ = evilSrcRes.Body.Close()

	// Stateless POST /api/pair/probe works and unconfigured nil-client handler returns 503 cleanly.
	probeRes, err := http.Post(webSrv.URL+"/api/pair/probe", "application/json",
		strings.NewReader(`{"input":"`+rpcSrv.URL+`"}`))
	if err != nil || probeRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/pair/probe failed: %v %v", err, probeRes)
	}
	_ = probeRes.Body.Close()

	unconfSrv := httptest.NewServer(NewHandler(nil, cfg, nil))
	defer unconfSrv.Close()
	unconfRes, err := http.Get(unconfSrv.URL + "/api/overview")
	if err != nil || unconfRes.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on nil-client /api/overview, got %v %v", err, unconfRes)
	}
	_ = unconfRes.Body.Close()
}

func TestOverviewCacheAndInvalidation(t *testing.T) {
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	_, tok, err := st.CreateDeviceToken(ctx, "cache-win", "Cache PC", "windows", "antigravity")
	if err != nil {
		t.Fatal(err)
	}
	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}

	var rpcCalls atomic.Int32
	rpcHandler := rpc.NewServer(st, priv, nil, nil).Handler()
	rpcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/rpc" {
			rpcCalls.Add(1)
		}
		rpcHandler.ServeHTTP(w, r)
	}))
	defer rpcSrv.Close()

	pub := crypto.EncodePublicKey(priv.PublicKey())
	client, err := rpc.NewClient(rpcSrv.URL, pub, tok, rpcSrv.Client())
	if err != nil {
		t.Fatal(err)
	}
	disableWSL := false
	cfg := config.ClientConfig{
		ServerURL:             rpcSrv.URL,
		ServerPubKey:          pub,
		DeviceToken:           tok,
		ListenAddr:            "127.0.0.1:7788",
		AutoDiscoverWSL:       &disableWSL,
		DisableDefaultSources: true,
	}
	webSrv := httptest.NewServer(NewHandler(client, cfg, &fakeSyncCtrl{status: SyncStatus{Status: "ok"}}))
	defer webSrv.Close()

	getOverview := func(path string) {
		t.Helper()
		res, err := http.Get(webSrv.URL + path)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: %v %v", path, err, res)
		}
		_ = res.Body.Close()
	}

	// First load hits RPC once; second load within TTL hits cache without an RPC call.
	getOverview("/api/overview")
	getOverview("/api/overview")
	if got := rpcCalls.Load(); got != 1 {
		t.Fatalf("expected 1 RPC call after cached repeat GET /api/overview, got %d", got)
	}

	// Explicit refresh=1 bypasses cache.
	getOverview("/api/overview?refresh=1")
	if got := rpcCalls.Load(); got != 2 {
		t.Fatalf("expected 2 RPC calls after ?refresh=1, got %d", got)
	}

	// A write mutation invalidates the overview cache.
	memRes, err := http.Post(webSrv.URL+"/api/memories", "application/json",
		strings.NewReader(`{"kind":"decision","scope":"global","content":"Cache invalidation test rule"}`))
	if err != nil || memRes.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/memories failed: %v %v", err, memRes)
	}
	_ = memRes.Body.Close()

	callsAfterWrite := rpcCalls.Load()
	getOverview("/api/overview")
	if got := rpcCalls.Load(); got != callsAfterWrite+1 {
		t.Fatalf("expected overview cache invalidation after write (before=%d, after=%d)", callsAfterWrite, got)
	}
}
