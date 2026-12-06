package rpc

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"baton/internal/crypto"
	"baton/internal/domain"
	"baton/internal/store"
)

// DigestNotifier triggers asynchronous debounced digestion when new raw turns arrive.
type DigestNotifier interface {
	Notify(deviceID, sessionID string, newCount int)
}

// Server exposes /health and the fully encrypted POST /api/v1/rpc endpoint.
type Server struct {
	store      *store.Store
	serverPriv *ecdh.PrivateKey
	replay     *crypto.ReplayCache
	digest     DigestNotifier
	now        func() time.Time
}

// NewServer creates an encrypted RPC HTTP handler bound to store and serverPriv.
func NewServer(st *store.Store, serverPriv *ecdh.PrivateKey, replay *crypto.ReplayCache, digester DigestNotifier) *Server {
	if replay == nil {
		replay = crypto.NewReplayCache(crypto.DefaultTTL, crypto.DefaultMaxCache)
	}
	return &Server{
		store:      st,
		serverPriv: serverPriv,
		replay:     replay,
		digest:     digester,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// Handler returns the minimal HTTP router exposing only /health and /api/v1/rpc.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /api/v1/rpc", s.handleRPC)
	return mux
}

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	body := http.MaxBytesReader(w, r.Body, 4<<20)
	defer body.Close()

	raw, err := io.ReadAll(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request too large or unreadable"})
		return
	}
	var env crypto.WireEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "malformed envelope"})
		return
	}

	req, keys, err := crypto.OpenRequest(s.serverPriv, env, s.now(), s.replay)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	respPayload := s.dispatch(r.Context(), req)
	respEnv, err := crypto.SealResponse(keys, req.ReqID, respPayload)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to seal response"})
		return
	}
	writeJSON(w, http.StatusOK, respEnv)
}

func (s *Server) dispatch(ctx context.Context, req crypto.RequestPayload) crypto.ResponsePayload {
	dev, err := s.store.AuthenticateDevice(ctx, req.DeviceToken)
	if err != nil {
		return crypto.ResponsePayload{OK: false, Error: "unauthorized device token"}
	}

	var data any
	var opErr error
	switch req.Op {
	case OpSyncTurns:
		data, opErr = s.opSyncTurns(ctx, dev, req.Body)
	case OpBriefingGet:
		_ = s.store.TouchDevice(ctx, dev.ID, "", s.now())
		data, opErr = s.opBriefing(ctx, req.Body)
	case OpTaskResume:
		_ = s.store.TouchDevice(ctx, dev.ID, "", s.now())
		data, opErr = s.opTaskResume(ctx, req.Body)
	case OpRecallQuery:
		_ = s.store.TouchDevice(ctx, dev.ID, "", s.now())
		data, opErr = s.opRecall(ctx, req.Body)
	case OpCheckpointAdd:
		data, opErr = s.opCheckpointAdd(ctx, dev, req.Body)
	case OpMemoryRemember:
		_ = s.store.TouchDevice(ctx, dev.ID, "", s.now())
		data, opErr = s.opMemoryRemember(ctx, dev, req.Body)
	case OpForget:
		_ = s.store.TouchDevice(ctx, dev.ID, "", s.now())
		data, opErr = s.opForget(ctx, req.Body)
	default:
		return crypto.ResponsePayload{OK: false, Error: fmt.Sprintf("unknown op %q", req.Op)}
	}
	if opErr != nil {
		return crypto.ResponsePayload{OK: false, Error: opErr.Error()}
	}

	rawData, err := json.Marshal(data)
	if err != nil {
		return crypto.ResponsePayload{OK: false, Error: err.Error()}
	}
	return crypto.ResponsePayload{OK: true, Data: rawData}
}

func (s *Server) opSyncTurns(ctx context.Context, dev domain.Device, body json.RawMessage) (SyncTurnsResponse, error) {
	var in SyncTurnsRequest
	if err := decodeBody(body, &in); err != nil {
		return SyncTurnsResponse{}, err
	}
	lastWorkspace := ""
	turns := make([]domain.RawTurn, 0, len(in.Turns))
	sessionCounts := make(map[string]int)
	for _, t := range in.Turns {
		if strings.TrimSpace(t.SessionID) == "" {
			continue
		}
		if t.Workspace != "" {
			lastWorkspace = t.Workspace
		}
		turns = append(turns, domain.RawTurn{
			DeviceID:      dev.ID,
			SourceIDE:     t.SourceIDE,
			SessionID:     t.SessionID,
			TurnSeq:       t.TurnSeq,
			Workspace:     t.Workspace,
			GitBranch:     t.GitBranch,
			ChangedFiles:  t.ChangedFiles,
			UserText:      t.UserText,
			AssistantText: t.AssistantText,
			CreatedAt:     t.CreatedAt,
		})
		sessionCounts[t.SessionID]++
	}
	_ = s.store.TouchDevice(ctx, dev.ID, lastWorkspace, s.now())

	inserted, skipped, err := s.store.InsertRawTurns(ctx, turns)
	if err != nil {
		return SyncTurnsResponse{}, err
	}
	if inserted > 0 && s.digest != nil {
		for sessID, cnt := range sessionCounts {
			s.digest.Notify(dev.ID, sessID, cnt)
		}
	}
	return SyncTurnsResponse{Inserted: inserted, Skipped: skipped}, nil
}

func (s *Server) opBriefing(ctx context.Context, body json.RawMessage) (BriefingGetResponse, error) {
	var in BriefingGetRequest
	if err := decodeBody(body, &in); err != nil {
		return BriefingGetResponse{}, err
	}
	b, err := s.store.BuildBriefing(ctx, in.MaxRunes)
	if err != nil {
		return BriefingGetResponse{}, err
	}
	return BriefingGetResponse{Briefing: b}, nil
}

func (s *Server) opTaskResume(ctx context.Context, body json.RawMessage) (TaskResumeResponse, error) {
	var in TaskResumeRequest
	if err := decodeBody(body, &in); err != nil {
		return TaskResumeResponse{}, err
	}
	var task domain.Task
	var err error
	if strings.TrimSpace(in.TaskID) != "" {
		task, err = s.store.GetTask(ctx, in.TaskID)
	} else {
		task, err = s.store.FindTaskByQuery(ctx, in.Query)
	}
	if err != nil {
		return TaskResumeResponse{}, err
	}
	cps, err := s.store.ListCheckpoints(ctx, task.ID, in.CheckpointLimit)
	if err != nil {
		return TaskResumeResponse{}, err
	}
	scope := ""
	if task.Project != "" {
		scope = "project:" + task.Project
	}
	mems, err := s.store.ListActiveMemories(ctx, scope, "", 15)
	if err != nil {
		return TaskResumeResponse{}, err
	}
	return TaskResumeResponse{Task: task, Checkpoints: cps, Memories: mems}, nil
}

func (s *Server) opRecall(ctx context.Context, body json.RawMessage) (RecallQueryResponse, error) {
	var in RecallQueryRequest
	if err := decodeBody(body, &in); err != nil {
		return RecallQueryResponse{}, err
	}
	var sincePtr *time.Time
	if strings.TrimSpace(in.Since) != "" {
		parsed, err := parseSince(in.Since, s.now())
		if err != nil {
			return RecallQueryResponse{}, err
		}
		sincePtr = &parsed
	}
	hits, err := s.store.Recall(ctx, store.RecallQuery{
		Query:      in.Query,
		DeviceID:   in.DeviceID,
		Project:    in.Project,
		Kind:       in.Kind,
		EntityType: in.EntityType,
		Since:      sincePtr,
		Limit:      in.Limit,
	})
	if err != nil {
		return RecallQueryResponse{}, err
	}
	return RecallQueryResponse{Hits: hits}, nil
}

func (s *Server) opCheckpointAdd(ctx context.Context, dev domain.Device, body json.RawMessage) (CheckpointAddResponse, error) {
	var in CheckpointAddRequest
	if err := decodeBody(body, &in); err != nil {
		return CheckpointAddResponse{}, err
	}
	_ = s.store.TouchDevice(ctx, dev.ID, in.Workspace, s.now())

	client := strings.TrimSpace(in.Client)
	if client == "" {
		client = dev.DefaultClient
	}
	if client == "" {
		client = "manual"
	}

	var patch *store.TaskPatch
	if in.TaskTitle != "" || in.Project != "" || in.Status != "" || in.Goal != "" || in.CurrentState != "" || in.NextSteps != nil {
		patch = &store.TaskPatch{
			Title:        in.TaskTitle,
			Project:      in.Project,
			Status:       domain.TaskStatus(strings.TrimSpace(in.Status)),
			Goal:         in.Goal,
			CurrentState: in.CurrentState,
			NextSteps:    in.NextSteps,
		}
	}

	task, cp, err := s.store.AddCheckpoint(ctx, domain.Checkpoint{
		TaskID:    in.TaskID,
		DeviceID:  dev.ID,
		Client:    client,
		Workspace: in.Workspace,
		Summary:   in.Summary,
		Decisions: in.Decisions,
		Blockers:  in.Blockers,
		Artifacts: in.Artifacts,
	}, patch)
	if err != nil {
		return CheckpointAddResponse{}, err
	}
	return CheckpointAddResponse{Task: task, Checkpoint: cp}, nil
}

func (s *Server) opMemoryRemember(ctx context.Context, dev domain.Device, body json.RawMessage) (MemoryRememberResponse, error) {
	var in MemoryRememberRequest
	if err := decodeBody(body, &in); err != nil {
		return MemoryRememberResponse{}, err
	}
	kind := domain.MemoryKind(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = domain.MemoryKindFact
	}
	scope := strings.TrimSpace(in.Scope)
	if scope == "" {
		scope = "global"
	}
	mem, err := s.store.SaveMemory(ctx, domain.Memory{
		Kind:           kind,
		Scope:          scope,
		Content:        strings.TrimSpace(in.Content),
		SourceTaskID:   strings.TrimSpace(in.TaskID),
		SourceDeviceID: dev.ID,
	}, in.SupersedesID)
	if err != nil {
		return MemoryRememberResponse{}, err
	}
	return MemoryRememberResponse{Memory: mem}, nil
}

func (s *Server) opForget(ctx context.Context, body json.RawMessage) (ForgetResponse, error) {
	var in ForgetRequest
	if err := decodeBody(body, &in); err != nil {
		return ForgetResponse{}, err
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return ForgetResponse{}, fmt.Errorf("id is required")
	}
	now := s.now()
	switch strings.ToLower(strings.TrimSpace(in.TargetType)) {
	case "task":
		st := domain.TaskStatus(strings.TrimSpace(in.TaskStatus))
		if st == "" {
			st = domain.TaskStatusArchived
		}
		if err := s.store.UpdateTaskStatus(ctx, id, st, now); err != nil {
			return ForgetResponse{}, err
		}
		return ForgetResponse{Status: string(st)}, nil
	case "memory", "":
		if err := s.store.RetractMemory(ctx, id, now); err != nil {
			return ForgetResponse{}, err
		}
		return ForgetResponse{Status: "retracted"}, nil
	default:
		return ForgetResponse{}, fmt.Errorf("unsupported target_type %q", in.TargetType)
	}
}

func decodeBody(raw json.RawMessage, dst any) error {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func parseSince(raw string, now time.Time) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	if strings.HasSuffix(s, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err == nil && days >= 0 {
			return now.Add(-time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("invalid since format %q (use RFC3339, YYYY-MM-DD, 24h, or 7d)", raw)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
