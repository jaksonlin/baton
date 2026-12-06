package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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

	ctrl := &fakeSyncCtrl{status: SyncStatus{Status: "ok", ListenAddr: "127.0.0.1:7788", WSLDistros: []string{"Ubuntu-26.04"}}}
	cfg := config.ClientConfig{ServerURL: rpcSrv.URL, ServerPubKey: pub, DeviceToken: tok, ListenAddr: "127.0.0.1:7788"}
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
}
