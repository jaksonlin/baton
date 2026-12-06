package collector

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

type zcodeSource struct{}

func (zcodeSource) Name() string { return "zcode" }

func (zcodeSource) DiscoverDirs(opts Options) []string {
	var candidates []string
	candidates = append(candidates, opts.ExtraDirs["zcode"]...)
	if !opts.DisableDefaultHomeDiscovery {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, ".zcode"))
		}
		candidates = append(candidates, discoverWSLSubdirs(opts.WSLDistros, ".zcode")...)
	}
	return ExistingDirs(candidates)
}

func (zcodeSource) CollectDir(dir string, _ Options, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	return CollectZCode(dir, cursors)
}

// CollectZCode incrementally collects turns from a 智谱 ZCode config directory (~/.zcode).
func CollectZCode(zcodeDir string, cursors *CursorState) ([]CollectedTurn, map[string]CursorEntry, error) {
	if cursors == nil {
		cursors = &CursorState{Sessions: map[string]CursorEntry{}}
	}
	dbPath := resolveZCodeDBPath(zcodeDir)
	if dbPath == "" {
		return nil, nil, nil
	}

	sizeTag, modUnix, ok := sqliteFileFingerprint(dbPath)
	if !ok {
		return nil, nil, nil
	}
	fpKey := "zcode-db:" + dbPath
	if prev, exists := cursors.Sessions[fpKey]; exists && prev.FileSize == sizeTag && prev.ModTimeUnix == modUnix {
		return nil, nil, nil
	}

	db, cleanup, err := openSQLiteSnapshot(dbPath)
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()

	type zSession struct {
		id          string
		directory   string
		timeUpdated int64
	}
	sessRows, err := db.Query(`
		SELECT id, COALESCE(directory, ''), COALESCE(time_updated, 0)
		FROM session
		WHERE parent_id IS NULL AND time_deleted IS NULL
		ORDER BY time_updated ASC
	`)
	if err != nil {
		return nil, nil, fmt.Errorf("zcode query sessions: %w", err)
	}
	var sessions []zSession
	sessOrder := make(map[string]zSession)
	for sessRows.Next() {
		var s zSession
		if err := sessRows.Scan(&s.id, &s.directory, &s.timeUpdated); err != nil {
			_ = sessRows.Close()
			return nil, nil, fmt.Errorf("zcode scan session: %w", err)
		}
		sessions = append(sessions, s)
		sessOrder[s.id] = s
	}
	if err := sessRows.Err(); err != nil {
		_ = sessRows.Close()
		return nil, nil, fmt.Errorf("zcode session rows: %w", err)
	}
	_ = sessRows.Close()

	if len(sessions) == 0 {
		return nil, map[string]CursorEntry{
			fpKey: {FileSize: sizeTag, ModTimeUnix: modUnix},
		}, nil
	}

	partRows, err := db.Query(`
		SELECT message_id, data
		FROM part
		ORDER BY message_id ASC, sequence ASC, time_created ASC
	`)
	if err != nil {
		return nil, nil, fmt.Errorf("zcode query parts: %w", err)
	}
	type msgContent struct {
		texts   []string
		hasTool bool
	}
	partsByMsg := make(map[string]*msgContent)
	for partRows.Next() {
		var msgID, rawData string
		if err := partRows.Scan(&msgID, &rawData); err != nil {
			_ = partRows.Close()
			return nil, nil, fmt.Errorf("zcode scan part: %w", err)
		}
		var p struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(rawData), &p); err != nil {
			continue
		}
		mc := partsByMsg[msgID]
		if mc == nil {
			mc = &msgContent{}
			partsByMsg[msgID] = mc
		}
		switch p.Type {
		case "text":
			if t := strings.TrimSpace(p.Text); t != "" {
				mc.texts = append(mc.texts, t)
			}
		case "tool":
			mc.hasTool = true
		}
	}
	if err := partRows.Err(); err != nil {
		_ = partRows.Close()
		return nil, nil, fmt.Errorf("zcode part rows: %w", err)
	}
	_ = partRows.Close()

	msgRows, err := db.Query(`
		SELECT id, session_id, COALESCE(time_created, 0), data
		FROM message
		ORDER BY session_id ASC, sequence ASC, time_created ASC
	`)
	if err != nil {
		return nil, nil, fmt.Errorf("zcode query messages: %w", err)
	}
	type zMsg struct {
		role        string
		text        string
		hasTool     bool
		timeCreated int64
	}
	msgsBySession := make(map[string][]zMsg)
	for msgRows.Next() {
		var id, sessID, rawData string
		var timeCreated int64
		if err := msgRows.Scan(&id, &sessID, &timeCreated, &rawData); err != nil {
			_ = msgRows.Close()
			return nil, nil, fmt.Errorf("zcode scan message: %w", err)
		}
		if _, ok := sessOrder[sessID]; !ok {
			continue
		}
		var m struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal([]byte(rawData), &m); err != nil {
			continue
		}
		mc := partsByMsg[id]
		if mc == nil || len(mc.texts) == 0 {
			continue
		}
		joined := strings.TrimSpace(strings.Join(mc.texts, "\n"))
		if joined == "" {
			continue
		}
		if m.Role == "user" && strings.HasPrefix(joined, "<task-notification>") {
			continue
		}
		msgsBySession[sessID] = append(msgsBySession[sessID], zMsg{
			role:        m.Role,
			text:        joined,
			hasTool:     mc.hasTool,
			timeCreated: timeCreated,
		})
	}
	if err := msgRows.Err(); err != nil {
		_ = msgRows.Close()
		return nil, nil, fmt.Errorf("zcode message rows: %w", err)
	}
	_ = msgRows.Close()

	gitCache := make(map[string]gitCacheEntry)
	updates := map[string]CursorEntry{
		fpKey: {FileSize: sizeTag, ModTimeUnix: modUnix},
	}
	var out []CollectedTurn

	for _, sess := range sessions {
		msgs := msgsBySession[sess.id]
		if len(msgs) == 0 {
			continue
		}
		sessKey := "zcode:" + dbPath + "::" + sess.id
		prevSeq := cursors.Sessions[sessKey].LastTurnSeq
		branch, changed := cachedGitContext(gitCache, sess.directory)

		var turnSeq int64
		var curUser string
		var nonToolAssistant string
		var anyAssistant string
		var turnCreatedMs int64

		flushTurn := func() {
			reply := nonToolAssistant
			if reply == "" {
				reply = anyAssistant
			}
			if strings.TrimSpace(curUser) == "" || strings.TrimSpace(reply) == "" {
				return
			}
			turnSeq++
			if turnSeq > prevSeq {
				out, _ = appendTurnIfValid(
					out, "zcode", sess.id, turnSeq,
					sess.directory, branch, changed,
					curUser, reply, turnCreatedMs, sess.timeUpdated/1000,
				)
			}
		}

		for _, msg := range msgs {
			switch msg.role {
			case "user":
				flushTurn()
				curUser = msg.text
				nonToolAssistant = ""
				anyAssistant = ""
				turnCreatedMs = msg.timeCreated
			case "assistant":
				if curUser == "" {
					continue
				}
				anyAssistant = msg.text
				if !msg.hasTool {
					nonToolAssistant = msg.text
				}
				if msg.timeCreated > turnCreatedMs {
					turnCreatedMs = msg.timeCreated
				}
			}
		}
		flushTurn()

		if turnSeq > prevSeq {
			updates[sessKey] = CursorEntry{
				LastTurnSeq: turnSeq,
				FileSize:    sizeTag,
				ModTimeUnix: modUnix,
			}
		}
	}

	return out, updates, nil
}

func resolveZCodeDBPath(dir string) string {
	for _, cand := range []string{
		filepath.Join(dir, "cli", "db", "db.sqlite"),
		filepath.Join(dir, "db.sqlite"),
	} {
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}
