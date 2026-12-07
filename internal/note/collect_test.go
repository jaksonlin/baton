package note

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSanitizeForDistill(t *testing.T) {
	t.Parallel()
	raw := strings.Join([]string{
		`Key sk-proj-abcdef1234567890abcd and token bt_dev_abcdef1234567890abcd`,
		`Company ACME_SECRET_PROJ at git.acme.internal and api.dev.corp`,
		`Paths: C:\Users\alice\work\repo and E:\workspace\app and /home/bob/code and /Users/carol/app`,
		`WSL: \\wsl.localhost\Ubuntu-24.04\home\alan\proj`,
		`IPs: 10.66.12.34, 172.18.0.5, 192.168.1.99, version v10.0.26300.1`,
	}, "\n")

	out := SanitizeForDistill(raw, []string{"ACME_SECRET_PROJ"})

	for _, leaked := range []string{
		"sk-proj-abcdef", "bt_dev_abcdef", "ACME_SECRET_PROJ",
		"git.acme.internal", "api.dev.corp",
		`C:\Users\alice`, `E:\workspace`, `/home/bob`, `/Users/carol`,
		`\\wsl.localhost\Ubuntu-24.04`,
		"10.66.12.34", "172.18.0.5", "192.168.1.99",
	} {
		if strings.Contains(out, leaked) {
			t.Fatalf("sanitized text leaked %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, "v10.0.26300.1") {
		t.Fatalf("non-IP Windows build version should be preserved, got:\n%s", out)
	}
	for _, marker := range []string{"<home>", `<drive>\`, "<wsl>", "[PRIVATE_IP]", "[INTERNAL_HOST]", "[REDACTED]"} {
		if !strings.Contains(out, marker) {
			t.Fatalf("expected marker %q in sanitized output:\n%s", marker, out)
		}
	}
}

func TestCollectBatchesIncrementalAndSelfIngestionFilter(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	agDir := filepath.Join(root, "ag")
	stateDir := filepath.Join(root, "state")

	writeConv := func(id string, lines []string) {
		p := filepath.Join(agDir, "brain", id, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeConv("conv-work", []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:00:00Z","content":"<USER_REQUEST>\nFix pool leak on git.secret.internal for PROJ_ALPHA\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:00:05Z","content":"Bounded idle connections and added context timeout."}`,
	})
	writeConv("conv-self-loop", []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T04:00:00Z","content":"` + DistillSentinel + ` distill this"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T04:00:05Z","content":"{\"notes\":[]}"}`,
	})

	cfg := Config{
		VaultDir:                    filepath.Join(root, "vault"),
		StateDir:                    stateDir,
		DisableDefaultHomeDiscovery: true,
		ExtraDirs: map[string][]string{
			"antigravity": {agDir},
		},
		RedactTerms:      []string{"PROJ_ALPHA"},
		MaxTurnsPerBatch: 1,
	}
	cfg.ApplyDefaults()

	res1, err := CollectBatches(cfg, CollectOptions{})
	if err != nil {
		t.Fatalf("CollectBatches: %v", err)
	}
	if res1.TotalTurns != 1 || len(res1.Batches) != 1 || res1.SkippedSelfTurns != 1 {
		t.Fatalf("unexpected collect result: turns=%d batches=%d skipped=%d", res1.TotalTurns, len(res1.Batches), res1.SkippedSelfTurns)
	}
	if strings.Contains(res1.Batches[0].Turns[0].UserText, "PROJ_ALPHA") || strings.Contains(res1.Batches[0].Turns[0].UserText, "git.secret.internal") {
		t.Fatalf("collect batch not sanitized: %+v", res1.Batches[0].Turns[0])
	}
	// CollectBatches must NEVER persist cursors before distillation completes.
	if _, err := os.Stat(cfg.CursorsPath()); !os.IsNotExist(err) {
		t.Fatalf("CollectBatches should not write cursors.json")
	}

	// Simulate partial failure when holding back cursor keys, then retry.
	failed := make(map[string]struct{})
	for _, k := range res1.Batches[0].CursorKeys {
		failed[k] = struct{}{}
	}
	if err := CommitCursors(cfg.CursorsPath(), res1.State, res1.PendingCursors, failed); err != nil {
		t.Fatalf("CommitCursors partial: %v", err)
	}

	resRetry, err := CollectBatches(cfg, CollectOptions{})
	if err != nil {
		t.Fatalf("CollectBatches retry: %v", err)
	}
	if len(resRetry.Batches) != 1 {
		t.Fatalf("expected failed session batch to still be pending, got %d", len(resRetry.Batches))
	}

	// Commit without failures -> next scan should have 0 pending batches.
	if err := CommitCursors(cfg.CursorsPath(), resRetry.State, resRetry.PendingCursors, nil); err != nil {
		t.Fatalf("CommitCursors success: %v", err)
	}
	resEmpty, err := CollectBatches(cfg, CollectOptions{})
	if err != nil {
		t.Fatalf("CollectBatches after commit: %v", err)
	}
	if len(resEmpty.Batches) != 0 {
		t.Fatalf("expected 0 batches after cursor commit, got %d", len(resEmpty.Batches))
	}
}

func TestParseSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	d7, err := ParseSince("7d", now)
	if err != nil || d7.Day() != 30 {
		t.Fatalf("ParseSince(7d) got %v err=%v", d7, err)
	}
	if _, err := ParseSince("bad-since", now); err == nil {
		t.Fatal("expected error for invalid since string")
	}
}
