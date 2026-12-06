package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode"

	"baton/internal/domain"
)

// RecallQuery filters and searches cross-device knowledge in search_index.
type RecallQuery struct {
	Query      string
	DeviceID   string
	Project    string
	Kind       string
	EntityType string
	Since      *time.Time
	Limit      int
}

// RecallHit is one matched entity from tasks, checkpoints, memories, or raw turns.
type RecallHit struct {
	EntityType string  `json:"entity_type"`
	EntityID   string  `json:"entity_id"`
	DeviceID   string  `json:"device_id"`
	Project    string  `json:"project"`
	Kind       string  `json:"kind"`
	CreatedAt  string  `json:"created_at"`
	Title      string  `json:"title"`
	Snippet    string  `json:"snippet"`
	Score      float64 `json:"score,omitempty"`
}

func indexTaskTx(ctx context.Context, tx *sql.Tx, t domain.Task) error {
	if t.Status == domain.TaskStatusArchived {
		return deleteIndexDocTx(ctx, tx, "task", t.ID)
	}
	body := strings.TrimSpace(strings.Join([]string{
		t.Goal,
		t.CurrentState,
		strings.Join(t.NextSteps, "\n"),
	}, "\n"))
	return indexDocTx(ctx, tx, "task", t.ID, t.LastDeviceID, t.Project, string(t.Status), formatTime(t.UpdatedAt), t.Title, body)
}

func indexDocTx(ctx context.Context, tx *sql.Tx, entityType, entityID, deviceID, project, kind, createdAt, title, body string) error {
	if err := deleteIndexDocTx(ctx, tx, entityType, entityID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO search_index (entity_type, entity_id, device_id, project, kind, created_at, title, body)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		entityType, entityID, deviceID, project, kind, createdAt, title, body,
	)
	return err
}

func deleteIndexDocTx(ctx context.Context, tx *sql.Tx, entityType, entityID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM search_index WHERE entity_type = ? AND entity_id = ?`, entityType, entityID)
	return err
}

// Recall searches active tasks, checkpoints, active memories, and raw turns using FTS5 trigram + LIKE fallback.
func (s *Store) Recall(ctx context.Context, q RecallQuery) ([]RecallHit, error) {
	if q.Limit <= 0 {
		q.Limit = 10
	}
	filterSQL, filterArgs := buildRecallFilters(q)
	trimmed := strings.TrimSpace(q.Query)

	if trimmed == "" {
		sqlStr := `SELECT entity_type, entity_id, device_id, project, kind, created_at, title, body, 0.0
			FROM search_index WHERE 1=1` + filterSQL + ` ORDER BY created_at DESC LIMIT ?`
		return s.queryRecallHits(ctx, sqlStr, append(filterArgs, q.Limit)...)
	}

	trigrams, shortTerms := tokenizeQuery(trimmed)
	if len(trigrams) > 0 {
		ftsExpr := buildFTSOrExpr(trigrams)
		args := append([]any{ftsExpr}, filterArgs...)
		args = append(args, q.Limit)
		sqlStr := `SELECT entity_type, entity_id, device_id, project, kind, created_at, title, body,
			bm25(search_index, 0,0,0,0,0,0, 2.0, 1.0)
			FROM search_index
			WHERE search_index MATCH ?` + filterSQL + `
			ORDER BY bm25(search_index, 0,0,0,0,0,0, 2.0, 1.0), created_at DESC
			LIMIT ?`
		hits, err := s.queryRecallHits(ctx, sqlStr, args...)
		if err != nil {
			return nil, err
		}
		if len(hits) > 0 {
			return hits, nil
		}
	}

	// Fallback for 2-char Chinese/ASCII terms (below FTS5 trigram minimum length of 3).
	likeTerms := shortTerms
	if len(likeTerms) == 0 {
		likeTerms = []string{trimmed}
	}
	var orClauses []string
	var likeArgs []any
	for _, term := range likeTerms {
		pat := "%" + term + "%"
		orClauses = append(orClauses, "(title LIKE ? OR body LIKE ?)")
		likeArgs = append(likeArgs, pat, pat)
	}
	args := append(likeArgs, filterArgs...)
	args = append(args, q.Limit)
	sqlStr := `SELECT entity_type, entity_id, device_id, project, kind, created_at, title, body, 0.0
		FROM search_index
		WHERE (` + strings.Join(orClauses, " OR ") + `)` + filterSQL + `
		ORDER BY created_at DESC
		LIMIT ?`
	return s.queryRecallHits(ctx, sqlStr, args...)
}

func buildRecallFilters(q RecallQuery) (string, []any) {
	var b strings.Builder
	var args []any
	if v := strings.TrimSpace(q.EntityType); v != "" {
		b.WriteString(" AND entity_type = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.DeviceID); v != "" {
		b.WriteString(" AND device_id = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Project); v != "" {
		b.WriteString(" AND LOWER(project) LIKE '%' || LOWER(?) || '%'")
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Kind); v != "" {
		b.WriteString(" AND kind = ?")
		args = append(args, v)
	}
	if q.Since != nil && !q.Since.IsZero() {
		b.WriteString(" AND created_at >= ?")
		args = append(args, formatTime(q.Since.UTC()))
	}
	return b.String(), args
}

func (s *Store) queryRecallHits(ctx context.Context, query string, args ...any) ([]RecallHit, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []RecallHit
	for rows.Next() {
		var h RecallHit
		var body string
		if err := rows.Scan(&h.EntityType, &h.EntityID, &h.DeviceID, &h.Project, &h.Kind, &h.CreatedAt, &h.Title, &body, &h.Score); err != nil {
			return nil, err
		}
		h.Snippet = trimRunes(strings.TrimSpace(body), 320)
		out = append(out, h)
	}
	return out, rows.Err()
}

// BuildBriefing formats a compact (~300-350 char) cross-device handoff briefing.
func (s *Store) BuildBriefing(ctx context.Context, maxRunes int) (string, error) {
	if maxRunes <= 0 {
		maxRunes = 350
	}
	devices, err := s.ListDevices(ctx)
	if err != nil {
		return "", err
	}
	tasks, err := s.ListTasks(ctx, []domain.TaskStatus{domain.TaskStatusActive, domain.TaskStatusBlocked}, 4)
	if err != nil {
		return "", err
	}
	memories, err := s.ListActiveMemories(ctx, "", "", 4)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString("# Baton 近况\n")
	if len(devices) > 0 {
		b.WriteString("设备:")
		for i, d := range devices {
			if i >= 4 {
				break
			}
			if d.IsRevoked() {
				continue
			}
			ws := d.LastWorkspace
			if ws == "" {
				ws = "-"
			}
			fmt.Fprintf(&b, " %s(%s,%s)", d.ID, d.OS, trimRunes(ws, 18))
		}
		b.WriteByte('\n')
	}

	if len(tasks) > 0 {
		b.WriteString("任务:\n")
		for _, t := range tasks {
			next := ""
			if len(t.NextSteps) > 0 {
				next = "→" + trimRunes(t.NextSteps[0], 24)
			}
			fmt.Fprintf(&b, "- [%s] %s: %s%s (%s)\n", t.Status, trimRunes(t.Title, 36), trimRunes(t.CurrentState, 44), next, t.LastDeviceID)
		}
	}

	if len(memories) > 0 {
		b.WriteString("记忆:\n")
		for _, m := range memories {
			fmt.Fprintf(&b, "- [%s] %s\n", m.Kind, trimRunes(m.Content, 42))
		}
	}

	if len(tasks) == 0 && len(memories) == 0 {
		turns, err := s.ListRecentRawTurns(ctx, 3)
		if err != nil {
			return "", err
		}
		if len(turns) > 0 {
			b.WriteString("近期对话:\n")
			for _, rt := range turns {
				fmt.Fprintf(&b, "- (%s/%s) %s → %s\n", rt.DeviceID, rt.SourceIDE, trimRunes(rt.UserText, 28), trimRunes(rt.AssistantText, 40))
			}
		} else {
			b.WriteString("暂无跨设备记录。\n")
		}
	}

	return trimRunes(strings.TrimSpace(b.String()), maxRunes), nil
}

func tokenizeQuery(q string) (trigrams []string, shortTerms []string) {
	seenTri := make(map[string]struct{})
	seenShort := make(map[string]struct{})
	addTri := func(s string) {
		if len(trigrams) >= 24 {
			return
		}
		if _, ok := seenTri[s]; !ok {
			seenTri[s] = struct{}{}
			trigrams = append(trigrams, s)
		}
	}
	addShort := func(s string) {
		if len(shortTerms) >= 24 {
			return
		}
		if _, ok := seenShort[s]; !ok {
			seenShort[s] = struct{}{}
			shortTerms = append(shortTerms, s)
		}
	}

	var asciiBuf []rune
	var cjkBuf []rune
	flushASCII := func() {
		if len(asciiBuf) == 0 {
			return
		}
		w := strings.ToLower(string(asciiBuf))
		asciiBuf = asciiBuf[:0]
		if _, stop := enStopwords[w]; stop {
			return
		}
		if len([]rune(w)) >= 3 {
			addTri(w)
		} else if len([]rune(w)) == 2 {
			addShort(w)
		}
	}
	flushCJK := func() {
		if len(cjkBuf) == 0 {
			return
		}
		for i := 0; i+3 <= len(cjkBuf); i++ {
			addTri(string(cjkBuf[i : i+3]))
		}
		for i := 0; i+2 <= len(cjkBuf); i++ {
			addShort(string(cjkBuf[i : i+2]))
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range q {
		switch {
		case unicode.Is(unicode.Han, r):
			flushASCII()
			if _, filler := zhFillers[r]; filler {
				flushCJK()
				continue
			}
			cjkBuf = append(cjkBuf, r)
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			flushCJK()
			asciiBuf = append(asciiBuf, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return trigrams, shortTerms
}

func buildFTSOrExpr(terms []string) string {
	quoted := make([]string, len(terms))
	for i, t := range terms {
		quoted[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	return strings.Join(quoted, " OR ")
}

var enStopwords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "with": {}, "what": {}, "how": {},
	"was": {}, "were": {}, "are": {}, "did": {}, "does": {}, "have": {},
	"has": {}, "from": {}, "that": {}, "this": {}, "it": {}, "in": {},
	"on": {}, "to": {}, "of": {}, "is": {}, "be": {}, "by": {}, "at": {},
}

var zhFillers = map[rune]struct{}{
	'的': {}, '了': {}, '吗': {}, '呢': {}, '啊': {}, '吧': {}, '呀': {},
	'么': {}, '在': {}, '是': {}, '有': {}, '和': {}, '与': {}, '我': {},
	'你': {}, '他': {}, '它': {}, '这': {}, '那': {}, '请': {}, '问': {},
}
