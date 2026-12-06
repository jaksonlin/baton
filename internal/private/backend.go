package private

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"baton/internal/config"
	"baton/internal/domain"
	"baton/internal/redact"
	"baton/internal/rpc"
	"baton/internal/store"
)

// LocalDeviceID identifies turns, checkpoints, and memories persisted strictly inside ~/.baton/private.db.
const LocalDeviceID = "local-private"

// Backend implements rpc.Backend for "readonly-private" mode:
// all writes go exclusively to the local SQLite private store; remote reads (if enabled)
// go through a hard read-only rpc.Client whose outbound write ops are blocked before network I/O.
type Backend struct {
	local       *store.Store
	remote      *rpc.Client
	redactTerms []string
}

var _ rpc.Backend = (*Backend)(nil)

// NewBackend creates a dual-store backend wrapping local SQLite and an optional read-only remote client.
func NewBackend(local *store.Store, remote *rpc.Client, redactTerms []string) (*Backend, error) {
	if local == nil {
		return nil, fmt.Errorf("private backend requires a non-nil local store")
	}
	if remote != nil {
		// Enforce hard read-only fail-closed guard regardless of caller initialization.
		remote.SetReadOnly(true)
	}
	if err := ensureLocalDevice(context.Background(), local); err != nil {
		return nil, err
	}
	return &Backend{
		local:       local,
		remote:      remote,
		redactTerms: append([]string(nil), redactTerms...),
	}, nil
}

// OpenBackend constructs the appropriate rpc.Backend from cfg (read-write remote vs readonly-private).
func OpenBackend(cfg config.ClientConfig, httpClient *http.Client) (rpc.Backend, *store.Store, func(), error) {
	if cfg.IsReadOnlyPrivate() {
		dbPath := cfg.PrivateDBPath
		if strings.TrimSpace(dbPath) == "" {
			dbPath = config.DefaultPrivateDBPath()
		}
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, nil, nil, fmt.Errorf("mkdir private db dir: %w", err)
		}
		st, err := store.Open(dbPath)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("open private db: %w", err)
		}
		var remote *rpc.Client
		if cfg.RemoteReadAllowed() {
			remote, err = rpc.NewClient(cfg.ServerURL, cfg.ServerPubKey, cfg.DeviceToken, httpClient)
			if err != nil {
				_ = st.Close()
				return nil, nil, nil, err
			}
			remote.SetReadOnly(true)
		}
		b, err := NewBackend(st, remote, cfg.RedactTerms)
		if err != nil {
			_ = st.Close()
			return nil, nil, nil, err
		}
		return b, st, func() { _ = st.Close() }, nil
	}

	if !cfg.HasRemoteServer() {
		return nil, nil, nil, fmt.Errorf("server_url, server_pubkey, and device_token are required in read-write mode")
	}
	c, err := rpc.NewClient(cfg.ServerURL, cfg.ServerPubKey, cfg.DeviceToken, httpClient)
	if err != nil {
		return nil, nil, nil, err
	}
	c.SetReadOnly(false)
	return c, nil, func() {}, nil
}

func ensureLocalDevice(ctx context.Context, st *store.Store) error {
	devs, err := st.ListDevices(ctx)
	if err != nil {
		return err
	}
	for _, d := range devs {
		if d.ID == LocalDeviceID {
			return nil
		}
	}
	_, _, err = st.CreateDeviceToken(ctx, LocalDeviceID, "本机私有库 (仅本地)", runtime.GOOS, "mixed")
	return err
}

func (b *Backend) SyncTurns(ctx context.Context, req rpc.SyncTurnsRequest) (rpc.SyncTurnsResponse, error) {
	turns := make([]domain.RawTurn, 0, len(req.Turns))
	lastWS := ""
	for _, t := range req.Turns {
		if strings.TrimSpace(t.SessionID) == "" {
			continue
		}
		ws := redact.TextWithTerms(strings.TrimSpace(t.Workspace), b.redactTerms)
		if ws != "" {
			lastWS = ws
		}
		turns = append(turns, domain.RawTurn{
			DeviceID:      LocalDeviceID,
			SourceIDE:     t.SourceIDE,
			SessionID:     t.SessionID,
			TurnSeq:       t.TurnSeq,
			Workspace:     ws,
			GitBranch:     t.GitBranch,
			ChangedFiles:  t.ChangedFiles,
			UserText:      redact.TextWithTerms(t.UserText, b.redactTerms),
			AssistantText: redact.TextWithTerms(t.AssistantText, b.redactTerms),
			CreatedAt:     t.CreatedAt,
		})
	}
	_ = b.local.TouchDevice(ctx, LocalDeviceID, lastWS, time.Now().UTC())
	inserted, skipped, err := b.local.InsertRawTurns(ctx, turns)
	return rpc.SyncTurnsResponse{Inserted: inserted, Skipped: skipped}, err
}

func (b *Backend) AddCheckpoint(ctx context.Context, req rpc.CheckpointAddRequest) (rpc.CheckpointAddResponse, error) {
	_ = b.local.TouchDevice(ctx, LocalDeviceID, req.Workspace, time.Now().UTC())
	clientName := strings.TrimSpace(req.Client)
	if clientName == "" {
		clientName = "mcp-private"
	}
	var patch *store.TaskPatch
	if req.TaskTitle != "" || req.Project != "" || req.Status != "" || req.Goal != "" || req.CurrentState != "" || req.NextSteps != nil {
		patch = &store.TaskPatch{
			Title:        req.TaskTitle,
			Project:      req.Project,
			Status:       domain.TaskStatus(strings.TrimSpace(req.Status)),
			Goal:         req.Goal,
			CurrentState: req.CurrentState,
			NextSteps:    req.NextSteps,
		}
	}
	task, cp, err := b.local.AddCheckpoint(ctx, domain.Checkpoint{
		TaskID:    req.TaskID,
		DeviceID:  LocalDeviceID,
		Client:    clientName,
		Workspace: req.Workspace,
		Summary:   req.Summary,
		Decisions: req.Decisions,
		Blockers:  req.Blockers,
		Artifacts: req.Artifacts,
	}, patch)
	if err != nil {
		return rpc.CheckpointAddResponse{}, err
	}
	return rpc.CheckpointAddResponse{Task: task, Checkpoint: cp}, nil
}

func (b *Backend) Remember(ctx context.Context, req rpc.MemoryRememberRequest) (rpc.MemoryRememberResponse, error) {
	kind := domain.MemoryKind(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = domain.MemoryKindFact
	}
	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		scope = "global"
	}
	mem, err := b.local.SaveMemory(ctx, domain.Memory{
		Kind:           kind,
		Scope:          scope,
		Content:        strings.TrimSpace(req.Content),
		SourceTaskID:   strings.TrimSpace(req.TaskID),
		SourceDeviceID: LocalDeviceID,
	}, req.SupersedesID)
	return rpc.MemoryRememberResponse{Memory: mem}, err
}

func (b *Backend) Forget(ctx context.Context, req rpc.ForgetRequest) (rpc.ForgetResponse, error) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		return rpc.ForgetResponse{}, fmt.Errorf("id is required")
	}
	now := time.Now().UTC()
	if strings.EqualFold(strings.TrimSpace(req.TargetType), "task") {
		st := domain.TaskStatus(strings.TrimSpace(req.TaskStatus))
		if st == "" {
			st = domain.TaskStatusArchived
		}
		if err := b.local.UpdateTaskStatus(ctx, id, st, now); err != nil {
			return rpc.ForgetResponse{}, err
		}
		return rpc.ForgetResponse{Status: string(st)}, nil
	}
	if err := b.local.RetractMemory(ctx, id, now); err != nil {
		return rpc.ForgetResponse{}, err
	}
	return rpc.ForgetResponse{Status: "retracted"}, nil
}

func (b *Backend) UpdateTask(ctx context.Context, req rpc.TaskUpdateRequest) (rpc.TaskUpdateResponse, error) {
	task, err := b.local.GetTask(ctx, req.ID)
	if err != nil {
		return rpc.TaskUpdateResponse{}, err
	}
	if v := strings.TrimSpace(req.Title); v != "" {
		task.Title = v
	}
	if v := strings.TrimSpace(req.Project); v != "" {
		task.Project = v
	}
	if v := strings.TrimSpace(req.Status); v != "" {
		task.Status = domain.TaskStatus(v)
	}
	if v := strings.TrimSpace(req.Goal); v != "" {
		task.Goal = v
	}
	if v := strings.TrimSpace(req.CurrentState); v != "" {
		task.CurrentState = v
	}
	if req.NextSteps != nil {
		task.NextSteps = *req.NextSteps
	}
	task.UpdatedAt = time.Now().UTC()
	saved, err := b.local.UpsertTask(ctx, task)
	return rpc.TaskUpdateResponse{Task: saved}, err
}

func (b *Backend) RestoreMemory(ctx context.Context, id string) (rpc.MemoryRestoreResponse, error) {
	mem, err := b.local.RestoreMemory(ctx, id, time.Now().UTC())
	return rpc.MemoryRestoreResponse{Memory: mem}, err
}

func (b *Backend) CreateDevice(context.Context, rpc.DeviceCreateRequest) (rpc.DeviceCreateResponse, error) {
	return rpc.DeviceCreateResponse{}, fmt.Errorf("当前处于只读+本地私有模式，已阻止修改远端设备")
}

func (b *Backend) RevokeDevice(context.Context, string) (rpc.DeviceRevokeResponse, error) {
	return rpc.DeviceRevokeResponse{}, fmt.Errorf("当前处于只读+本地私有模式，已阻止吊销远端设备")
}

func (b *Backend) CreatePairing(context.Context, rpc.PairCreateRequest) (rpc.PairCreateResponse, error) {
	return rpc.PairCreateResponse{}, fmt.Errorf("当前处于只读+本地私有模式，无法向远端签发配对码")
}

func (b *Backend) Briefing(ctx context.Context, maxRunes int) (rpc.BriefingGetResponse, error) {
	localB, err := b.local.BuildBriefing(ctx, maxRunes)
	if err != nil {
		return rpc.BriefingGetResponse{}, err
	}
	if b.remote == nil {
		return rpc.BriefingGetResponse{Briefing: localB}, nil
	}
	remoteB, rErr := b.remote.Briefing(ctx, maxRunes)
	if rErr != nil {
		return rpc.BriefingGetResponse{
			Briefing: "## 本地私有工作区（仅本机）\n" + localB + "\n\n_(云端只读连接暂不可用)_",
		}, nil
	}
	return rpc.BriefingGetResponse{
		Briefing: "## 本地私有工作区（仅本机）\n" + localB + "\n\n## 云端个人知识（只读引用）\n" + remoteB.Briefing,
	}, nil
}

func (b *Backend) Recall(ctx context.Context, req rpc.RecallQueryRequest) (rpc.RecallQueryResponse, error) {
	var sincePtr *time.Time
	if strings.TrimSpace(req.Since) != "" {
		parsed, err := parseSince(req.Since, time.Now().UTC())
		if err != nil {
			return rpc.RecallQueryResponse{}, err
		}
		sincePtr = &parsed
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	hits, err := b.local.Recall(ctx, store.RecallQuery{
		Query:      req.Query,
		DeviceID:   req.DeviceID,
		Project:    req.Project,
		Kind:       req.Kind,
		EntityType: req.EntityType,
		Since:      sincePtr,
		Limit:      limit,
	})
	if err != nil {
		return rpc.RecallQueryResponse{}, err
	}

	if b.remote != nil {
		cleanQ := redact.TextWithTerms(req.Query, b.redactTerms)
		cleanProj := redact.TextWithTerms(req.Project, b.redactTerms)
		if !isRedactedOnly(cleanQ) && (req.Project == "" || !isRedactedOnly(cleanProj)) {
			rReq := req
			rReq.Query = cleanQ
			rReq.Project = cleanProj
			if rResp, rErr := b.remote.Recall(ctx, rReq); rErr == nil {
				hits = mergeRecallHits(hits, rResp.Hits, limit)
			}
		}
	}
	return rpc.RecallQueryResponse{Hits: hits}, nil
}

func (b *Backend) ResumeTask(ctx context.Context, req rpc.TaskResumeRequest) (rpc.TaskResumeResponse, error) {
	var (
		task domain.Task
		err  error
	)
	if strings.TrimSpace(req.TaskID) != "" {
		task, err = b.local.GetTask(ctx, req.TaskID)
	} else {
		task, err = b.local.FindTaskByQuery(ctx, req.Query)
	}
	if err == nil {
		cps, err := b.local.ListCheckpoints(ctx, task.ID, req.CheckpointLimit)
		if err != nil {
			return rpc.TaskResumeResponse{}, err
		}
		mems, err := b.local.ListTaskMemories(ctx, task.ID, task.Project, 25)
		if err != nil {
			return rpc.TaskResumeResponse{}, err
		}
		if b.remote != nil {
			if rMems, rErr := b.remote.ListMemories(ctx, rpc.MemoryListRequest{Status: "active", Limit: 10}); rErr == nil {
				mems = mergeMemories(mems, rMems.Memories)
			}
		}
		return rpc.TaskResumeResponse{Task: task, Checkpoints: cps, Memories: mems}, nil
	}
	if b.remote != nil {
		cleanQ := redact.TextWithTerms(req.Query, b.redactTerms)
		if req.Query == "" || !isRedactedOnly(cleanQ) {
			rReq := req
			rReq.Query = cleanQ
			return b.remote.ResumeTask(ctx, rReq)
		}
	}
	return rpc.TaskResumeResponse{}, err
}

func (b *Backend) Overview(ctx context.Context) (rpc.OverviewGetResponse, error) {
	devs, err := b.local.ListDevices(ctx)
	if err != nil {
		return rpc.OverviewGetResponse{}, err
	}
	views := make([]rpc.DeviceView, 0, len(devs))
	devSeen := make(map[string]struct{}, len(devs))
	for _, d := range devs {
		views = append(views, toDeviceView(d))
		devSeen[d.ID] = struct{}{}
	}
	tasks, err := b.local.ListTasks(ctx, nil, 200)
	if err != nil {
		return rpc.OverviewGetResponse{}, err
	}
	projects, taskMetrics, err := b.local.BuildRollups(ctx, tasks, time.Now().UTC())
	if err != nil {
		return rpc.OverviewGetResponse{}, err
	}
	taskSeen := make(map[string]struct{}, len(tasks))
	for _, t := range tasks {
		taskSeen[t.ID] = struct{}{}
	}
	if b.remote != nil {
		if rOv, rErr := b.remote.Overview(ctx); rErr == nil {
			for _, d := range rOv.Devices {
				if _, ok := devSeen[d.ID]; !ok {
					views = append(views, d)
					devSeen[d.ID] = struct{}{}
				}
			}
			for _, t := range rOv.Tasks {
				if _, ok := taskSeen[t.ID]; !ok {
					tasks = append(tasks, t)
					taskSeen[t.ID] = struct{}{}
				}
			}
			projects = mergeProjectRollups(projects, rOv.Projects)
			taskMetrics = mergeTaskMetrics(taskMetrics, rOv.TaskMetrics)
		}
	}
	return rpc.OverviewGetResponse{
		Devices:     views,
		Tasks:       tasks,
		Projects:    projects,
		TaskMetrics: taskMetrics,
	}, nil
}

func (b *Backend) ListMemories(ctx context.Context, req rpc.MemoryListRequest) (rpc.MemoryListResponse, error) {
	mems, err := b.local.ListMemories(ctx, req.Status, req.Query, req.Limit)
	if err != nil {
		return rpc.MemoryListResponse{}, err
	}
	if b.remote != nil {
		cleanQ := redact.TextWithTerms(req.Query, b.redactTerms)
		if req.Query == "" || !isRedactedOnly(cleanQ) {
			rReq := req
			rReq.Query = cleanQ
			if rRes, rErr := b.remote.ListMemories(ctx, rReq); rErr == nil {
				mems = mergeMemories(mems, rRes.Memories)
			}
		}
	}
	return rpc.MemoryListResponse{Memories: mems}, nil
}

func (b *Backend) CheckUpdate(ctx context.Context) (rpc.UpdateCheckResponse, error) {
	if b.remote == nil {
		return rpc.UpdateCheckResponse{}, nil
	}
	return b.remote.CheckUpdate(ctx)
}

func (b *Backend) FetchUpdateChunk(ctx context.Context, req rpc.UpdateChunkRequest) (rpc.UpdateChunkResponse, error) {
	if b.remote == nil {
		return rpc.UpdateChunkResponse{}, fmt.Errorf("离线私有模式已禁用远端读取，无法下载更新")
	}
	return b.remote.FetchUpdateChunk(ctx, req)
}

func mergeRecallHits(localHits, remoteHits []store.RecallHit, limit int) []store.RecallHit {
	seen := make(map[string]struct{}, len(localHits))
	out := make([]store.RecallHit, 0, len(localHits)+len(remoteHits))
	for _, h := range localHits {
		key := h.EntityType + ":" + h.EntityID
		seen[key] = struct{}{}
		out = append(out, h)
	}
	for _, h := range remoteHits {
		key := h.EntityType + ":" + h.EntityID
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, h)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func mergeMemories(localMems, remoteMems []domain.Memory) []domain.Memory {
	seen := make(map[string]struct{}, len(localMems))
	out := make([]domain.Memory, 0, len(localMems)+len(remoteMems))
	for _, m := range localMems {
		seen[m.ID] = struct{}{}
		out = append(out, m)
	}
	for _, m := range remoteMems {
		if _, ok := seen[m.ID]; ok {
			continue
		}
		seen[m.ID] = struct{}{}
		out = append(out, m)
	}
	return out
}

func isRedactedOnly(q string) bool {
	trimmed := strings.TrimSpace(strings.ReplaceAll(q, "[REDACTED]", ""))
	return trimmed == "" && strings.Contains(q, "[REDACTED]")
}

func toDeviceView(d domain.Device) rpc.DeviceView {
	return rpc.DeviceView{
		ID:            d.ID,
		Name:          d.Name,
		OS:            d.OS,
		DefaultClient: d.DefaultClient,
		LastSeenAt:    d.LastSeenAt,
		LastWorkspace: d.LastWorkspace,
		RevokedAt:     d.RevokedAt,
		CreatedAt:     d.CreatedAt,
	}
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
