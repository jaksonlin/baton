package digest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"baton/internal/domain"
	"baton/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestWorkerDebounceBatchAndSupersede(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	ctx := context.Background()

	oldMem, err := st.SaveMemory(ctx, domain.Memory{
		Kind:           domain.MemoryKindDecision,
		Scope:          "project:baton",
		Content:        "旧方案：使用同步阻塞 LLM 提取",
		SourceDeviceID: "office-win",
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = st.InsertRawTurns(ctx, []domain.RawTurn{
		{
			DeviceID:      "office-win",
			SourceIDE:     "cursor",
			SessionID:     "s-1",
			TurnSeq:       1,
			Workspace:     `e:\baton`,
			UserText:      "改用防抖批处理消化器",
			AssistantText: "已决定使用 60s 防抖批处理，替代旧的同步阻塞模型",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		patchJSON := `{
			"upsert_tasks": [{
				"title": "Baton Digest Worker",
				"project": "baton",
				"status": "active",
				"goal": "Async debounced digestion",
				"current_state": "Switched to 60s debounced batching",
				"next_steps": ["Verify RPC endpoint"]
			}],
			"add_checkpoints": [{
				"task_title": "Baton Digest Worker",
				"summary": "Adopted debounced batch worker",
				"decisions": ["60s debounce per session"]
			}],
			"upsert_memories": [{
				"kind": "decision",
				"scope": "project:baton",
				"content": "新方案：60s 防抖异步批处理消化器",
				"supersedes_id": "` + oldMem.ID + `"
			}]
		}`
		resp, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "```json\n" + patchJSON + "\n```"}},
			},
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)
	}))
	defer srv.Close()

	worker := NewWorker(st, Config{
		BaseURL:   srv.URL,
		APIKey:    "test-key",
		Model:     "gpt-4o-mini",
		Debounce:  40 * time.Millisecond,
		BatchSize: 10,
	})
	worker.Start(ctx)
	defer worker.Stop()

	worker.Notify("office-win", "s-1", 1)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		undigested, err := st.ListUndigestedTurns(ctx, "office-win", "s-1", 10)
		if err == nil && len(undigested) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if calls.Load() != 1 {
		t.Fatalf("expected 1 LLM digest call, got %d", calls.Load())
	}
	undigested, _ := st.ListUndigestedTurns(ctx, "office-win", "s-1", 10)
	if len(undigested) != 0 {
		t.Fatalf("expected turns marked digested, still remaining: %d", len(undigested))
	}

	tasks, _ := st.ListTasks(ctx, nil, 10)
	if len(tasks) != 1 || tasks[0].Title != "Baton Digest Worker" {
		t.Fatalf("unexpected tasks: %+v", tasks)
	}
	oldHits, _ := st.Recall(ctx, store.RecallQuery{Query: "同步阻塞", EntityType: "memory"})
	if len(oldHits) != 0 {
		t.Fatalf("old memory should be superseded and excluded from recall: %+v", oldHits)
	}
	activeMems, _ := st.ListActiveMemories(ctx, "", "", 10)
	for _, m := range activeMems {
		if m.ID == oldMem.ID {
			t.Fatalf("old memory %s still active", oldMem.ID)
		}
	}
	newHits, _ := st.Recall(ctx, store.RecallQuery{Query: "防抖异步", EntityType: "memory"})
	if len(newHits) == 0 || !strings.Contains(newHits[0].Snippet, "60s") {
		t.Fatalf("expected new memory in recall, got %+v", newHits)
	}
}

func TestWorkerDegradesGracefullyWithoutKeyOrOnError(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	ctx := context.Background()

	_, _, err := st.InsertRawTurns(ctx, []domain.RawTurn{
		{
			DeviceID:      "dev-a",
			SourceIDE:     "antigravity",
			SessionID:     "s-err",
			TurnSeq:       1,
			UserText:      "排查 SQLite WAL 问题",
			AssistantText: "已设置 SetMaxOpenConns(1)",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// No APIKey -> pure FTS5 mode.
	noKeyWorker := NewWorker(st, Config{Debounce: 10 * time.Millisecond})
	noKeyWorker.Notify("dev-a", "s-err", 1)
	if err := noKeyWorker.DigestSession(ctx, "dev-a", "s-err"); err != nil {
		t.Fatalf("expected nil error without key, got %v", err)
	}

	// Upstream 500 -> returns error, turns stay undigested and searchable via FTS5.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}))
	defer errSrv.Close()

	failingWorker := NewWorker(st, Config{BaseURL: errSrv.URL, APIKey: "k", Debounce: time.Second})
	if err := failingWorker.DigestSession(ctx, "dev-a", "s-err"); err == nil {
		t.Fatal("expected error on HTTP 500")
	}

	undigested, _ := st.ListUndigestedTurns(ctx, "dev-a", "s-err", 10)
	if len(undigested) != 1 {
		t.Fatalf("undigested turn must be preserved on LLM failure, got %d", len(undigested))
	}
	hits, _ := st.Recall(ctx, store.RecallQuery{Query: "SetMaxOpenConns"})
	if len(hits) != 1 {
		t.Fatalf("raw turn should remain FTS5 searchable on digest failure, got %+v", hits)
	}
}
