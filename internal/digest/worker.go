package digest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"baton/internal/domain"
	"baton/internal/project"
	"baton/internal/store"
)

// Config controls the optional debounced LLM digest worker.
type Config struct {
	BaseURL    string
	APIKey     string
	Model      string
	Debounce   time.Duration
	BatchSize  int
	HTTPClient *http.Client
	Logger     *log.Logger
}

// Worker batches sanitized raw turns per (device, session) after idle debounce and distills Tasks/Memories.
type Worker struct {
	store *store.Store
	cfg   Config

	mu           sync.Mutex
	timers       map[string]*time.Timer
	pendingCount map[string]int
	inFlight     map[string]bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewWorker constructs a digest Worker with explicit store and config injection.
func NewWorker(st *store.Store, cfg Config) *Worker {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = "https://api.openai.com/v1"
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = "gpt-4o-mini"
	}
	if cfg.Debounce <= 0 {
		cfg.Debounce = 60 * time.Second
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 10
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 45 * time.Second}
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	return &Worker{
		store:        st,
		cfg:          cfg,
		timers:       make(map[string]*time.Timer),
		pendingCount: make(map[string]int),
		inFlight:     make(map[string]bool),
	}
}

// Start begins background periodic catch-up sweeps for undigested sessions.
func (w *Worker) Start(ctx context.Context) {
	w.mu.Lock()
	if w.cancel != nil {
		w.mu.Unlock()
		return
	}
	w.ctx, w.cancel = context.WithCancel(ctx)
	w.mu.Unlock()

	if strings.TrimSpace(w.cfg.APIKey) == "" {
		return
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		ticker := time.NewTicker(2 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-w.ctx.Done():
				return
			case <-ticker.C:
				w.sweepOnce()
			}
		}
	}()
}

// Stop cancels background timers and waits for active digest calls to finish.
func (w *Worker) Stop() {
	w.mu.Lock()
	if w.cancel != nil {
		w.cancel()
	}
	for k, t := range w.timers {
		t.Stop()
		delete(w.timers, k)
	}
	w.mu.Unlock()
	w.wg.Wait()
}

// Notify schedules debounced digestion (or immediate batch digestion) for a device session.
func (w *Worker) Notify(deviceID, sessionID string, newCount int) {
	if strings.TrimSpace(w.cfg.APIKey) == "" || newCount <= 0 {
		return
	}
	key := deviceID + "|" + sessionID
	w.mu.Lock()
	if w.ctx == nil {
		w.ctx = context.Background()
	}
	w.pendingCount[key] += newCount
	if t, ok := w.timers[key]; ok {
		t.Stop()
		delete(w.timers, key)
	}
	if w.pendingCount[key] >= w.cfg.BatchSize {
		w.pendingCount[key] = 0
		w.wg.Add(1)
		go func() {
			defer w.wg.Done()
			w.runSession(deviceID, sessionID)
		}()
		w.mu.Unlock()
		return
	}
	w.timers[key] = time.AfterFunc(w.cfg.Debounce, func() {
		w.wg.Add(1)
		defer w.wg.Done()
		w.runSession(deviceID, sessionID)
	})
	w.mu.Unlock()
}

func (w *Worker) sweepOnce() {
	cutoff := time.Now().UTC().Add(-w.cfg.Debounce)
	sessions, err := w.store.ListUndigestedSessions(w.ctx, cutoff, 10)
	if err != nil {
		return
	}
	for _, pair := range sessions {
		if w.ctx.Err() != nil {
			return
		}
		w.runSession(pair[0], pair[1])
	}
}

func (w *Worker) runSession(deviceID, sessionID string) {
	ctx := w.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if err := w.DigestSession(ctx, deviceID, sessionID); err != nil {
		w.cfg.Logger.Printf("baton digest (%s/%s): %v", deviceID, sessionID, err)
	}
}

// DigestSession distills undigested raw turns for one (deviceID, sessionID) into Tasks, Checkpoints, and Memories.
func (w *Worker) DigestSession(ctx context.Context, deviceID, sessionID string) error {
	if strings.TrimSpace(w.cfg.APIKey) == "" {
		return nil
	}
	key := deviceID + "|" + sessionID
	w.mu.Lock()
	if w.inFlight[key] {
		w.mu.Unlock()
		return nil
	}
	w.inFlight[key] = true
	delete(w.pendingCount, key)
	if t, ok := w.timers[key]; ok {
		t.Stop()
		delete(w.timers, key)
	}
	w.mu.Unlock()

	defer func() {
		w.mu.Lock()
		delete(w.inFlight, key)
		w.mu.Unlock()
	}()

	turns, err := w.store.ListUndigestedTurns(ctx, deviceID, sessionID, 20)
	if err != nil || len(turns) == 0 {
		return err
	}
	canonicalProj := inferBatchProject(turns)
	tasks, err := w.store.ListTasks(ctx, []domain.TaskStatus{
		domain.TaskStatusActive, domain.TaskStatusBlocked, domain.TaskStatusPaused,
	}, 30)
	if err != nil {
		return err
	}
	if canonicalProj != "" {
		sort.SliceStable(tasks, func(i, j int) bool {
			mi := project.NormalizeProjectName(tasks[i].Project) == canonicalProj
			mj := project.NormalizeProjectName(tasks[j].Project) == canonicalProj
			return mi && !mj
		})
	}
	memories, err := w.store.ListActiveMemories(ctx, "", "", 30)
	if err != nil {
		return err
	}

	patch, err := w.callLLM(ctx, deviceID, canonicalProj, turns, tasks, memories)
	if err != nil {
		return err
	}
	if err := w.applyPatch(ctx, deviceID, canonicalProj, turns, tasks, patch); err != nil {
		return err
	}

	ids := make([]string, len(turns))
	for i, rt := range turns {
		ids[i] = rt.ID
	}
	return w.store.MarkTurnsDigested(ctx, ids, time.Now().UTC())
}

type digestPatch struct {
	UpsertTasks []struct {
		ID           string   `json:"id"`
		Title        string   `json:"title"`
		Project      string   `json:"project"`
		Status       string   `json:"status"`
		Goal         string   `json:"goal"`
		CurrentState string   `json:"current_state"`
		NextSteps    []string `json:"next_steps"`
	} `json:"upsert_tasks"`
	AddCheckpoints []struct {
		TaskID    string   `json:"task_id"`
		TaskTitle string   `json:"task_title"`
		Workspace string   `json:"workspace"`
		Summary   string   `json:"summary"`
		Decisions []string `json:"decisions"`
		Blockers  []string `json:"blockers"`
	} `json:"add_checkpoints"`
	UpsertMemories []struct {
		Kind         string `json:"kind"`
		Scope        string `json:"scope"`
		Content      string `json:"content"`
		TaskID       string `json:"task_id"`
		SupersedesID string `json:"supersedes_id"`
	} `json:"upsert_memories"`
}

func (w *Worker) callLLM(ctx context.Context, deviceID, canonicalProj string, turns []domain.RawTurn, tasks []domain.Task, memories []domain.Memory) (digestPatch, error) {
	inputPayload := map[string]any{
		"device_id":         deviceID,
		"canonical_project": canonicalProj,
		"turns":             turns,
		"active_tasks":      tasks,
		"active_memories":   memories,
	}
	userJSON, err := json.Marshal(inputPayload)
	if err != nil {
		return digestPatch{}, err
	}

	const sysPrompt = `You distill cross-device AI coding turns into concise Baton memory patches.
Return ONLY valid JSON with keys "upsert_tasks", "add_checkpoints", "upsert_memories":
{
  "upsert_tasks": [{"id":"", "title":"", "project":"", "status":"active|blocked|paused|done", "goal":"", "current_state":"", "next_steps":[""]}],
  "add_checkpoints": [{"task_id":"", "task_title":"", "workspace":"", "summary":"", "decisions":[""], "blockers":[""]}],
  "upsert_memories": [{"kind":"preference|decision|pitfall|fact|environment", "scope":"global|project:<name>|device:<id>", "content":"", "task_id":"", "supersedes_id":""}]
}
Rules:
- Reuse existing task id when updating an active task; avoid creating separate micro-tasks per file/page under the same canonical_project — update the matching project task unless it is an independent workstream.
- Set upsert_tasks.project to canonical_project when provided.
- Set project-scoped upsert_memories.scope strictly to "project:" + canonical_project (never fragment into "project:foo-bar"); use "global" or "device:<id>" for cross-project rules.
- Set supersedes_id when a new decision/preference replaces an active memory; omit trivial chit-chat.`

	reqBody, err := json.Marshal(map[string]any{
		"model":           w.cfg.Model,
		"temperature":     0.1,
		"response_format": map[string]string{"type": "json_object"},
		"messages": []map[string]string{
			{"role": "system", "content": sysPrompt},
			{"role": "user", "content": string(userJSON)},
		},
	})
	if err != nil {
		return digestPatch{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.cfg.BaseURL+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return digestPatch{}, err
	}
	req.Header.Set("Authorization", "Bearer "+w.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := w.cfg.HTTPClient.Do(req)
	if err != nil {
		return digestPatch{}, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return digestPatch{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return digestPatch{}, fmt.Errorf("llm status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var envelope struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return digestPatch{}, fmt.Errorf("decode llm envelope: %w", err)
	}
	if len(envelope.Choices) == 0 {
		return digestPatch{}, fmt.Errorf("llm returned zero choices")
	}

	rawJSON := stripCodeFence(envelope.Choices[0].Message.Content)
	var patch digestPatch
	if err := json.Unmarshal([]byte(rawJSON), &patch); err != nil {
		return digestPatch{}, fmt.Errorf("decode digest patch json: %w", err)
	}
	return patch, nil
}

func (w *Worker) applyPatch(ctx context.Context, deviceID, canonicalProj string, turns []domain.RawTurn, existingTasks []domain.Task, patch digestPatch) error {
	titleToID := make(map[string]string, len(existingTasks))
	for _, t := range existingTasks {
		titleToID[strings.ToLower(strings.TrimSpace(t.Title))] = t.ID
	}
	lastTurn := turns[len(turns)-1]
	touchedTaskSet := make(map[string]struct{})
	var touchedOrder []string
	recordTouched := func(id string) {
		if id == "" {
			return
		}
		if _, ok := touchedTaskSet[id]; !ok {
			touchedTaskSet[id] = struct{}{}
			touchedOrder = append(touchedOrder, id)
		}
	}

	for _, ut := range patch.UpsertTasks {
		title := strings.TrimSpace(ut.Title)
		if title == "" {
			continue
		}
		id := strings.TrimSpace(ut.ID)
		if id == "" {
			id = titleToID[strings.ToLower(title)]
		}
		status := domain.TaskStatus(strings.TrimSpace(ut.Status))
		if !status.Valid() {
			status = domain.TaskStatusActive
		}
		saved, err := w.store.UpsertTask(ctx, domain.Task{
			ID:           id,
			Title:        title,
			Project:      alignProject(ut.Project, canonicalProj),
			Status:       status,
			Goal:         strings.TrimSpace(ut.Goal),
			CurrentState: strings.TrimSpace(ut.CurrentState),
			NextSteps:    ut.NextSteps,
			LastDeviceID: deviceID,
		})
		if err != nil {
			return err
		}
		titleToID[strings.ToLower(saved.Title)] = saved.ID
		recordTouched(saved.ID)
	}

	for _, ac := range patch.AddCheckpoints {
		summary := strings.TrimSpace(ac.Summary)
		if summary == "" {
			continue
		}
		taskID := strings.TrimSpace(ac.TaskID)
		if taskID == "" && ac.TaskTitle != "" {
			taskID = titleToID[strings.ToLower(strings.TrimSpace(ac.TaskTitle))]
		}
		ws := strings.TrimSpace(ac.Workspace)
		if ws == "" {
			ws = lastTurn.Workspace
		}
		var taskPatch *store.TaskPatch
		if taskID == "" {
			taskPatch = &store.TaskPatch{
				Title:   strings.TrimSpace(ac.TaskTitle),
				Project: alignProject("", firstNonEmpty(canonicalProj, project.NormalizePath(ws))),
			}
			if taskPatch.Title == "" {
				taskPatch.Title = "Session " + lastTurn.SessionID
			}
		}
		savedTask, _, err := w.store.AddCheckpoint(ctx, domain.Checkpoint{
			TaskID:    taskID,
			DeviceID:  deviceID,
			Client:    lastTurn.SourceIDE,
			Workspace: ws,
			Summary:   summary,
			Decisions: ac.Decisions,
			Blockers:  ac.Blockers,
		}, taskPatch)
		if err != nil {
			return err
		}
		titleToID[strings.ToLower(savedTask.Title)] = savedTask.ID
		recordTouched(savedTask.ID)
	}

	fallbackTaskID := ""
	if len(touchedOrder) == 1 {
		fallbackTaskID = touchedOrder[0]
	}

	for _, um := range patch.UpsertMemories {
		content := strings.TrimSpace(um.Content)
		if content == "" {
			continue
		}
		kind := domain.MemoryKind(strings.TrimSpace(um.Kind))
		if !kind.Valid() {
			kind = domain.MemoryKindFact
		}
		srcTaskID := strings.TrimSpace(um.TaskID)
		if srcTaskID == "" {
			srcTaskID = fallbackTaskID
		}
		_, err := w.store.SaveMemory(ctx, domain.Memory{
			Kind:           kind,
			Scope:          alignScope(um.Scope, canonicalProj),
			Content:        content,
			SourceTaskID:   srcTaskID,
			SourceDeviceID: deviceID,
		}, strings.TrimSpace(um.SupersedesID))
		if err != nil {
			return err
		}
	}
	return nil
}

func inferBatchProject(turns []domain.RawTurn) string {
	counts := make(map[string]int)
	for _, rt := range turns {
		if p := project.NormalizePath(rt.Workspace); p != "" {
			counts[p]++
		}
	}
	best := ""
	bestN := 0
	for p, n := range counts {
		if n > bestN || (n == bestN && p < best) {
			best = p
			bestN = n
		}
	}
	return best
}

func alignProject(rawProj, canonicalProj string) string {
	p := project.NormalizeProjectName(rawProj)
	if canonicalProj != "" {
		if p == "" || strings.HasPrefix(p, canonicalProj+"-") {
			return canonicalProj
		}
	}
	return p
}

func alignScope(rawScope, canonicalProj string) string {
	s := strings.TrimSpace(rawScope)
	if s == "" {
		return "global"
	}
	if len(s) > 8 && strings.EqualFold(s[:8], "project:") {
		suffix := project.NormalizeProjectName(s[8:])
		if canonicalProj != "" && (suffix == "" || suffix == canonicalProj || strings.HasPrefix(suffix, canonicalProj+"-")) {
			return "project:" + canonicalProj
		}
		if suffix != "" {
			return "project:" + suffix
		}
		return "global"
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func stripCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	return strings.TrimSpace(s)
}
