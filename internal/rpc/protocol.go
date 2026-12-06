package rpc

import (
	"time"

	"baton/internal/domain"
	"baton/internal/store"
)

const (
	OpSyncTurns      = "sync.turns"
	OpBriefingGet    = "briefing.get"
	OpTaskResume     = "task.resume"
	OpRecallQuery    = "recall.query"
	OpCheckpointAdd  = "checkpoint.add"
	OpMemoryRemember = "memory.remember"
	OpForget         = "forget"
)

// SyncTurnInput carries one sanitized local IDE turn to the server.
type SyncTurnInput struct {
	SourceIDE     string    `json:"source_ide"`
	SessionID     string    `json:"session_id"`
	TurnSeq       int64     `json:"turn_seq"`
	Workspace     string    `json:"workspace"`
	GitBranch     string    `json:"git_branch,omitempty"`
	ChangedFiles  []string  `json:"changed_files,omitempty"`
	UserText      string    `json:"user_text"`
	AssistantText string    `json:"assistant_text"`
	CreatedAt     time.Time `json:"created_at,omitempty"`
}

type SyncTurnsRequest struct {
	Turns []SyncTurnInput `json:"turns"`
}

type SyncTurnsResponse struct {
	Inserted int `json:"inserted"`
	Skipped  int `json:"skipped"`
}

type BriefingGetRequest struct {
	MaxRunes int `json:"max_runes,omitempty"`
}

type BriefingGetResponse struct {
	Briefing string `json:"briefing"`
}

type TaskResumeRequest struct {
	TaskID          string `json:"task_id,omitempty"`
	Query           string `json:"query,omitempty"`
	CheckpointLimit int    `json:"checkpoint_limit,omitempty"`
}

type TaskResumeResponse struct {
	Task        domain.Task         `json:"task"`
	Checkpoints []domain.Checkpoint `json:"checkpoints"`
	Memories    []domain.Memory     `json:"memories"`
}

type RecallQueryRequest struct {
	Query      string `json:"query"`
	DeviceID   string `json:"device_id,omitempty"`
	Project    string `json:"project,omitempty"`
	Kind       string `json:"kind,omitempty"`
	EntityType string `json:"entity_type,omitempty"`
	Since      string `json:"since,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

type RecallQueryResponse struct {
	Hits []store.RecallHit `json:"hits"`
}

type CheckpointAddRequest struct {
	TaskID       string               `json:"task_id,omitempty"`
	TaskTitle    string               `json:"task_title,omitempty"`
	Project      string               `json:"project,omitempty"`
	Status       string               `json:"status,omitempty"`
	Goal         string               `json:"goal,omitempty"`
	CurrentState string               `json:"current_state,omitempty"`
	NextSteps    *[]string            `json:"next_steps,omitempty"`
	Client       string               `json:"client,omitempty"`
	Workspace    string               `json:"workspace,omitempty"`
	Summary      string               `json:"summary"`
	Decisions    []string             `json:"decisions,omitempty"`
	Blockers     []string             `json:"blockers,omitempty"`
	Artifacts    []domain.ArtifactRef `json:"artifacts,omitempty"`
}

type CheckpointAddResponse struct {
	Task       domain.Task       `json:"task"`
	Checkpoint domain.Checkpoint `json:"checkpoint"`
}

type MemoryRememberRequest struct {
	Kind         string `json:"kind"`
	Scope        string `json:"scope"`
	Content      string `json:"content"`
	TaskID       string `json:"task_id,omitempty"`
	SupersedesID string `json:"supersedes_id,omitempty"`
}

type MemoryRememberResponse struct {
	Memory domain.Memory `json:"memory"`
}

type ForgetRequest struct {
	TargetType string `json:"target_type"` // "memory" or "task"
	ID         string `json:"id"`
	TaskStatus string `json:"task_status,omitempty"` // optional "done" or "archived" (default "archived")
}

type ForgetResponse struct {
	Status string `json:"status"`
}
