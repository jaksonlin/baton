package store_test

import (
	"context"
	"testing"
	"time"

	"baton/internal/domain"
	"baton/internal/store"
)

func TestRollupsTaskMemoriesAndMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	_, _, _ = st.CreateDeviceToken(ctx, "win-pc", "Win", "windows", "cursor")
	_, _, _ = st.CreateDeviceToken(ctx, "linux-ssh", "Linux", "linux", "kimi")

	now := time.Now().UTC()
	staleAt := now.Add(-10 * 24 * time.Hour)

	// Two tasks under vericanon (one stale by 10 days), plus one task under omni-base.
	tMain, cp1, err := st.AddCheckpoint(ctx, domain.Checkpoint{
		DeviceID:  "win-pc",
		Client:    "cursor",
		Workspace: `e:\Vericanon`,
		Summary:   "Main vericanon task",
	}, &store.TaskPatch{
		Title:   "Vericanon core UI",
		Project: "Vericanon",
		Status:  domain.TaskStatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = cp1

	tFrag, _, err := st.AddCheckpoint(ctx, domain.Checkpoint{
		DeviceID:  "linux-ssh",
		Client:    "kimi",
		Workspace: "/home/alan/workspace/vericanon",
		Summary:   "Frag sub-surface checkpoint",
	}, &store.TaskPatch{
		Title:     "Steward Fragmented Surface",
		Project:   "vericanon",
		Status:    domain.TaskStatusActive,
		NextSteps: &[]string{"Polish drawer layout"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tFrag.UpdatedAt = staleAt
	tFrag, err = st.UpsertTask(ctx, tFrag)
	if err != nil {
		t.Fatal(err)
	}

	// Seed multi-device / multi-IDE raw turns for omni-base (different OS paths).
	_, _, err = st.InsertRawTurns(ctx, []domain.RawTurn{
		{DeviceID: "win-pc", SourceIDE: "zcode", SessionID: "s1", TurnSeq: 1, Workspace: `E:\workspace\omni-base`, UserText: "q1", AssistantText: "a1"},
		{DeviceID: "linux-ssh", SourceIDE: "kimi", SessionID: "s2", TurnSeq: 1, Workspace: `/home/alan/workspace/omni-base`, UserText: "q2", AssistantText: "a2"},
		{DeviceID: "linux-ssh", SourceIDE: "kimi", SessionID: "s2", TurnSeq: 2, Workspace: `/home/alan/github/omni-base`, UserText: "q3", AssistantText: "a3"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Memories with fragmented project:vericanon-ui-redesign scope + superseded + direct task memory.
	m1, err := st.SaveMemory(ctx, domain.Memory{
		Kind:           domain.MemoryKindDecision,
		Scope:          "project:vericanon-ui-redesign",
		Content:        "Keep single pointer drawer",
		SourceTaskID:   tMain.ID,
		SourceDeviceID: "win-pc",
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveMemory(ctx, domain.Memory{
		Kind:           domain.MemoryKindDecision,
		Scope:          "project:vericanon-ui-redesign",
		Content:        "Supersede old pointer drawer rule",
		SourceTaskID:   tFrag.ID,
		SourceDeviceID: "linux-ssh",
	}, m1.ID); err != nil {
		t.Fatal(err)
	}

	tasks, err := st.ListTasks(ctx, nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	rollups, metrics, err := st.BuildRollups(ctx, tasks, now)
	if err != nil {
		t.Fatal(err)
	}

	if metrics[tFrag.ID].StaleDays < 9 {
		t.Fatalf("expected tFrag StaleDays >= 9, got %d", metrics[tFrag.ID].StaleDays)
	}

	var verRollup, omniRollup *store.ProjectRollup
	for i := range rollups {
		switch rollups[i].Project {
		case "vericanon":
			verRollup = &rollups[i]
		case "omni-base":
			omniRollup = &rollups[i]
		}
	}
	if verRollup == nil {
		t.Fatalf("missing vericanon rollup in %+v", rollups)
	}
	if verRollup.ActiveTasks != 2 || verRollup.CheckpointCount != 2 || verRollup.ActiveMemories != 1 || verRollup.SupersededMemories != 1 {
		t.Fatalf("unexpected vericanon rollup: %+v", *verRollup)
	}
	if omniRollup == nil || omniRollup.TotalTurns != 3 || omniRollup.UndigestedTurns != 3 || len(omniRollup.Devices) != 2 {
		t.Fatalf("unexpected omni-base rollup: %+v", omniRollup)
	}

	// ListTaskMemories must find prefix-matched project:vericanon-* memories.
	taskMems, err := st.ListTaskMemories(ctx, tMain.ID, "vericanon", 20)
	if err != nil || len(taskMems) != 1 || taskMems[0].Content != "Supersede old pointer drawer rule" {
		t.Fatalf("unexpected ListTaskMemories result: %+v err=%v", taskMems, err)
	}

	// Merge tFrag into tMain -> moves checkpoints & memories, archives tFrag, hides tFrag from recall.
	merged, err := st.MergeTasks(ctx, tFrag.ID, tMain.ID, now)
	if err != nil {
		t.Fatalf("MergeTasks: %v", err)
	}
	if merged.ID != tMain.ID || len(merged.NextSteps) != 1 {
		t.Fatalf("unexpected merged task: %+v", merged)
	}
	cps, err := st.ListCheckpoints(ctx, tMain.ID, 10)
	if err != nil || len(cps) != 2 {
		t.Fatalf("expected 2 checkpoints on target task, got %d err=%v", len(cps), err)
	}
	srcAfter, err := st.GetTask(ctx, tFrag.ID)
	if err != nil || srcAfter.Status != domain.TaskStatusArchived {
		t.Fatalf("expected source archived, got %+v err=%v", srcAfter, err)
	}
	hits, err := st.Recall(ctx, store.RecallQuery{Query: "Fragmented", EntityType: "task", Limit: 10})
	if err != nil || len(hits) != 0 {
		t.Fatalf("archived merged source leaked in recall: hits=%+v err=%v", hits, err)
	}
	dstHits, err := st.Recall(ctx, store.RecallQuery{Query: "Vericanon core", EntityType: "task", Limit: 10})
	if err != nil || len(dstHits) != 1 || dstHits[0].EntityID != tMain.ID {
		t.Fatalf("expected target task in recall, got hits=%+v err=%v", dstHits, err)
	}
}
