package domain

import (
	"errors"
	"testing"
	"time"
)

func TestTaskValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		task    Task
		wantErr error
	}{
		{
			name: "valid active task",
			task: Task{ID: "t-1", Title: "Fix callback timeout", Status: TaskStatusActive},
		},
		{
			name:    "missing id",
			task:    Task{Title: "No ID", Status: TaskStatusActive},
			wantErr: ErrValidation,
		},
		{
			name:    "missing title",
			task:    Task{ID: "t-1", Status: TaskStatusActive},
			wantErr: ErrValidation,
		},
		{
			name:    "invalid status",
			task:    Task{ID: "t-1", Title: "Bad status", Status: TaskStatus("unknown")},
			wantErr: ErrInvalidStatus,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.task.Validate()
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestCheckpointValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		cp      Checkpoint
		wantErr error
	}{
		{
			name: "valid checkpoint",
			cp:   Checkpoint{ID: "c-1", TaskID: "t-1", DeviceID: "office-win", Summary: "Added retry guard"},
		},
		{
			name:    "missing summary",
			cp:      Checkpoint{ID: "c-1", TaskID: "t-1", DeviceID: "office-win"},
			wantErr: ErrValidation,
		},
		{
			name:    "missing device",
			cp:      Checkpoint{ID: "c-1", TaskID: "t-1", Summary: "Done"},
			wantErr: ErrValidation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.cp.Validate()
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestMemoryValidateAndSupersede(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(24 * time.Hour)
	t2 := t1.Add(24 * time.Hour)

	m := Memory{
		ID:        "m-1",
		Kind:      MemoryKindDecision,
		Scope:     "global",
		Content:   "Use SQLite WAL on GCP e2-micro",
		Status:    MemoryStatusActive,
		ValidFrom: t0,
		CreatedAt: t0,
		UpdatedAt: t0,
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("valid memory failed: %v", err)
	}
	if m.IsActiveAt(t0.Add(-time.Second)) {
		t.Fatal("memory should not be active before valid_from")
	}
	if !m.IsActiveAt(t0) || !m.IsActiveAt(t1) {
		t.Fatal("memory should be active from valid_from onwards")
	}

	if err := m.Supersede("", t1); !errors.Is(err, ErrInvalidSupersede) {
		t.Fatalf("expected ErrInvalidSupersede for empty successor, got %v", err)
	}
	if err := m.Supersede("m-1", t1); !errors.Is(err, ErrInvalidSupersede) {
		t.Fatalf("expected ErrInvalidSupersede for self-supersede, got %v", err)
	}

	if err := m.Supersede("m-2", t1); err != nil {
		t.Fatalf("supersede failed: %v", err)
	}
	if m.Status != MemoryStatusSuperseded || m.SupersededBy != "m-2" {
		t.Fatalf("unexpected state after supersede: %+v", m)
	}
	if m.ValidUntil == nil || !m.ValidUntil.Equal(t1) {
		t.Fatalf("expected valid_until=%v, got %v", t1, m.ValidUntil)
	}
	if m.IsActiveAt(t1) || m.IsActiveAt(t2) {
		t.Fatal("superseded memory must not be active")
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("superseded memory should remain valid: %v", err)
	}
	if err := m.Supersede("m-3", t2); !errors.Is(err, ErrInvalidSupersede) {
		t.Fatalf("double supersede must fail with ErrInvalidSupersede, got %v", err)
	}
}

func TestMemoryValidateErrors(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	before := t0.Add(-time.Hour)

	cases := []struct {
		name    string
		mem     Memory
		wantErr error
	}{
		{
			name:    "invalid kind",
			mem:     Memory{ID: "m-1", Kind: MemoryKind("prose"), Scope: "global", Content: "x", Status: MemoryStatusActive},
			wantErr: ErrInvalidMemoryKind,
		},
		{
			name:    "superseded missing successor",
			mem:     Memory{ID: "m-1", Kind: MemoryKindFact, Scope: "global", Content: "x", Status: MemoryStatusSuperseded},
			wantErr: ErrInvalidSupersede,
		},
		{
			name:    "valid_until before valid_from",
			mem:     Memory{ID: "m-1", Kind: MemoryKindFact, Scope: "global", Content: "x", Status: MemoryStatusActive, ValidFrom: t0, ValidUntil: &before},
			wantErr: ErrValidation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.mem.Validate()
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestNewULID(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Millisecond)

	u1 := NewULIDAt(t0)
	u2 := NewULIDAt(t1)
	if len(u1) != 26 || len(u2) != 26 {
		t.Fatalf("unexpected ULID lengths: %d, %d", len(u1), len(u2))
	}
	if u1 == u2 {
		t.Fatalf("expected distinct ULIDs, got %q", u1)
	}
	if !(u1 < u2) {
		t.Fatalf("expected chronological ordering %q < %q", u1, u2)
	}
	for _, ch := range u1 {
		if ch < '0' || (ch > '9' && ch < 'A') || ch > 'Z' || ch == 'I' || ch == 'L' || ch == 'O' || ch == 'U' {
			t.Fatalf("invalid Crockford Base32 rune %q in %q", ch, u1)
		}
	}
	if uNow := NewULID(); len(uNow) != 26 {
		t.Fatalf("expected 26-char ULID, got %q", uNow)
	}
}
