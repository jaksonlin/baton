package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"baton/internal/domain"
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

const timeLayout = "2006-01-02T15:04:05.000000000Z"

var (
	ErrNotFound     = errors.New("not found")
	ErrUnauthorized = errors.New("unauthorized device token")
)

// Store wraps the single SQLite database for Baton.
type Store struct {
	db *sql.DB
}

// Open initializes SQLite with WAL mode, foreign keys, and schema migration.
func Open(path string) (*Store, error) {
	if path != ":memory:" && !strings.HasPrefix(path, "file:") {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db dir: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// modernc.org/sqlite performs best and avoids SQLITE_BUSY with a single pooled writer.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA synchronous=NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %q: %w", p, err)
		}
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	return s.db.Close()
}

// DB exposes the underlying *sql.DB for maintenance tasks.
func (s *Store) DB() *sql.DB {
	return s.db
}

// HashToken computes the SHA-256 hex digest of a raw Bearer token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// CreateDeviceToken registers a device and returns the newly generated raw token once.
func (s *Store) CreateDeviceToken(ctx context.Context, id, name, osName, defaultClient string) (domain.Device, string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.Device{}, "", fmt.Errorf("%w: device id is required", domain.ErrValidation)
	}
	if strings.TrimSpace(name) == "" {
		name = id
	}
	rawBytes := make([]byte, 24)
	if _, err := rand.Read(rawBytes); err != nil {
		return domain.Device{}, "", err
	}
	rawToken := "bt_dev_" + hex.EncodeToString(rawBytes)
	now := time.Now().UTC()

	dev := domain.Device{
		ID:            id,
		Name:          strings.TrimSpace(name),
		OS:            strings.TrimSpace(osName),
		DefaultClient: strings.TrimSpace(defaultClient),
		TokenHash:     HashToken(rawToken),
		CreatedAt:     now,
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO devices (id, name, os, default_client, token_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		dev.ID, dev.Name, dev.OS, dev.DefaultClient, dev.TokenHash, formatTime(dev.CreatedAt),
	)
	if err != nil {
		return domain.Device{}, "", fmt.Errorf("insert device: %w", err)
	}
	return dev, rawToken, nil
}

// ListDevices returns all registered devices ordered by recent activity.
func (s *Store) ListDevices(ctx context.Context) ([]domain.Device, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, os, default_client, token_hash, last_seen_at, last_workspace, revoked_at, created_at
		FROM devices
		ORDER BY COALESCE(last_seen_at, created_at) DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RevokeDevice marks a device token as revoked.
func (s *Store) RevokeDevice(ctx context.Context, id string) error {
	now := formatTime(time.Now().UTC())
	res, err := s.db.ExecContext(ctx, `
		UPDATE devices SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		now, strings.TrimSpace(id),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// AuthenticateDevice resolves a non-revoked device from its raw token.
func (s *Store) AuthenticateDevice(ctx context.Context, rawToken string) (domain.Device, error) {
	if strings.TrimSpace(rawToken) == "" {
		return domain.Device{}, ErrUnauthorized
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, os, default_client, token_hash, last_seen_at, last_workspace, revoked_at, created_at
		FROM devices
		WHERE token_hash = ? AND revoked_at IS NULL`,
		HashToken(rawToken),
	)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Device{}, ErrUnauthorized
	}
	return d, err
}

// TouchDevice updates last_seen_at and optionally last_workspace for a device.
func (s *Store) TouchDevice(ctx context.Context, id, workspace string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	workspace = strings.TrimSpace(workspace)
	_, err := s.db.ExecContext(ctx, `
		UPDATE devices
		SET last_seen_at = ?,
		    last_workspace = CASE WHEN ? <> '' THEN ? ELSE last_workspace END
		WHERE id = ?`,
		formatTime(at), workspace, workspace, id,
	)
	return err
}

// UpsertTask creates or updates a Task and refreshes its search index entry.
func (s *Store) UpsertTask(ctx context.Context, task domain.Task) (domain.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Task{}, err
	}
	defer tx.Rollback()

	saved, err := upsertTaskTx(ctx, tx, task)
	if err != nil {
		return domain.Task{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Task{}, err
	}
	return saved, nil
}

func upsertTaskTx(ctx context.Context, tx *sql.Tx, task domain.Task) (domain.Task, error) {
	now := time.Now().UTC()
	if strings.TrimSpace(task.ID) == "" {
		task.ID = domain.NewULIDAt(now)
	}
	if task.Status == "" {
		task.Status = domain.TaskStatusActive
	}
	if task.CreatedAt.IsZero() {
		task.CreatedAt = now
	}
	if task.UpdatedAt.IsZero() {
		task.UpdatedAt = now
	}
	if err := task.Validate(); err != nil {
		return domain.Task{}, err
	}

	var existingCreatedAt, existingProject, existingGoal string
	err := tx.QueryRowContext(ctx, `SELECT created_at, project, goal FROM tasks WHERE id = ?`, task.ID).
		Scan(&existingCreatedAt, &existingProject, &existingGoal)
	if err == nil {
		if parsed, pErr := parseTime(existingCreatedAt); pErr == nil {
			task.CreatedAt = parsed
		}
		if strings.TrimSpace(task.Project) == "" {
			task.Project = existingProject
		}
		if strings.TrimSpace(task.Goal) == "" {
			task.Goal = existingGoal
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, err
	}

	nextJSON, err := json.Marshal(nonNilSlice(task.NextSteps))
	if err != nil {
		return domain.Task{}, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO tasks (id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			project = excluded.project,
			status = excluded.status,
			goal = excluded.goal,
			current_state = excluded.current_state,
			next_steps = excluded.next_steps,
			last_device_id = CASE WHEN excluded.last_device_id <> '' THEN excluded.last_device_id ELSE tasks.last_device_id END,
			updated_at = excluded.updated_at`,
		task.ID, task.Title, task.Project, string(task.Status), task.Goal,
		task.CurrentState, string(nextJSON), task.LastDeviceID,
		formatTime(task.CreatedAt), formatTime(task.UpdatedAt),
	)
	if err != nil {
		return domain.Task{}, err
	}

	if err := indexTaskTx(ctx, tx, task); err != nil {
		return domain.Task{}, err
	}
	return task, nil
}

// GetTask loads a single task by exact ID.
func (s *Store) GetTask(ctx context.Context, id string) (domain.Task, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at
		FROM tasks WHERE id = ?`, strings.TrimSpace(id))
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, ErrNotFound
	}
	return t, err
}

// ListTasks lists tasks filtered by statuses (all if empty), ordered by updated_at DESC.
func (s *Store) ListTasks(ctx context.Context, statuses []domain.TaskStatus, limit int) ([]domain.Task, error) {
	if limit <= 0 {
		limit = 20
	}
	query := `
		SELECT id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at
		FROM tasks`
	var args []any
	if len(statuses) > 0 {
		placeholders := make([]string, len(statuses))
		for i, st := range statuses {
			placeholders[i] = "?"
			args = append(args, string(st))
		}
		query += " WHERE status IN (" + strings.Join(placeholders, ",") + ")"
	}
	query += " ORDER BY updated_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []domain.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// FindTaskByQuery resolves a task by exact ID, exact title, substring match, or FTS5 recall.
func (s *Store) FindTaskByQuery(ctx context.Context, query string) (domain.Task, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		tasks, err := s.ListTasks(ctx, []domain.TaskStatus{domain.TaskStatusActive, domain.TaskStatusBlocked}, 1)
		if err != nil {
			return domain.Task{}, err
		}
		if len(tasks) > 0 {
			return tasks[0], nil
		}
		tasks, err = s.ListTasks(ctx, nil, 1)
		if err != nil {
			return domain.Task{}, err
		}
		if len(tasks) == 0 {
			return domain.Task{}, ErrNotFound
		}
		return tasks[0], nil
	}

	if t, err := s.GetTask(ctx, q); err == nil {
		return t, nil
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at
		FROM tasks WHERE LOWER(title) = LOWER(?) ORDER BY updated_at DESC LIMIT 1`, q)
	if t, err := scanTask(row); err == nil {
		return t, nil
	}

	pattern := "%" + q + "%"
	row = s.db.QueryRowContext(ctx, `
		SELECT id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at
		FROM tasks
		WHERE title LIKE ? OR project LIKE ? OR goal LIKE ? OR current_state LIKE ?
		ORDER BY CASE status WHEN 'active' THEN 0 WHEN 'blocked' THEN 1 WHEN 'paused' THEN 2 ELSE 3 END, updated_at DESC
		LIMIT 1`, pattern, pattern, pattern, pattern)
	if t, err := scanTask(row); err == nil {
		return t, nil
	}

	hits, err := s.Recall(ctx, RecallQuery{Query: q, EntityType: "task", Limit: 1})
	if err != nil {
		return domain.Task{}, err
	}
	if len(hits) > 0 {
		return s.GetTask(ctx, hits[0].EntityID)
	}
	return domain.Task{}, ErrNotFound
}

// UpdateTaskStatus updates a task's status and search index visibility.
func (s *Store) UpdateTaskStatus(ctx context.Context, id string, status domain.TaskStatus, at time.Time) error {
	if !status.Valid() {
		return fmt.Errorf("%w: %q", domain.ErrInvalidStatus, status)
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, `
		SELECT id, title, project, status, goal, current_state, next_steps, last_device_id, created_at, updated_at
		FROM tasks WHERE id = ?`, strings.TrimSpace(id))
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}

	t.Status = status
	t.UpdatedAt = at
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET status = ?, updated_at = ? WHERE id = ?`,
		string(status), formatTime(at), t.ID); err != nil {
		return err
	}
	if err := indexTaskTx(ctx, tx, t); err != nil {
		return err
	}
	return tx.Commit()
}
