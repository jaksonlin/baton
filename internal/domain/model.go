package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrInvalidStatus       = errors.New("invalid status")
	ErrInvalidMemoryKind   = errors.New("invalid memory kind")
	ErrInvalidSupersede    = errors.New("invalid memory supersession")
	ErrValidation          = errors.New("validation failed")
)

// TaskStatus represents the lifecycle state of a cross-device Task.
type TaskStatus string

const (
	TaskStatusActive   TaskStatus = "active"
	TaskStatusBlocked  TaskStatus = "blocked"
	TaskStatusPaused   TaskStatus = "paused"
	TaskStatusDone     TaskStatus = "done"
	TaskStatusArchived TaskStatus = "archived"
)

// Valid reports whether s is a supported task status.
func (s TaskStatus) Valid() bool {
	switch s {
	case TaskStatusActive, TaskStatusBlocked, TaskStatusPaused, TaskStatusDone, TaskStatusArchived:
		return true
	default:
		return false
	}
}

// MemoryKind classifies long-term memories distilled from work sessions.
type MemoryKind string

const (
	MemoryKindPreference  MemoryKind = "preference"
	MemoryKindDecision    MemoryKind = "decision"
	MemoryKindPitfall     MemoryKind = "pitfall"
	MemoryKindFact        MemoryKind = "fact"
	MemoryKindEnvironment MemoryKind = "environment"
)

// Valid reports whether k is a supported memory kind.
func (k MemoryKind) Valid() bool {
	switch k {
	case MemoryKindPreference, MemoryKindDecision, MemoryKindPitfall, MemoryKindFact, MemoryKindEnvironment:
		return true
	default:
		return false
	}
}

// MemoryStatus represents whether a memory is currently believed or retired.
type MemoryStatus string

const (
	MemoryStatusActive     MemoryStatus = "active"
	MemoryStatusSuperseded MemoryStatus = "superseded"
	MemoryStatusRetracted  MemoryStatus = "retracted"
)

// Valid reports whether s is a supported memory status.
func (s MemoryStatus) Valid() bool {
	switch s {
	case MemoryStatusActive, MemoryStatusSuperseded, MemoryStatusRetracted:
		return true
	default:
		return false
	}
}

// Device identifies a user machine bound to a per-device Bearer token.
type Device struct {
	ID            string
	Name          string
	OS            string
	DefaultClient string
	TokenHash     string
	LastSeenAt    *time.Time
	LastWorkspace string
	RevokedAt     *time.Time
	CreatedAt     time.Time
}

// IsRevoked reports whether the device token has been revoked.
func (d Device) IsRevoked() bool {
	return d.RevokedAt != nil
}

// Task is the primary cross-device handoff anchor.
type Task struct {
	ID           string
	Title        string
	Project      string
	Status       TaskStatus
	Goal         string
	CurrentState string
	NextSteps    []string
	LastDeviceID string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Validate checks task invariants.
func (t Task) Validate() error {
	if strings.TrimSpace(t.ID) == "" {
		return fmt.Errorf("%w: task id is required", ErrValidation)
	}
	if strings.TrimSpace(t.Title) == "" {
		return fmt.Errorf("%w: task title is required", ErrValidation)
	}
	if !t.Status.Valid() {
		return fmt.Errorf("%w: task status %q", ErrInvalidStatus, t.Status)
	}
	return nil
}

// ArtifactRef points to a file, git branch, commit, or URL touched during work.
type ArtifactRef struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
	Note string `json:"note,omitempty"`
}

// Checkpoint is an append-only progress snapshot captured on a specific device.
type Checkpoint struct {
	ID        string
	TaskID    string
	DeviceID  string
	Client    string
	Workspace string
	Summary   string
	Decisions []string
	Blockers  []string
	Artifacts []ArtifactRef
	CreatedAt time.Time
}

// Validate checks checkpoint invariants.
func (c Checkpoint) Validate() error {
	if strings.TrimSpace(c.ID) == "" {
		return fmt.Errorf("%w: checkpoint id is required", ErrValidation)
	}
	if strings.TrimSpace(c.TaskID) == "" {
		return fmt.Errorf("%w: task id is required", ErrValidation)
	}
	if strings.TrimSpace(c.DeviceID) == "" {
		return fmt.Errorf("%w: device id is required", ErrValidation)
	}
	if strings.TrimSpace(c.Summary) == "" {
		return fmt.Errorf("%w: summary is required", ErrValidation)
	}
	return nil
}

// Memory represents durable cross-task knowledge with single-lineage supersession.
type Memory struct {
	ID             string
	Kind           MemoryKind
	Scope          string
	Content        string
	SourceTaskID   string
	SourceDeviceID string
	Status         MemoryStatus
	SupersededBy   string
	ValidFrom      time.Time
	ValidUntil     *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Validate checks memory invariants.
func (m Memory) Validate() error {
	if strings.TrimSpace(m.ID) == "" {
		return fmt.Errorf("%w: memory id is required", ErrValidation)
	}
	if !m.Kind.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidMemoryKind, m.Kind)
	}
	if strings.TrimSpace(m.Scope) == "" {
		return fmt.Errorf("%w: scope is required", ErrValidation)
	}
	if strings.TrimSpace(m.Content) == "" {
		return fmt.Errorf("%w: content is required", ErrValidation)
	}
	if !m.Status.Valid() {
		return fmt.Errorf("%w: memory status %q", ErrInvalidStatus, m.Status)
	}
	if m.Status == MemoryStatusSuperseded {
		if strings.TrimSpace(m.SupersededBy) == "" || m.SupersededBy == m.ID {
			return fmt.Errorf("%w: superseded memory requires a distinct successor id", ErrInvalidSupersede)
		}
	}
	if m.ValidUntil != nil && !m.ValidFrom.IsZero() && m.ValidUntil.Before(m.ValidFrom) {
		return fmt.Errorf("%w: valid_until precedes valid_from", ErrValidation)
	}
	return nil
}

// IsActiveAt reports whether the memory is active and in its validity window at t.
func (m Memory) IsActiveAt(t time.Time) bool {
	if m.Status != MemoryStatusActive {
		return false
	}
	if !m.ValidFrom.IsZero() && t.Before(m.ValidFrom) {
		return false
	}
	if m.ValidUntil != nil && t.After(*m.ValidUntil) {
		return false
	}
	return true
}

// Supersede transitions an active memory to superseded by newID, preserving history.
func (m *Memory) Supersede(newID string, at time.Time) error {
	newID = strings.TrimSpace(newID)
	if newID == "" || newID == m.ID {
		return fmt.Errorf("%w: successor id must be non-empty and distinct", ErrInvalidSupersede)
	}
	if m.Status != MemoryStatusActive {
		return fmt.Errorf("%w: cannot supersede memory in status %q", ErrInvalidSupersede, m.Status)
	}
	m.Status = MemoryStatusSuperseded
	m.SupersededBy = newID
	m.UpdatedAt = at
	if m.ValidUntil == nil {
		until := at
		m.ValidUntil = &until
	}
	return nil
}

// RawTurn stores a sanitized IDE conversation increment before or alongside digestion.
type RawTurn struct {
	ID            string
	DeviceID      string
	SourceIDE     string
	SessionID     string
	TurnSeq       int64
	Workspace     string
	GitBranch     string
	ChangedFiles  []string
	UserText      string
	AssistantText string
	DigestedAt    *time.Time
	CreatedAt     time.Time
}
