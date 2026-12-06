package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"baton/internal/domain"
	"baton/internal/project"
)

// TaskMetrics summarizes cross-device checkpoints, memory health, and staleness for one Task.
type TaskMetrics struct {
	TaskID             string   `json:"task_id"`
	Project            string   `json:"project,omitempty"`
	CheckpointCount    int      `json:"checkpoint_count"`
	ActiveMemories     int      `json:"active_memories"`
	SupersededMemories int      `json:"superseded_memories"`
	RetractedMemories  int      `json:"retracted_memories"`
	Devices            []string `json:"devices,omitempty"`
	Clients            []string `json:"clients,omitempty"`
	LastActivityAt     string   `json:"last_activity_at,omitempty"`
	StaleDays          int      `json:"stale_days,omitempty"`
}

// ProjectRollup aggregates tasks, memories, checkpoints, and raw conversation coverage per canonical project.
type ProjectRollup struct {
	Project            string   `json:"project"`
	ActiveTasks        int      `json:"active_tasks"`
	TotalTasks         int      `json:"total_tasks"`
	CheckpointCount    int      `json:"checkpoint_count"`
	ActiveMemories     int      `json:"active_memories"`
	SupersededMemories int      `json:"superseded_memories"`
	RetractedMemories  int      `json:"retracted_memories"`
	TotalTurns         int      `json:"total_turns"`
	UndigestedTurns    int      `json:"undigested_turns"`
	Devices            []string `json:"devices,omitempty"`
	Sources            []string `json:"sources,omitempty"`
	LastActivityAt     string   `json:"last_activity_at,omitempty"`
}

type taskRollupAcc struct {
	metrics  TaskMetrics
	devices  map[string]struct{}
	clients  map[string]struct{}
	lastTime time.Time
}

type projRollupAcc struct {
	rollup   ProjectRollup
	devices  map[string]struct{}
	sources  map[string]struct{}
	lastTime time.Time
}

// BuildRollups computes per-project and per-task telemetry directly from SQLite without extra schema tables.
func (s *Store) BuildRollups(ctx context.Context, tasks []domain.Task, now time.Time) ([]ProjectRollup, map[string]TaskMetrics, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	knownProjects := make(map[string]bool)
	taskProj := make(map[string]string, len(tasks))
	tAccMap := make(map[string]*taskRollupAcc, len(tasks))
	pAccMap := make(map[string]*projRollupAcc)

	getProj := func(name string) *projRollupAcc {
		if name == "" {
			name = "general"
		}
		if pa, ok := pAccMap[name]; ok {
			return pa
		}
		pa := &projRollupAcc{
			rollup:  ProjectRollup{Project: name},
			devices: make(map[string]struct{}),
			sources: make(map[string]struct{}),
		}
		pAccMap[name] = pa
		return pa
	}
	getTask := func(id, projName string) *taskRollupAcc {
		if ta, ok := tAccMap[id]; ok {
			return ta
		}
		ta := &taskRollupAcc{
			metrics: TaskMetrics{TaskID: id, Project: projName},
			devices: make(map[string]struct{}),
			clients: make(map[string]struct{}),
		}
		tAccMap[id] = ta
		return ta
	}

	for _, t := range tasks {
		norm := project.NormalizeProjectName(t.Project)
		if norm != "" && norm != "general" {
			knownProjects[norm] = true
		} else {
			norm = "general"
		}
		taskProj[t.ID] = norm

		ta := getTask(t.ID, norm)
		if t.LastDeviceID != "" {
			ta.devices[t.LastDeviceID] = struct{}{}
		}
		ta.lastTime = maxTime(ta.lastTime, t.UpdatedAt)
		if t.Status == domain.TaskStatusActive || t.Status == domain.TaskStatusBlocked || t.Status == domain.TaskStatusPaused {
			if days := int(now.Sub(t.UpdatedAt).Hours() / 24); days > 0 {
				ta.metrics.StaleDays = days
			}
		}

		pa := getProj(norm)
		pa.rollup.TotalTasks++
		if t.Status == domain.TaskStatusActive || t.Status == domain.TaskStatusBlocked {
			pa.rollup.ActiveTasks++
		}
		if t.LastDeviceID != "" {
			pa.devices[t.LastDeviceID] = struct{}{}
		}
		pa.lastTime = maxTime(pa.lastTime, t.UpdatedAt)
	}

	// 1. Aggregate multi-device / multi-IDE raw conversation coverage by normalized workspace.
	rtRows, err := s.db.QueryContext(ctx, `
		SELECT device_id, source_ide, workspace,
		       COUNT(*),
		       SUM(CASE WHEN digested_at IS NULL OR digested_at = '' THEN 1 ELSE 0 END),
		       MAX(created_at)
		FROM raw_turns
		GROUP BY device_id, source_ide, workspace`)
	if err != nil {
		return nil, nil, err
	}
	defer rtRows.Close()

	for rtRows.Next() {
		var devID, srcIDE, ws string
		var total, undig int
		var maxCreated sql.NullString
		if err := rtRows.Scan(&devID, &srcIDE, &ws, &total, &undig, &maxCreated); err != nil {
			return nil, nil, err
		}
		p := project.NormalizePath(ws)
		if p != "" && p != "general" {
			knownProjects[p] = true
		} else {
			p = "general"
		}
		pa := getProj(p)
		pa.rollup.TotalTurns += total
		pa.rollup.UndigestedTurns += undig
		if devID != "" {
			pa.devices[devID] = struct{}{}
		}
		if srcIDE != "" {
			pa.sources[srcIDE] = struct{}{}
		}
		if maxCreated.Valid {
			if parsed, pErr := parseTime(maxCreated.String); pErr == nil {
				pa.lastTime = maxTime(pa.lastTime, parsed)
			}
		}
	}
	if err := rtRows.Err(); err != nil {
		return nil, nil, err
	}

	// 2. Aggregate checkpoints per task and project.
	cpRows, err := s.db.QueryContext(ctx, `
		SELECT task_id, device_id, client, COUNT(*), MAX(created_at)
		FROM checkpoints
		GROUP BY task_id, device_id, client`)
	if err != nil {
		return nil, nil, err
	}
	defer cpRows.Close()

	for cpRows.Next() {
		var taskID, devID, client string
		var cnt int
		var maxCreated sql.NullString
		if err := cpRows.Scan(&taskID, &devID, &client, &cnt, &maxCreated); err != nil {
			return nil, nil, err
		}
		p := taskProj[taskID]
		if p == "" {
			p = "general"
		}
		var ts time.Time
		if maxCreated.Valid {
			ts, _ = parseTime(maxCreated.String)
		}
		if ta, ok := tAccMap[taskID]; ok {
			ta.metrics.CheckpointCount += cnt
			if devID != "" {
				ta.devices[devID] = struct{}{}
			}
			if client != "" {
				ta.clients[client] = struct{}{}
			}
			ta.lastTime = maxTime(ta.lastTime, ts)
		}
		pa := getProj(p)
		pa.rollup.CheckpointCount += cnt
		if devID != "" {
			pa.devices[devID] = struct{}{}
		}
		if client != "" {
			pa.sources[client] = struct{}{}
		}
		pa.lastTime = maxTime(pa.lastTime, ts)
	}
	if err := cpRows.Err(); err != nil {
		return nil, nil, err
	}

	// 3. Aggregate memory health (active / superseded / retracted) per task and project.
	memRows, err := s.db.QueryContext(ctx, `
		SELECT scope, source_task_id, status, COUNT(*), MAX(updated_at)
		FROM memories
		GROUP BY scope, source_task_id, status`)
	if err != nil {
		return nil, nil, err
	}
	defer memRows.Close()

	for memRows.Next() {
		var scope, srcTaskID, status string
		var cnt int
		var maxUpd sql.NullString
		if err := memRows.Scan(&scope, &srcTaskID, &status, &cnt, &maxUpd); err != nil {
			return nil, nil, err
		}
		var ts time.Time
		if maxUpd.Valid {
			ts, _ = parseTime(maxUpd.String)
		}
		if srcTaskID != "" {
			if ta, ok := tAccMap[srcTaskID]; ok {
				addStatusCount(&ta.metrics.ActiveMemories, &ta.metrics.SupersededMemories, &ta.metrics.RetractedMemories, status, cnt)
				ta.lastTime = maxTime(ta.lastTime, ts)
			}
		}
		p := project.MatchProjectScope(scope, knownProjects)
		if p == "" && srcTaskID != "" {
			p = taskProj[srcTaskID]
		}
		if p == "" {
			p = "general"
		}
		pa := getProj(p)
		addStatusCount(&pa.rollup.ActiveMemories, &pa.rollup.SupersededMemories, &pa.rollup.RetractedMemories, status, cnt)
		pa.lastTime = maxTime(pa.lastTime, ts)
	}
	if err := memRows.Err(); err != nil {
		return nil, nil, err
	}

	taskMetrics := make(map[string]TaskMetrics, len(tAccMap))
	for id, ta := range tAccMap {
		m := ta.metrics
		m.Devices = sortedKeys(ta.devices)
		m.Clients = sortedKeys(ta.clients)
		if !ta.lastTime.IsZero() {
			m.LastActivityAt = formatTime(ta.lastTime)
		}
		taskMetrics[id] = m
	}

	rollups := make([]ProjectRollup, 0, len(pAccMap))
	for _, pa := range pAccMap {
		r := pa.rollup
		r.Devices = sortedKeys(pa.devices)
		r.Sources = sortedKeys(pa.sources)
		if !pa.lastTime.IsZero() {
			r.LastActivityAt = formatTime(pa.lastTime)
		}
		rollups = append(rollups, r)
	}
	sort.Slice(rollups, func(i, j int) bool {
		if rollups[i].LastActivityAt != rollups[j].LastActivityAt {
			return rollups[i].LastActivityAt > rollups[j].LastActivityAt
		}
		if rollups[i].ActiveTasks != rollups[j].ActiveTasks {
			return rollups[i].ActiveTasks > rollups[j].ActiveTasks
		}
		if rollups[i].TotalTurns != rollups[j].TotalTurns {
			return rollups[i].TotalTurns > rollups[j].TotalTurns
		}
		return rollups[i].Project < rollups[j].Project
	})
	return rollups, taskMetrics, nil
}

// ListTaskMemories returns active memories bound directly to taskID, matching project scopes (including prefixed sub-scopes), and global fallback.
func (s *Store) ListTaskMemories(ctx context.Context, taskID, taskProject string, limit int) ([]domain.Memory, error) {
	if limit <= 0 {
		limit = 25
	}
	taskID = strings.TrimSpace(taskID)
	normProj := project.NormalizeProjectName(taskProject)

	var conds []string
	var condArgs []any
	var orderCases []string
	var orderArgs []any

	if taskID != "" {
		conds = append(conds, "source_task_id = ?")
		condArgs = append(condArgs, taskID)
		orderCases = append(orderCases, "WHEN source_task_id = ? THEN 0")
		orderArgs = append(orderArgs, taskID)
	}
	if normProj != "" && normProj != "general" {
		exactScope := "project:" + normProj
		prefScope := "project:" + normProj + "-%"
		conds = append(conds, "LOWER(scope) = LOWER(?) OR LOWER(scope) LIKE LOWER(?)")
		condArgs = append(condArgs, exactScope, prefScope)
		orderCases = append(orderCases, "WHEN LOWER(scope) = LOWER(?) OR LOWER(scope) LIKE LOWER(?) THEN 1")
		orderArgs = append(orderArgs, exactScope, prefScope)
	}
	conds = append(conds, "LOWER(scope) = 'global'")

	orderSQL := "CASE " + strings.Join(orderCases, " ") + " ELSE 2 END, updated_at DESC"
	if len(orderCases) == 0 {
		orderSQL = "updated_at DESC"
	}

	query := `SELECT id, kind, scope, content, source_task_id, source_device_id, status, superseded_by, valid_from, valid_until, created_at, updated_at
		FROM memories
		WHERE status = 'active' AND (` + strings.Join(conds, " OR ") + `)
		ORDER BY ` + orderSQL + `
		LIMIT ?`

	args := make([]any, 0, len(condArgs)+len(orderArgs)+1)
	args = append(args, condArgs...)
	args = append(args, orderArgs...)
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MergeTasks moves checkpoints and memories from sourceID into targetID inside one transaction and archives sourceID.
func (s *Store) MergeTasks(ctx context.Context, sourceID, targetID string, at time.Time) (domain.Task, error) {
	sourceID = strings.TrimSpace(sourceID)
	targetID = strings.TrimSpace(targetID)
	if sourceID == "" || targetID == "" {
		return domain.Task{}, fmt.Errorf("%w: source_task_id and target_task_id are required", domain.ErrValidation)
	}
	if sourceID == targetID {
		return domain.Task{}, fmt.Errorf("%w: cannot merge a task into itself", domain.ErrValidation)
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Task{}, err
	}
	defer tx.Rollback()

	loadInTx := func(id string) (domain.Task, error) {
		row := tx.QueryRowContext(ctx, `
			SELECT id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at
			FROM tasks WHERE id = ?`, id)
		t, err := scanTask(row)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Task{}, ErrNotFound
		}
		return t, err
	}

	src, err := loadInTx(sourceID)
	if err != nil {
		return domain.Task{}, err
	}
	dst, err := loadInTx(targetID)
	if err != nil {
		return domain.Task{}, err
	}

	if _, err := tx.ExecContext(ctx, `UPDATE checkpoints SET task_id = ? WHERE task_id = ?`, dst.ID, src.ID); err != nil {
		return domain.Task{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE memories SET source_task_id = ? WHERE source_task_id = ?`, dst.ID, src.ID); err != nil {
		return domain.Task{}, err
	}

	seenSteps := make(map[string]struct{}, len(dst.NextSteps))
	mergedSteps := make([]string, 0, len(dst.NextSteps)+len(src.NextSteps))
	for _, st := range dst.NextSteps {
		if _, ok := seenSteps[st]; !ok {
			seenSteps[st] = struct{}{}
			mergedSteps = append(mergedSteps, st)
		}
	}
	for _, st := range src.NextSteps {
		if _, ok := seenSteps[st]; !ok {
			seenSteps[st] = struct{}{}
			mergedSteps = append(mergedSteps, st)
		}
	}
	dst.NextSteps = mergedSteps

	dstProj := project.NormalizeProjectName(dst.Project)
	if dstProj == "" {
		dstProj = project.NormalizeProjectName(src.Project)
	}
	dst.Project = dstProj
	if strings.TrimSpace(dst.Goal) == "" && strings.TrimSpace(src.Goal) != "" {
		dst.Goal = src.Goal
	}
	if dst.Status == domain.TaskStatusArchived {
		dst.Status = domain.TaskStatusActive
	}
	dst.UpdatedAt = at

	savedDst, err := upsertTaskTx(ctx, tx, dst)
	if err != nil {
		return domain.Task{}, err
	}

	src.Status = domain.TaskStatusArchived
	src.CurrentState = fmt.Sprintf("已合并至 %s (%s)", savedDst.Title, savedDst.ID)
	src.UpdatedAt = at
	if _, err := upsertTaskTx(ctx, tx, src); err != nil {
		return domain.Task{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Task{}, err
	}
	return savedDst, nil
}

func addStatusCount(active, superseded, retracted *int, status string, cnt int) {
	switch domain.MemoryStatus(status) {
	case domain.MemoryStatusActive:
		*active += cnt
	case domain.MemoryStatusSuperseded:
		*superseded += cnt
	case domain.MemoryStatusRetracted:
		*retracted += cnt
	}
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		if k != "" {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
