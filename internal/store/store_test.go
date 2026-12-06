package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"baton/internal/domain"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "baton.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestDeviceAuthAndRevoke(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	ctx := context.Background()

	dev, tok, err := st.CreateDeviceToken(ctx, "office-win", "Office Desktop", "windows", "cursor")
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if !strings.HasPrefix(tok, "bt_dev_") || dev.ID != "office-win" {
		t.Fatalf("unexpected device/token: %+v %q", dev, tok)
	}

	authed, err := st.AuthenticateDevice(ctx, tok)
	if err != nil || authed.ID != "office-win" {
		t.Fatalf("auth failed: %v %+v", err, authed)
	}

	now := time.Now().UTC()
	if err := st.TouchDevice(ctx, dev.ID, `e:\baton`, now); err != nil {
		t.Fatalf("touch device: %v", err)
	}

	if err := st.RevokeDevice(ctx, dev.ID); err != nil {
		t.Fatalf("revoke device: %v", err)
	}
	if _, err := st.AuthenticateDevice(ctx, tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after revoke, got %v", err)
	}
}

func TestTasksCheckpointsAndBriefing(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	ctx := context.Background()

	_, _, err := st.CreateDeviceToken(ctx, "office-win", "Office", "windows", "cursor")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = st.CreateDeviceToken(ctx, "home-mac", "Home Mac", "darwin", "antigravity")
	if err != nil {
		t.Fatal(err)
	}

	// Empty tasks/memories falls back to raw turns in briefing.
	ins, skip, err := st.InsertRawTurns(ctx, []domain.RawTurn{
		{
			DeviceID:      "office-win",
			SourceIDE:     "cursor",
			SessionID:     "sess-1",
			TurnSeq:       1,
			Workspace:     `e:\baton`,
			GitBranch:     "main",
			UserText:      "实现加密 RPC 信道",
			AssistantText: "已完成 X25519 + XChaCha20-Poly1305",
		},
	})
	if err != nil || ins != 1 || skip != 0 {
		t.Fatalf("insert raw turn: ins=%d skip=%d err=%v", ins, skip, err)
	}
	// Duplicate turn must be skipped idempotently.
	ins2, skip2, err := st.InsertRawTurns(ctx, []domain.RawTurn{
		{DeviceID: "office-win", SourceIDE: "cursor", SessionID: "sess-1", TurnSeq: 1},
	})
	if err != nil || ins2 != 0 || skip2 != 1 {
		t.Fatalf("idempotency check failed: ins=%d skip=%d err=%v", ins2, skip2, err)
	}

	fb, err := st.BuildBriefing(ctx, 350)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fb, "近期对话") || !strings.Contains(fb, "X25519") {
		t.Fatalf("unexpected fallback briefing: %s", fb)
	}

	next := []string{"Add FTS5 tests", "Wire MCP server"}
	task, cp1, err := st.AddCheckpoint(ctx, domain.Checkpoint{
		DeviceID:  "office-win",
		Client:    "cursor",
		Workspace: `e:\baton`,
		Summary:   "Completed encrypted RPC transport",
		Decisions: []string{"Use XChaCha20-Poly1305"},
	}, &TaskPatch{
		Title:     "Build Baton M1",
		Project:   "baton",
		Status:    domain.TaskStatusActive,
		Goal:      "Cross-device agent continuity",
		NextSteps: &next,
	})
	if err != nil {
		t.Fatalf("add checkpoint 1: %v", err)
	}
	if task.CurrentState != "Completed encrypted RPC transport" || cp1.TaskID != task.ID {
		t.Fatalf("unexpected task/cp1: %+v %+v", task, cp1)
	}

	task2, cp2, err := st.AddCheckpoint(ctx, domain.Checkpoint{
		TaskID:    task.ID,
		DeviceID:  "home-mac",
		Client:    "antigravity",
		Workspace: "/Users/me/baton",
		Summary:   "Verified FTS5 trigram recall on Mac",
		CreatedAt: cp1.CreatedAt.Add(time.Minute),
	}, nil)
	if err != nil {
		t.Fatalf("add checkpoint 2: %v", err)
	}
	if task2.LastDeviceID != "home-mac" || cp2.TaskID != task.ID {
		t.Fatalf("expected task last_device_id=home-mac, got %+v", task2)
	}

	cps, err := st.ListCheckpoints(ctx, task.ID, 10)
	if err != nil || len(cps) != 2 || cps[0].ID != cp1.ID || cps[1].ID != cp2.ID {
		t.Fatalf("unexpected checkpoint timeline: err=%v cps=%+v", err, cps)
	}

	found, err := st.FindTaskByQuery(ctx, "Baton M1")
	if err != nil || found.ID != task.ID {
		t.Fatalf("FindTaskByQuery failed: err=%v found=%+v", err, found)
	}

	brief, err := st.BuildBriefing(ctx, 350)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(brief, "Build Baton M1") || !strings.Contains(brief, "home-mac") {
		t.Fatalf("briefing missing active task: %s", brief)
	}

	if err := st.UpdateTaskStatus(ctx, task.ID, domain.TaskStatusArchived, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	hits, err := st.Recall(ctx, RecallQuery{Query: "Baton M1", EntityType: "task"})
	if err != nil || len(hits) != 0 {
		t.Fatalf("archived task should be removed from search_index, got %+v (err=%v)", hits, err)
	}
}

func TestMemorySupersessionAndRecall(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	oldMem, err := st.SaveMemory(ctx, domain.Memory{
		Kind:           domain.MemoryKindDecision,
		Scope:          "project:baton",
		Content:        "旧方案：使用 Postgres 和 Milvus 存储跨设备记忆",
		SourceDeviceID: "office-win",
		CreatedAt:      t0,
		UpdatedAt:      t0,
	}, "")
	if err != nil {
		t.Fatalf("save old memory: %v", err)
	}

	newMem, err := st.SaveMemory(ctx, domain.Memory{
		Kind:           domain.MemoryKindDecision,
		Scope:          "project:baton",
		Content:        "新定稿：全链路使用 SQLite WAL 与本地脱敏引擎",
		SourceDeviceID: "home-mac",
		CreatedAt:      t0.Add(time.Hour),
		UpdatedAt:      t0.Add(time.Hour),
	}, oldMem.ID)
	if err != nil {
		t.Fatalf("supersede memory: %v", err)
	}

	// Old superseded memory MUST NOT appear in recall!
	oldHits, err := st.Recall(ctx, RecallQuery{Query: "Milvus"})
	if err != nil {
		t.Fatalf("recall old: %v", err)
	}
	if len(oldHits) != 0 {
		t.Fatalf("superseded memory leaked into recall: %+v", oldHits)
	}

	// 2-char Chinese query ("脱敏") must hit via LIKE fallback.
	zhShort, err := st.Recall(ctx, RecallQuery{Query: "脱敏", DeviceID: "home-mac"})
	if err != nil || len(zhShort) != 1 || zhShort[0].EntityID != newMem.ID {
		t.Fatalf("2-char Chinese recall failed: err=%v hits=%+v", err, zhShort)
	}

	// 3+-char Chinese query ("跨设备") & English ("SQLite") must hit via FTS5 trigram.
	enHits, err := st.Recall(ctx, RecallQuery{Query: "SQLite", Project: "baton", Kind: "decision"})
	if err != nil || len(enHits) != 1 || enHits[0].EntityID != newMem.ID {
		t.Fatalf("FTS5 English recall failed: err=%v hits=%+v", err, enHits)
	}

	// Natural language Chinese query ("之前那个脱敏方案怎么定的") should match.
	nlHits, err := st.Recall(ctx, RecallQuery{Query: "之前那个脱敏方案怎么定的"})
	if err != nil || len(nlHits) != 1 || nlHits[0].EntityID != newMem.ID {
		t.Fatalf("natural language Chinese recall failed: err=%v hits=%+v", err, nlHits)
	}

	// Retracting removes from active search_index.
	if err := st.RetractMemory(ctx, newMem.ID, t0.Add(2*time.Hour)); err != nil {
		t.Fatalf("retract memory: %v", err)
	}
	afterRetract, err := st.Recall(ctx, RecallQuery{Query: "SQLite"})
	if err != nil || len(afterRetract) != 0 {
		t.Fatalf("retracted memory still returned: err=%v hits=%+v", err, afterRetract)
	}
}
