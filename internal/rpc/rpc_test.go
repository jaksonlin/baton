package rpc

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"baton/internal/crypto"
	"baton/internal/store"
)

type spyNotifier struct {
	mu     sync.Mutex
	events []string
}

func (s *spyNotifier) Notify(deviceID, sessionID string, newCount int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, deviceID+":"+sessionID)
}

func TestEncryptedRPCEndToEndAndWirePrivacy(t *testing.T) {
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	_, tokA, err := st.CreateDeviceToken(ctx, "office-win", "Office", "windows", "cursor")
	if err != nil {
		t.Fatal(err)
	}
	_, tokB, err := st.CreateDeviceToken(ctx, "home-mac", "Home", "darwin", "antigravity")
	if err != nil {
		t.Fatal(err)
	}

	serverPriv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	notifier := &spyNotifier{}
	srv := NewServer(st, serverPriv, nil, notifier)

	// Capture every raw request & response body on the wire to verify zero plaintext leakage.
	var wireLogMu sync.Mutex
	var wireTraffic []string
	capturingHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqBody, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(reqBody))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)

		wireLogMu.Lock()
		wireTraffic = append(wireTraffic, string(reqBody), rec.Body.String())
		wireLogMu.Unlock()

		for k, vs := range rec.Header() {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})

	ts := httptest.NewServer(capturingHandler)
	defer ts.Close()

	// Verify /health works and unknown paths 404.
	hResp, err := http.Get(ts.URL + "/health")
	if err != nil || hResp.StatusCode != http.StatusOK {
		t.Fatalf("/health failed: %v %v", err, hResp)
	}
	_ = hResp.Body.Close()

	uResp, err := http.Get(ts.URL + "/admin")
	if err != nil || uResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on unknown path, got %v %v", err, uResp)
	}
	_ = uResp.Body.Close()

	pubB64 := crypto.EncodePublicKey(serverPriv.PublicKey())
	clientA, err := NewClient(ts.URL, pubB64, tokA, ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	clientB, err := NewClient(ts.URL, pubB64, tokB, ts.Client())
	if err != nil {
		t.Fatal(err)
	}

	// Device A syncs turns + adds checkpoint + saves memory.
	syncRes, err := clientA.SyncTurns(ctx, SyncTurnsRequest{
		Turns: []SyncTurnInput{{
			SourceIDE:     "cursor",
			SessionID:     "sess-rpc-1",
			TurnSeq:       1,
			Workspace:     `e:\baton`,
			GitBranch:     "main",
			UserText:      "CONFIDENTIAL_USER_MARKER_123",
			AssistantText: "CONFIDENTIAL_ASSISTANT_MARKER_456",
		}},
	})
	if err != nil || syncRes.Inserted != 1 {
		t.Fatalf("SyncTurns failed: %+v err=%v", syncRes, err)
	}
	if len(notifier.events) != 1 || notifier.events[0] != "office-win:sess-rpc-1" {
		t.Fatalf("expected digest notification, got %+v", notifier.events)
	}

	next := []string{"Test MCP tools on Mac"}
	cpRes, err := clientA.AddCheckpoint(ctx, CheckpointAddRequest{
		TaskTitle:    "Cross-Device RPC",
		Project:      "baton",
		Status:       "active",
		Goal:         "Zero plaintext over HTTP",
		NextSteps:    &next,
		Workspace:    `e:\baton`,
		Summary:      "Implemented XChaCha20-Poly1305 RPC layer",
		Decisions:    []string{"Reject unencrypted endpoints"},
	})
	if err != nil {
		t.Fatalf("AddCheckpoint failed: %v", err)
	}

	mem1, err := clientA.Remember(ctx, MemoryRememberRequest{
		Kind:    "decision",
		Scope:   "project:baton",
		Content: "OLD_POSTGRES_789",
		TaskID:  cpRes.Task.ID,
	})
	if err != nil {
		t.Fatalf("Remember 1 failed: %v", err)
	}

	// Device B supersedes Device A's memory, resumes task, recalls, and checks briefing.
	_, err = clientB.Remember(ctx, MemoryRememberRequest{
		Kind:         "decision",
		Scope:        "project:baton",
		Content:      "NEW_SQLITE_999",
		TaskID:       cpRes.Task.ID,
		SupersedesID: mem1.Memory.ID,
	})
	if err != nil {
		t.Fatalf("Remember supersede failed: %v", err)
	}

	resumed, err := clientB.ResumeTask(ctx, TaskResumeRequest{Query: "Cross-Device RPC"})
	if err != nil || resumed.Task.ID != cpRes.Task.ID || len(resumed.Checkpoints) != 1 {
		t.Fatalf("ResumeTask failed: %+v err=%v", resumed, err)
	}

	recOld, err := clientB.Recall(ctx, RecallQueryRequest{Query: "OLD_POSTGRES_789", EntityType: "memory"})
	if err != nil || len(recOld.Hits) != 0 {
		t.Fatalf("superseded memory should not return: %+v err=%v", recOld, err)
	}
	recNew, err := clientB.Recall(ctx, RecallQueryRequest{Query: "NEW_SQLITE_999", Since: "24h"})
	if err != nil || len(recNew.Hits) != 1 {
		t.Fatalf("expected new memory hit: %+v err=%v", recNew, err)
	}

	brief, err := clientB.Briefing(ctx, 350)
	if err != nil || !strings.Contains(brief.Briefing, "Cross-Device RPC") {
		t.Fatalf("unexpected briefing: %+v err=%v", brief, err)
	}

	// Verify ZERO plaintext tokens, op names, or user content leaked onto the wire.
	joinedWire := strings.Join(wireTraffic, "\n")
	for _, secret := range []string{
		tokA, tokB, OpSyncTurns, OpCheckpointAdd,
		"CONFIDENTIAL_USER_MARKER_123", "CONFIDENTIAL_ASSISTANT_MARKER_456",
		"OLD_POSTGRES_789", "NEW_SQLITE_999",
	} {
		if strings.Contains(joinedWire, secret) {
			t.Fatalf("plaintext %q leaked onto the HTTP wire!", secret)
		}
	}

	// Revoked token & rogue server pubkey must fail.
	if _, err := clientB.Forget(ctx, ForgetRequest{TargetType: "task", ID: cpRes.Task.ID}); err != nil {
		t.Fatalf("Forget task failed: %v", err)
	}

	// Verify UI management ops (overview, task.update, memory.list, memory.restore, device.create/revoke).
	ov, err := clientB.Overview(ctx)
	if err != nil || len(ov.Devices) < 2 || len(ov.Tasks) < 1 {
		t.Fatalf("Overview failed: %+v err=%v", ov, err)
	}
	updTask, err := clientB.UpdateTask(ctx, TaskUpdateRequest{
		ID:        cpRes.Task.ID,
		Status:    "paused",
		NextSteps: &[]string{"Resume tomorrow"},
	})
	if err != nil || updTask.Task.Status != "paused" || len(updTask.Task.NextSteps) != 1 {
		t.Fatalf("UpdateTask failed: %+v err=%v", updTask, err)
	}
	allMems, err := clientB.ListMemories(ctx, MemoryListRequest{Status: "all"})
	if err != nil || len(allMems.Memories) != 2 {
		t.Fatalf("ListMemories(all) failed: %+v err=%v", allMems, err)
	}
	restored, err := clientB.RestoreMemory(ctx, mem1.Memory.ID)
	if err != nil || restored.Memory.Status != "active" {
		t.Fatalf("RestoreMemory failed: %+v err=%v", restored, err)
	}
	recalledRestored, err := clientB.Recall(ctx, RecallQueryRequest{Query: "OLD_POSTGRES_789", EntityType: "memory"})
	if err != nil || len(recalledRestored.Hits) != 1 {
		t.Fatalf("expected restored memory in recall, got %+v err=%v", recalledRestored, err)
	}
	createdDev, err := clientB.CreateDevice(ctx, DeviceCreateRequest{ID: "ssh-linux", Name: "SSH Box", OS: "linux", DefaultClient: "cursor"})
	if err != nil || !strings.HasPrefix(createdDev.Token, "bt_dev_") {
		t.Fatalf("CreateDevice failed: %+v err=%v", createdDev, err)
	}
	if _, err := clientB.RevokeDevice(ctx, "ssh-linux"); err != nil {
		t.Fatalf("RevokeDevice failed: %v", err)
	}

	if err := st.RevokeDevice(ctx, "home-mac"); err != nil {
		t.Fatal(err)
	}
	if _, err := clientB.Briefing(ctx, 300); err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("expected unauthorized error for revoked device, got %v", err)
	}

	roguePriv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	rogueClient, _ := NewClient(ts.URL, crypto.EncodePublicKey(roguePriv.PublicKey()), tokA, ts.Client())
	if _, err := rogueClient.Briefing(ctx, 300); err == nil {
		t.Fatal("expected failure when pinned to wrong server pubkey")
	}
}
