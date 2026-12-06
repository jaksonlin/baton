package rpc

import (
	"context"
	"errors"
)

// ErrReadOnlyClient is returned whenever an outbound write RPC is blocked by read-only mode.
var ErrReadOnlyClient = errors.New("rpc client is read-only: outbound write blocked")

// Backend abstracts local/remote Baton RPC operations so dual-mode (read-write vs readonly-private)
// callers share a single typed interface enforced at compile time.
type Backend interface {
	SyncTurns(ctx context.Context, req SyncTurnsRequest) (SyncTurnsResponse, error)
	Briefing(ctx context.Context, maxRunes int) (BriefingGetResponse, error)
	ResumeTask(ctx context.Context, req TaskResumeRequest) (TaskResumeResponse, error)
	Recall(ctx context.Context, req RecallQueryRequest) (RecallQueryResponse, error)
	AddCheckpoint(ctx context.Context, req CheckpointAddRequest) (CheckpointAddResponse, error)
	Remember(ctx context.Context, req MemoryRememberRequest) (MemoryRememberResponse, error)
	Forget(ctx context.Context, req ForgetRequest) (ForgetResponse, error)
	Overview(ctx context.Context) (OverviewGetResponse, error)
	UpdateTask(ctx context.Context, req TaskUpdateRequest) (TaskUpdateResponse, error)
	MergeTasks(ctx context.Context, req TaskMergeRequest) (TaskMergeResponse, error)
	ListMemories(ctx context.Context, req MemoryListRequest) (MemoryListResponse, error)
	RestoreMemory(ctx context.Context, id string) (MemoryRestoreResponse, error)
	CreateDevice(ctx context.Context, req DeviceCreateRequest) (DeviceCreateResponse, error)
	RevokeDevice(ctx context.Context, id string) (DeviceRevokeResponse, error)
	CreatePairing(ctx context.Context, req PairCreateRequest) (PairCreateResponse, error)
	CheckUpdate(ctx context.Context) (UpdateCheckResponse, error)
	FetchUpdateChunk(ctx context.Context, req UpdateChunkRequest) (UpdateChunkResponse, error)
}

// IsReadOnlyOp implements a strict allowlist of RPC operations that never mutate remote state.
// Every other operation (present or future) is denied when Client.SetReadOnly(true) is active.
func IsReadOnlyOp(op string) bool {
	switch op {
	case OpBriefingGet,
		OpTaskResume,
		OpRecallQuery,
		OpOverviewGet,
		OpMemoryList,
		OpUpdateCheck,
		OpUpdateChunk:
		return true
	default:
		return false
	}
}
