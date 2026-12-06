package store

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"baton/internal/domain"
)

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDevice(r rowScanner) (domain.Device, error) {
	var d domain.Device
	var lastSeen, revoked sql.NullString
	var created string
	if err := r.Scan(&d.ID, &d.Name, &d.OS, &d.DefaultClient, &d.TokenHash, &lastSeen, &d.LastWorkspace, &revoked, &created); err != nil {
		return domain.Device{}, err
	}
	d.CreatedAt, _ = parseTime(created)
	if lastSeen.Valid && lastSeen.String != "" {
		if t, err := parseTime(lastSeen.String); err == nil {
			d.LastSeenAt = &t
		}
	}
	if revoked.Valid && revoked.String != "" {
		if t, err := parseTime(revoked.String); err == nil {
			d.RevokedAt = &t
		}
	}
	return d, nil
}

func scanTask(r rowScanner) (domain.Task, error) {
	var t domain.Task
	var status, nextJSON, created, updated string
	if err := r.Scan(&t.ID, &t.Title, &t.Project, &status, &t.Goal, &t.CurrentState, &nextJSON, &t.LastDeviceID, &created, &updated); err != nil {
		return domain.Task{}, err
	}
	t.Status = domain.TaskStatus(status)
	_ = json.Unmarshal([]byte(nextJSON), &t.NextSteps)
	t.CreatedAt, _ = parseTime(created)
	t.UpdatedAt, _ = parseTime(updated)
	return t, nil
}

func scanCheckpoint(r rowScanner) (domain.Checkpoint, error) {
	var cp domain.Checkpoint
	var decJSON, blkJSON, artJSON, created string
	if err := r.Scan(&cp.ID, &cp.TaskID, &cp.DeviceID, &cp.Client, &cp.Workspace, &cp.Summary, &decJSON, &blkJSON, &artJSON, &created); err != nil {
		return domain.Checkpoint{}, err
	}
	_ = json.Unmarshal([]byte(decJSON), &cp.Decisions)
	_ = json.Unmarshal([]byte(blkJSON), &cp.Blockers)
	_ = json.Unmarshal([]byte(artJSON), &cp.Artifacts)
	cp.CreatedAt, _ = parseTime(created)
	return cp, nil
}

func scanMemory(r rowScanner) (domain.Memory, error) {
	var m domain.Memory
	var kind, status, validFrom, created, updated string
	var validUntil sql.NullString
	if err := r.Scan(&m.ID, &kind, &m.Scope, &m.Content, &m.SourceTaskID, &m.SourceDeviceID, &status, &m.SupersededBy, &validFrom, &validUntil, &created, &updated); err != nil {
		return domain.Memory{}, err
	}
	m.Kind = domain.MemoryKind(kind)
	m.Status = domain.MemoryStatus(status)
	m.ValidFrom, _ = parseTime(validFrom)
	if validUntil.Valid && validUntil.String != "" {
		if t, err := parseTime(validUntil.String); err == nil {
			m.ValidUntil = &t
		}
	}
	m.CreatedAt, _ = parseTime(created)
	m.UpdatedAt, _ = parseTime(updated)
	return m, nil
}

func scanRawTurn(r rowScanner) (domain.RawTurn, error) {
	var rt domain.RawTurn
	var cfJSON, created string
	var digested sql.NullString
	if err := r.Scan(&rt.ID, &rt.DeviceID, &rt.SourceIDE, &rt.SessionID, &rt.TurnSeq, &rt.Workspace, &rt.GitBranch, &cfJSON, &rt.UserText, &rt.AssistantText, &digested, &created); err != nil {
		return domain.RawTurn{}, err
	}
	_ = json.Unmarshal([]byte(cfJSON), &rt.ChangedFiles)
	if digested.Valid && digested.String != "" {
		if t, err := parseTime(digested.String); err == nil {
			rt.DigestedAt = &t
		}
	}
	rt.CreatedAt, _ = parseTime(created)
	return rt, nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

func parseTime(s string) (time.Time, error) {
	return time.Parse(timeLayout, s)
}

func scopeToProject(scope string) string {
	if strings.HasPrefix(scope, "project:") {
		return strings.TrimPrefix(scope, "project:")
	}
	return ""
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func trimRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}
