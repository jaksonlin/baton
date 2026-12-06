package syncer

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/config"
	"baton/internal/crypto"
	"baton/internal/rpc"
	"baton/internal/store"
)

func TestSyncOnceRedactsPushesAndHandlesOutage(t *testing.T) {
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	ctx := context.Background()
	_, tok, err := st.CreateDeviceToken(ctx, "laptop-win", "Laptop", "windows", "mixed")
	if err != nil {
		t.Fatal(err)
	}
	priv, err := crypto.LoadOrCreateServerKey(filepath.Join(t.TempDir(), "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	rpcSrv := rpc.NewServer(st, priv, nil, nil)
	httpSrv := httptest.NewServer(rpcSrv.Handler())
	defer httpSrv.Close()

	// Prepare local fake Antigravity & Cursor transcripts containing raw secrets.
	localDir := t.TempDir()
	agDir := filepath.Join(localDir, "ag")
	agLog := filepath.Join(agDir, "brain", "ag-conv-1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(agLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agLog, []byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:10:00Z","content":"<USER_REQUEST>\n用 key sk-proj-secret1234567890abcdef 测试\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:10:05Z","content":"已验证，GitHub token ghp_1234567890abcdefghijklmnop 切勿泄露。"}`,
	}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	curProjDir := filepath.Join(localDir, "cursor-projects")
	curLog := filepath.Join(curProjDir, "e-baton", "agent-transcripts", "cur-sess-1", "cur-sess-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(curLog), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(curLog, []byte(strings.Join([]string{
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n检查加密 RPC\n</user_query>"}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"text","text":"RPC 已全部走 XChaCha20-Poly1305。"}]}}`,
		`{"type":"turn_ended","status":"success"}`,
	}, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	disableWSL := false
	enableSource := true
	cfg := config.ClientConfig{
		ServerURL:             httpSrv.URL,
		ServerPubKey:          crypto.EncodePublicKey(priv.PublicKey()),
		DeviceToken:           tok,
		BriefingPath:          filepath.Join(localDir, "briefing.md"),
		CursorsPath:           filepath.Join(localDir, "cursors.json"),
		AntigravityDir:        agDir,
		CursorProjectsDir:     curProjDir,
		AutoDiscoverWSL:       &disableWSL,
		DisableDefaultSources: true,
		Sources: map[string]config.SourceConfig{
			"antigravity": {Enabled: &enableSource},
			"cursor":      {Enabled: &enableSource},
		},
	}

	// Simulate temporary offline server first -> cursor MUST NOT advance!
	deadClient, err := rpc.NewClient("http://127.0.0.1:1", cfg.ServerPubKey, tok, nil)
	if err != nil {
		t.Fatal(err)
	}
	offlineSyncer := NewSyncer(cfg, deadClient, nil)
	if _, err := offlineSyncer.SyncOnce(ctx, true); err == nil {
		t.Fatal("expected error while server is offline")
	}
	if _, err := os.Stat(cfg.CursorsPath); !os.IsNotExist(err) {
		t.Fatal("cursors.json must not be saved before server acknowledges turns")
	}

	// Now bring online and run SyncOnce -> turns scrubbed & pushed, briefing written.
	client, err := rpc.NewClient(cfg.ServerURL, cfg.ServerPubKey, cfg.DeviceToken, httpSrv.Client())
	if err != nil {
		t.Fatal(err)
	}
	syncer := NewSyncer(cfg, client, nil)
	stats, err := syncer.SyncOnce(ctx, true)
	if err != nil {
		t.Fatalf("SyncOnce online failed: %v", err)
	}
	if stats.Collected != 2 || stats.Inserted != 2 {
		t.Fatalf("unexpected sync stats: %+v", stats)
	}

	turns, err := st.ListRecentRawTurns(ctx, 10)
	if err != nil || len(turns) != 2 {
		t.Fatalf("expected 2 stored turns, got %d (err=%v)", len(turns), err)
	}
	for _, rt := range turns {
		if strings.Contains(rt.UserText, "sk-proj-") || strings.Contains(rt.AssistantText, "ghp_") {
			t.Fatalf("unredacted secret stored on server: %+v", rt)
		}
	}

	briefData, err := os.ReadFile(cfg.BriefingPath)
	if err != nil || !strings.Contains(string(briefData), "XChaCha20") {
		t.Fatalf("unexpected briefing.md: err=%v content=%q", err, string(briefData))
	}

	// Second pass with unchanged files pushes 0 turns.
	stats2, err := syncer.SyncOnce(ctx, true)
	if err != nil || stats2.Collected != 0 || stats2.Inserted != 0 {
		t.Fatalf("expected 0 turns on second sync, got %+v (err=%v)", stats2, err)
	}
}
