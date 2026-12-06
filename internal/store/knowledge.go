package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"baton/internal/domain"
)

// TaskPatch updates parent task fields alongside appending a checkpoint.
type TaskPatch struct {
	Title        string
	Project      string
	Status       domain.TaskStatus
	Goal         string
	CurrentState string
	NextSteps    *[]string
}

// AddCheckpoint appends a progress snapshot and atomically updates or creates its parent Task.
func (s *Store) AddCheckpoint(ctx context.Context, cp domain.Checkpoint, patch *TaskPatch) (domain.Task, domain.Checkpoint, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Task{}, domain.Checkpoint{}, err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	if strings.TrimSpace(cp.ID) == "" {
		cp.ID = domain.NewULIDAt(cp.CreatedAt)
	}

	var task domain.Task
	found := false
	if strings.TrimSpace(cp.TaskID) != "" {
		row := tx.QueryRowContext(ctx, `
			SELECT id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at
			FROM tasks WHERE id = ?`, strings.TrimSpace(cp.TaskID))
		if existing, scanErr := scanTask(row); scanErr == nil {
			task = existing
			found = true
		} else if !errors.Is(scanErr, sql.ErrNoRows) {
			return domain.Task{}, domain.Checkpoint{}, scanErr
		}
	} else if patch != nil && strings.TrimSpace(patch.Title) != "" {
		row := tx.QueryRowContext(ctx, `
			SELECT id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at
			FROM tasks WHERE LOWER(title) = LOWER(?) AND status IN ('active','blocked','paused')
			ORDER BY updated_at DESC LIMIT 1`, strings.TrimSpace(patch.Title))
		if existing, scanErr := scanTask(row); scanErr == nil {
			task = existing
			cp.TaskID = task.ID
			found = true
		}
	}

	if !found {
		title := ""
		if patch != nil {
			title = strings.TrimSpace(patch.Title)
		}
		if title == "" {
			return domain.Task{}, domain.Checkpoint{}, fmt.Errorf("%w: task not found and title missing for new task", ErrNotFound)
		}
		if strings.TrimSpace(cp.TaskID) == "" {
			cp.TaskID = domain.NewULIDAt(cp.CreatedAt)
		}
		task = domain.Task{
			ID:        cp.TaskID,
			Title:     title,
			Status:    domain.TaskStatusActive,
			CreatedAt: cp.CreatedAt,
		}
	}

	task.LastDeviceID = cp.DeviceID
	task.UpdatedAt = cp.CreatedAt
	if patch != nil {
		if strings.TrimSpace(patch.Title) != "" {
			task.Title = strings.TrimSpace(patch.Title)
		}
		if strings.TrimSpace(patch.Project) != "" {
			task.Project = strings.TrimSpace(patch.Project)
		}
		if patch.Status != "" {
			task.Status = patch.Status
		}
		if strings.TrimSpace(patch.Goal) != "" {
			task.Goal = strings.TrimSpace(patch.Goal)
		}
		if strings.TrimSpace(patch.CurrentState) != "" {
			task.CurrentState = strings.TrimSpace(patch.CurrentState)
		} else {
			task.CurrentState = cp.Summary
		}
		if patch.NextSteps != nil {
			task.NextSteps = *patch.NextSteps
		}
	} else {
		task.CurrentState = cp.Summary
	}
	if task.Project == "" && cp.Workspace != "" {
		task.Project = filepath.Base(cp.Workspace)
	}

	task, err = upsertTaskTx(ctx, tx, task)
	if err != nil {
		return domain.Task{}, domain.Checkpoint{}, err
	}
	cp.TaskID = task.ID
	if err := cp.Validate(); err != nil {
		return domain.Task{}, domain.Checkpoint{}, err
	}

	decJSON, _ := json.Marshal(nonNilSlice(cp.Decisions))
	blkJSON, _ := json.Marshal(nonNilSlice(cp.Blockers))
	artJSON, _ := json.Marshal(nonNilSlice(cp.Artifacts))
	_, err = tx.ExecContext(ctx, `
		INSERT INTO checkpoints (id, task_id, device_id, client, workspace, summary, decisions, blockers, artifacts, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cp.ID, cp.TaskID, cp.DeviceID, cp.Client, cp.Workspace, cp.Summary,
		string(decJSON), string(blkJSON), string(artJSON), formatTime(cp.CreatedAt),
	)
	if err != nil {
		return domain.Task{}, domain.Checkpoint{}, err
	}

	body := strings.TrimSpace(strings.Join([]string{
		cp.Summary,
		strings.Join(cp.Decisions, "\n"),
		strings.Join(cp.Blockers, "\n"),
	}, "\n"))
	if err := indexDocTx(ctx, tx, "checkpoint", cp.ID, cp.DeviceID, task.Project, "checkpoint", formatTime(cp.CreatedAt), task.Title, body); err != nil {
		return domain.Task{}, domain.Checkpoint{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Task{}, domain.Checkpoint{}, err
	}
	return task, cp, nil
}

// ListCheckpoints returns up to limit recent checkpoints for a task in chronological order.
func (s *Store) ListCheckpoints(ctx context.Context, taskID string, limit int) ([]domain.Checkpoint, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, task_id, device_id, client, workspace, summary, decisions, blockers, artifacts, created_at
		FROM checkpoints WHERE task_id = ? ORDER BY created_at DESC LIMIT ?`,
		strings.TrimSpace(taskID), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var rev []domain.Checkpoint
	for rows.Next() {
		cp, err := scanCheckpoint(rows)
		if err != nil {
			return nil, err
		}
		rev = append(rev, cp)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Reverse to chronological order for timeline presentation.
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}

// SaveMemory persists a durable Memory and atomically supersedes an older memory if supersedesID is set.
func (s *Store) SaveMemory(ctx context.Context, mem domain.Memory, supersedesID string) (domain.Memory, error) {
	now := time.Now().UTC()
	if strings.TrimSpace(mem.ID) == "" {
		mem.ID = domain.NewULIDAt(now)
	}
	if mem.Status == "" {
		mem.Status = domain.MemoryStatusActive
	}
	if mem.ValidFrom.IsZero() {
		mem.ValidFrom = now
	}
	if mem.CreatedAt.IsZero() {
		mem.CreatedAt = now
	}
	if mem.UpdatedAt.IsZero() {
		mem.UpdatedAt = now
	}
	if err := mem.Validate(); err != nil {
		return domain.Memory{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Memory{}, err
	}
	defer tx.Rollback()

	var validUntil sql.NullString
	if mem.ValidUntil != nil {
		validUntil = sql.NullString{String: formatTime(*mem.ValidUntil), Valid: true}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO memories (id, kind, scope, content, source_task_id, source_device_id, status, superseded_by, valid_from, valid_until, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		mem.ID, string(mem.Kind), mem.Scope, mem.Content, mem.SourceTaskID, mem.SourceDeviceID,
		string(mem.Status), mem.SupersededBy, formatTime(mem.ValidFrom), validUntil,
		formatTime(mem.CreatedAt), formatTime(mem.UpdatedAt),
	)
	if err != nil {
		return domain.Memory{}, err
	}

	if mem.Status == domain.MemoryStatusActive {
		if err := indexDocTx(ctx, tx, "memory", mem.ID, mem.SourceDeviceID, scopeToProject(mem.Scope), string(mem.Kind),
			formatTime(mem.UpdatedAt), mem.Scope+" "+string(mem.Kind), mem.Content); err != nil {
			return domain.Memory{}, err
		}
	}

	supersedesID = strings.TrimSpace(supersedesID)
	if supersedesID != "" {
		row := tx.QueryRowContext(ctx, `
			SELECT id, kind, scope, content, source_task_id, source_device_id, status, superseded_by, valid_from, valid_until, created_at, updated_at
			FROM memories WHERE id = ?`, supersedesID)
		oldMem, err := scanMemory(row)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Memory{}, fmt.Errorf("%w: superseded memory %q", ErrNotFound, supersedesID)
		}
		if err != nil {
			return domain.Memory{}, err
		}
		if err := oldMem.Supersede(mem.ID, mem.UpdatedAt); err != nil {
			return domain.Memory{}, err
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE memories SET status = ?, superseded_by = ?, valid_until = ?, updated_at = ? WHERE id = ?`,
			string(oldMem.Status), oldMem.SupersededBy, formatTime(*oldMem.ValidUntil), formatTime(oldMem.UpdatedAt), oldMem.ID,
		)
		if err != nil {
			return domain.Memory{}, err
		}
		if err := deleteIndexDocTx(ctx, tx, "memory", oldMem.ID); err != nil {
			return domain.Memory{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return domain.Memory{}, err
	}
	return mem, nil
}

// RetractMemory marks a memory retracted and removes it from default search recall.
func (s *Store) RetractMemory(ctx context.Context, id string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	ts := formatTime(at)
	res, err := tx.ExecContext(ctx, `
		UPDATE memories SET status = 'retracted', valid_until = COALESCE(valid_until, ?), updated_at = ?
		WHERE id = ? AND status <> 'retracted'`,
		ts, ts, strings.TrimSpace(id),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if err := deleteIndexDocTx(ctx, tx, "memory", strings.TrimSpace(id)); err != nil {
		return err
	}
	return tx.Commit()
}

// ListActiveMemories lists currently active memories ordered by updated_at DESC.
func (s *Store) ListActiveMemories(ctx context.Context, scope, taskID string, limit int) ([]domain.Memory, error) {
	if limit <= 0 {
		limit = 20
	}
	query := `
		SELECT id, kind, scope, content, source_task_id, source_device_id, status, superseded_by, valid_from, valid_until, created_at, updated_at
		FROM memories WHERE status = 'active'`
	var args []any
	if strings.TrimSpace(scope) != "" {
		query += " AND (scope = ? OR scope = 'global')"
		args = append(args, strings.TrimSpace(scope))
	}
	if strings.TrimSpace(taskID) != "" {
		query += " AND source_task_id = ?"
		args = append(args, strings.TrimSpace(taskID))
	}
	query += " ORDER BY updated_at DESC LIMIT ?"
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

// ListMemories returns memories filtered by optional status ("all" or empty for any) and substring query.
func (s *Store) ListMemories(ctx context.Context, status, query string, limit int) ([]domain.Memory, error) {
	if limit <= 0 {
		limit = 50
	}
	sqlStr := `
		SELECT id, kind, scope, content, source_task_id, source_device_id, status, superseded_by, valid_from, valid_until, created_at, updated_at
		FROM memories WHERE 1=1`
	var args []any
	st := strings.ToLower(strings.TrimSpace(status))
	if st != "" && st != "all" {
		sqlStr += " AND status = ?"
		args = append(args, st)
	}
	if q := strings.TrimSpace(query); q != "" {
		pat := "%" + q + "%"
		sqlStr += " AND (content LIKE ? OR scope LIKE ? OR kind LIKE ?)"
		args = append(args, pat, pat, pat)
	}
	sqlStr += " ORDER BY updated_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, sqlStr, args...)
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

// RestoreMemory reactivates a superseded or retracted memory and restores it to search_index.
func (s *Store) RestoreMemory(ctx context.Context, id string, at time.Time) (domain.Memory, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	id = strings.TrimSpace(id)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Memory{}, err
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, `
		SELECT id, kind, scope, content, source_task_id, source_device_id, status, superseded_by, valid_from, valid_until, created_at, updated_at
		FROM memories WHERE id = ?`, id)
	m, err := scanMemory(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Memory{}, ErrNotFound
	}
	if err != nil {
		return domain.Memory{}, err
	}

	m.Status = domain.MemoryStatusActive
	m.SupersededBy = ""
	m.ValidUntil = nil
	m.UpdatedAt = at

	if _, err := tx.ExecContext(ctx, `
		UPDATE memories SET status = 'active', superseded_by = '', valid_until = NULL, updated_at = ?
		WHERE id = ?`, formatTime(at), m.ID); err != nil {
		return domain.Memory{}, err
	}
	if err := indexDocTx(ctx, tx, "memory", m.ID, m.SourceDeviceID, scopeToProject(m.Scope), string(m.Kind),
		formatTime(m.UpdatedAt), m.Scope+" "+string(m.Kind), m.Content); err != nil {
		return domain.Memory{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Memory{}, err
	}
	return m, nil
}

// InsertRawTurns idempotently stores sanitized raw turns and indexes newly inserted rows into FTS5.
func (s *Store) InsertRawTurns(ctx context.Context, turns []domain.RawTurn) (inserted int, skipped int, err error) {
	if len(turns) == 0 {
		return 0, 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	for _, t := range turns {
		if t.CreatedAt.IsZero() {
			t.CreatedAt = now
		}
		if strings.TrimSpace(t.ID) == "" {
			t.ID = domain.NewULIDAt(t.CreatedAt)
		}
		cfJSON, _ := json.Marshal(nonNilSlice(t.ChangedFiles))
		res, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO raw_turns
				(id, device_id, source_ide, session_id, turn_seq, workspace, git_branch, changed_files, user_text, assistant_text, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			t.ID, t.DeviceID, t.SourceIDE, t.SessionID, t.TurnSeq,
			t.Workspace, t.GitBranch, string(cfJSON), t.UserText, t.AssistantText, formatTime(t.CreatedAt),
		)
		if err != nil {
			return 0, 0, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			skipped++
			continue
		}
		inserted++
		title := strings.TrimSpace(t.Workspace + " " + t.GitBranch)
		body := strings.TrimSpace(t.UserText + "\n" + t.AssistantText)
		if err := indexDocTx(ctx, tx, "raw_turn", t.ID, t.DeviceID, filepath.Base(t.Workspace), t.SourceIDE,
			formatTime(t.CreatedAt), title, body); err != nil {
			return 0, 0, err
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return inserted, skipped, nil
}

// ListUndigestedTurns loads undigested turns for a device+session ordered by turn_seq ASC.
func (s *Store) ListUndigestedTurns(ctx context.Context, deviceID, sessionID string, limit int) ([]domain.RawTurn, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, device_id, source_ide, session_id, turn_seq, workspace, git_branch, changed_files, user_text, assistant_text, digested_at, created_at
		FROM raw_turns
		WHERE device_id = ? AND session_id = ? AND digested_at IS NULL
		ORDER BY turn_seq ASC LIMIT ?`,
		deviceID, sessionID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.RawTurn
	for rows.Next() {
		rt, err := scanRawTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, rows.Err()
}

// ListUndigestedSessions returns distinct (device_id, session_id) pairs whose newest undigested turn precedes olderThan.
func (s *Store) ListUndigestedSessions(ctx context.Context, olderThan time.Time, limit int) ([][2]string, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT device_id, session_id
		FROM raw_turns
		WHERE digested_at IS NULL
		GROUP BY device_id, session_id
		HAVING MAX(created_at) <= ?
		ORDER BY MAX(created_at) ASC
		LIMIT ?`,
		formatTime(olderThan), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out [][2]string
	for rows.Next() {
		var devID, sessID string
		if err := rows.Scan(&devID, &sessID); err != nil {
			return nil, err
		}
		out = append(out, [2]string{devID, sessID})
	}
	return out, rows.Err()
}

// MarkTurnsDigested stamps digested_at on the supplied raw turn IDs.
func (s *Store) MarkTurnsDigested(ctx context.Context, turnIDs []string, at time.Time) error {
	if len(turnIDs) == 0 {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	placeholders := make([]string, len(turnIDs))
	args := make([]any, 0, len(turnIDs)+1)
	args = append(args, formatTime(at))
	for i, id := range turnIDs {
		placeholders[i] = "?"
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE raw_turns SET digested_at = ? WHERE id IN ("+strings.Join(placeholders, ",")+")",
		args...,
	)
	return err
}

// ListRecentRawTurns returns newest raw turns across devices for fallback briefing.
func (s *Store) ListRecentRawTurns(ctx context.Context, limit int) ([]domain.RawTurn, error) {
	if limit <= 0 {
		limit = 5
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, device_id, source_ide, session_id, turn_seq, workspace, git_branch, changed_files, user_text, assistant_text, digested_at, created_at
		FROM raw_turns ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.RawTurn
	for rows.Next() {
		rt, err := scanRawTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, rows.Err()
}
