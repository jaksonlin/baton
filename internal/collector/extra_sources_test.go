package collector

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCollectZCodeAndWALIncremental(t *testing.T) {
	tmp := t.TempDir()
	zcodeDir := filepath.Join(tmp, ".zcode")
	dbDir := filepath.Join(zcodeDir, "cli", "db")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wsDir := filepath.Join(tmp, "proj-zcode")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dbDir, "db.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		PRAGMA journal_mode=WAL;
		PRAGMA wal_autocheckpoint=0;
		CREATE TABLE session (
			id TEXT PRIMARY KEY,
			parent_id TEXT,
			directory TEXT,
			time_deleted INTEGER,
			time_updated INTEGER
		);
		CREATE TABLE message (
			id TEXT PRIMARY KEY,
			session_id TEXT,
			sequence INTEGER,
			time_created INTEGER,
			data TEXT
		);
		CREATE TABLE part (
			id TEXT PRIMARY KEY,
			message_id TEXT,
			sequence INTEGER,
			time_created INTEGER,
			data TEXT
		);
		INSERT INTO session VALUES ('s-main', NULL, ?, NULL, 1700000100000);
		INSERT INTO session VALUES ('s-child', 's-main', ?, NULL, 1700000101000);
		INSERT INTO session VALUES ('s-deleted', NULL, ?, 1700000102000, 1700000102000);

		-- Ignored task notification
		INSERT INTO message VALUES ('m0', 's-main', 1, 1700000010000, '{"role":"user"}');
		INSERT INTO part VALUES ('p0', 'm0', 1, 1700000010000, '{"type":"text","text":"<task-notification>subagent done</task-notification>"}');

		-- Turn 1 user + intermediate tool/reasoning assistant + final text assistant
		INSERT INTO message VALUES ('m1', 's-main', 2, 1700000020000, '{"role":"user"}');
		INSERT INTO part VALUES ('p1', 'm1', 1, 1700000020000, '{"type":"text","text":"How does baton sync work?"}');

		INSERT INTO message VALUES ('m2', 's-main', 3, 1700000030000, '{"role":"assistant"}');
		INSERT INTO part VALUES ('p2a', 'm2', 1, 1700000030000, '{"type":"reasoning","text":"secret thoughts"}');
		INSERT INTO part VALUES ('p2b', 'm2', 2, 1700000030100, '{"type":"text","text":"Let me inspect syncer.go"}');
		INSERT INTO part VALUES ('p2c', 'm2', 3, 1700000030200, '{"type":"tool","text":"read_file"}');

		INSERT INTO message VALUES ('m3', 's-main', 4, 1700000040000, '{"role":"assistant"}');
		INSERT INTO part VALUES ('p3', 'm3', 1, 1700000040000, '{"type":"text","text":"It hashes cursors and uploads over XChaCha20 RPC."}');

		-- Subagent & deleted session messages (must be skipped)
		INSERT INTO message VALUES ('mc1', 's-child', 1, 1700000050000, '{"role":"user"}');
		INSERT INTO part VALUES ('pc1', 'mc1', 1, 1700000050000, '{"type":"text","text":"child prompt"}');
		INSERT INTO message VALUES ('mc2', 's-child', 2, 1700000051000, '{"role":"assistant"}');
		INSERT INTO part VALUES ('pc2', 'mc2', 1, 1700000051000, '{"type":"text","text":"child answer"}');

		INSERT INTO message VALUES ('md1', 's-deleted', 1, 1700000060000, '{"role":"user"}');
		INSERT INTO part VALUES ('pd1', 'md1', 1, 1700000060000, '{"type":"text","text":"deleted prompt"}');
		INSERT INTO message VALUES ('md2', 's-deleted', 2, 1700000061000, '{"role":"assistant"}');
		INSERT INTO part VALUES ('pd2', 'md2', 1, 1700000061000, '{"type":"text","text":"deleted answer"}');
	`, wsDir, wsDir, wsDir)
	if err != nil {
		t.Fatal(err)
	}

	cursors := &CursorState{Sessions: map[string]CursorEntry{}}
	turns, updates, err := CollectZCode(zcodeDir, cursors)
	if err != nil {
		t.Fatalf("CollectZCode failed: %v", err)
	}
	if len(turns) != 1 {
		t.Fatalf("got %d turns, want 1: %#v", len(turns), turns)
	}
	if turns[0].SourceIDE != "zcode" || turns[0].SessionID != "s-main" || turns[0].TurnSeq != 1 {
		t.Fatalf("unexpected metadata: %#v", turns[0])
	}
	if turns[0].UserText != "How does baton sync work?" {
		t.Fatalf("unexpected user text: %q", turns[0].UserText)
	}
	if turns[0].AssistantText != "It hashes cursors and uploads over XChaCha20 RPC." {
		t.Fatalf("unexpected assistant text: %q", turns[0].AssistantText)
	}

	for k, v := range updates {
		cursors.Sessions[k] = v
	}

	// Second pass with no DB changes returns 0 turns.
	turns2, _, err := CollectZCode(zcodeDir, cursors)
	if err != nil {
		t.Fatalf("CollectZCode 2nd pass failed: %v", err)
	}
	if len(turns2) != 0 {
		t.Fatalf("expected 0 turns on unchanged DB, got %d", len(turns2))
	}

	// Append Turn 2 strictly in WAL (wal_autocheckpoint=0 keeps main db file size unchanged).
	_, err = db.Exec(`
		INSERT INTO message VALUES ('m4', 's-main', 5, 1700000070000, '{"role":"user"}');
		INSERT INTO part VALUES ('p4', 'm4', 1, 1700000070000, '{"type":"text","text":"Where are cursors stored?"}');
		INSERT INTO message VALUES ('m5', 's-main', 6, 1700000080000, '{"role":"assistant"}');
		INSERT INTO part VALUES ('p5', 'm5', 1, 1700000080000, '{"type":"text","text":"In cursors.json inside ~/.baton."}');
	`)
	if err != nil {
		t.Fatal(err)
	}

	turns3, _, err := CollectZCode(zcodeDir, cursors)
	if err != nil {
		t.Fatalf("CollectZCode WAL append pass failed: %v", err)
	}
	if len(turns3) != 1 || turns3[0].TurnSeq != 2 || turns3[0].UserText != "Where are cursors stored?" {
		t.Fatalf("expected only Turn 2 from WAL append, got %#v", turns3)
	}
}

func TestCollectMiniMax(t *testing.T) {
	tmp := t.TempDir()
	mmDir := filepath.Join(tmp, ".minimax")
	dbDir := filepath.Join(mmDir, "v2", "sqlite")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wsDir := filepath.Join(tmp, "proj-minimax")
	_ = os.MkdirAll(wsDir, 0o755)

	dbPath := filepath.Join(dbDir, "runtime-state.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	_, err = db.Exec(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE local_runtime_sessions (
			session_id TEXT PRIMARY KEY,
			parent_session_id TEXT,
			workspace_dir TEXT,
			archived INTEGER,
			updated_at_ms INTEGER
		);
		CREATE TABLE local_runtime_message_rows (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT,
			role TEXT,
			turn_id TEXT,
			source TEXT,
			created_at_ms INTEGER,
			data_json TEXT
		);
		INSERT INTO local_runtime_sessions VALUES ('mm-1', NULL, ?, 0, 1700000200000);
		INSERT INTO local_runtime_sessions VALUES ('mm-sub', 'mm-1', ?, 0, 1700000201000);
		INSERT INTO local_runtime_sessions VALUES ('mm-arch', NULL, ?, 1, 1700000202000);

		-- Non-api row should be skipped
		INSERT INTO local_runtime_message_rows (session_id, role, turn_id, source, created_at_ms, data_json)
		VALUES ('mm-1', 'user', 't0', 'local_ui', 1700000190000, '{"msg_type":1,"msg_content":"ui noise"}');

		-- Turn 1: api user + tool msg_type=2 (skipped) + text msg_type=1 (kept)
		INSERT INTO local_runtime_message_rows (session_id, role, turn_id, source, created_at_ms, data_json)
		VALUES ('mm-1', 'user', 't1', 'api', 1700000200000, '{"msg_type":1,"msg_content":"Summarize config loading"}');
		INSERT INTO local_runtime_message_rows (session_id, role, turn_id, source, created_at_ms, data_json)
		VALUES ('mm-1', 'assistant', 't1', 'api', 1700000201000, '{"msg_type":2,"msg_content":"tool_call json"}');
		INSERT INTO local_runtime_message_rows (session_id, role, turn_id, source, created_at_ms, data_json)
		VALUES ('mm-1', 'assistant', 't1', 'api', 1700000202000, '{"msg_type":1,"msg_content":"ClientConfig loads config.toml and applies defaults."}');

		-- Subagent session row (skipped)
		INSERT INTO local_runtime_message_rows (session_id, role, turn_id, source, created_at_ms, data_json)
		VALUES ('mm-sub', 'user', 't1', 'api', 1700000205000, '{"msg_type":1,"msg_content":"sub prompt"}');
		INSERT INTO local_runtime_message_rows (session_id, role, turn_id, source, created_at_ms, data_json)
		VALUES ('mm-sub', 'assistant', 't1', 'api', 1700000206000, '{"msg_type":1,"msg_content":"sub resp"}');
	`, wsDir, wsDir, wsDir)
	if err != nil {
		t.Fatal(err)
	}

	cursors := &CursorState{Sessions: map[string]CursorEntry{}}
	turns, updates, err := CollectMiniMax(mmDir, cursors)
	if err != nil {
		t.Fatalf("CollectMiniMax failed: %v", err)
	}
	if len(turns) != 1 {
		t.Fatalf("got %d turns, want 1: %#v", len(turns), turns)
	}
	if turns[0].SourceIDE != "minimax" || turns[0].Workspace != wsDir || turns[0].AssistantText != "ClientConfig loads config.toml and applies defaults." {
		t.Fatalf("unexpected minimax turn: %#v", turns[0])
	}

	for k, v := range updates {
		cursors.Sessions[k] = v
	}
	turns2, _, err := CollectMiniMax(mmDir, cursors)
	if err != nil || len(turns2) != 0 {
		t.Fatalf("expected 0 turns on 2nd pass, got %d (%v)", len(turns2), err)
	}
}

func TestCollectKimi(t *testing.T) {
	tmp := t.TempDir()
	kimiDir := filepath.Join(tmp, ".kimi-code")
	wsA := filepath.Join(tmp, "repo-a")
	wsB := filepath.Join(tmp, "repo-b")
	mainDir := filepath.Join(kimiDir, "sessions", "wskey-a", "session_s1", "agents", "main")
	subDir := filepath.Join(kimiDir, "sessions", "wskey-a", "session_s1", "agents", "agent-helper")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// workspaces.json fallback & session_index.jsonl
	wsJSON, _ := json.Marshal(map[string]any{
		"workspaces": map[string]any{
			"wskey-a": map[string]string{"root": wsA},
			"wskey-b": map[string]string{"root": wsB},
		},
	})
	_ = os.WriteFile(filepath.Join(kimiDir, "workspaces.json"), wsJSON, 0o600)
	_ = os.WriteFile(filepath.Join(kimiDir, "session_index.jsonl"),
		[]byte(`{"sessionId":"s1","workDir":`+mustJSON(wsA)+`}`+"\n"), 0o600)

	wireContent := stringsJoinLines(
		`{"type":"turn.prompt","time":1791687268000,"input":[{"type":"text","text":"Check git status logic"}]}`,
		`{"type":"agent.message.appended","time":1791687268612,"message":{"message":{"role":"assistant","content":[{"type":"think","text":"thinking..."},{"type":"text","text":"It parses .git/HEAD"}]}}}`,
		`{"type":"turn.ended","time":1791687268612}`,
		`{"type":"turn.prompt","timestamp":1765015210,"input":[{"type":"text","text":"What about WSL paths?"}]}`,
		`{"type":"agent.message.appended","timestamp":1765015212,"message":{"message":{"role":"assistant","content":[{"type":"text","text":"WSL UNC paths map to //wsl.localhost/"}]}}}`,
		`{"type":"prompt.completed","timestamp":1765015215}`,
	)
	_ = os.WriteFile(filepath.Join(mainDir, "wire.jsonl"), []byte(wireContent), 0o600)

	// Subagent wire.jsonl must be ignored!
	_ = os.WriteFile(filepath.Join(subDir, "wire.jsonl"), []byte(stringsJoinLines(
		`{"type":"turn.prompt","timestamp":"2026-12-06T10:00:00Z","input":[{"type":"text","text":"helper task"}]}`,
		`{"type":"agent.message.appended","timestamp":"2026-12-06T10:00:01Z","message":{"message":{"role":"assistant","content":[{"type":"text","text":"helper done"}]}}}`,
		`{"type":"turn.ended"}`,
	)), 0o600)

	cursors := &CursorState{Sessions: map[string]CursorEntry{}}
	turns, updates, err := CollectKimi(kimiDir, cursors, false)
	if err != nil {
		t.Fatalf("CollectKimi failed: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("got %d turns, want 2: %#v", len(turns), turns)
	}
	if turns[0].SourceIDE != "kimi" || turns[0].SessionID != "s1" || turns[0].Workspace != wsA {
		t.Fatalf("unexpected turn 0: %#v", turns[0])
	}
	if turns[0].AssistantText != "It parses .git/HEAD" {
		t.Fatalf("think block leaked or wrong text: %q", turns[0].AssistantText)
	}
	if turns[0].CreatedAt.UnixMilli() != 1791687268612 {
		t.Fatalf("expected CreatedAt from wire 'time' field = 1791687268612, got %d", turns[0].CreatedAt.UnixMilli())
	}
	if turns[1].TurnSeq != 2 || turns[1].AssistantText != "WSL UNC paths map to //wsl.localhost/" {
		t.Fatalf("unexpected turn 1: %#v", turns[1])
	}

	for k, v := range updates {
		cursors.Sessions[k] = v
	}
	turns2, _, err := CollectKimi(kimiDir, cursors, false)
	if err != nil || len(turns2) != 0 {
		t.Fatalf("expected 0 turns on unchanged wire.jsonl, got %d (%v)", len(turns2), err)
	}
}

func TestCollectDSH(t *testing.T) {
	tmp := t.TempDir()
	dshDir := filepath.Join(tmp, ".dsh")
	sessDir := filepath.Join(dshDir, "storages", "session_projcache", "sessions")
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(tmp, "repo-dsh")

	mainDoc := map[string]any{
		"record": map[string]any{
			"identity": map[string]any{
				"sessionId": "dsh-main-1",
				"cwd":       ws,
			},
			"rows": map[string]any{
				"workingDirectory": map[string]any{"val": ws},
				"subagent":         map[string]any{"val": map[string]any{}},
				"subagentTiming":   map[string]any{"val": map[string]any{"descriptorSeen": false}},
				"titleInput": map[string]any{
					"val": map[string]any{
						"first": map[string]any{"text": "Explain full untruncated architectural design of baton"},
					},
				},
				"timeContext": map[string]any{"val": map[string]any{"lastMessageTime": 1765015500000}},
				"turnOutline": map[string]any{
					"val": map[string]any{
						"turns": []map[string]any{
							{"turn": 1, "seq": 1, "prompt": "Explain full...", "response": "Single binary Go daemon + SQLite WAL."},
							{"turn": 2, "seq": 2, "prompt": "What encryption?", "response": "X25519 + XChaCha20-Poly1305."},
						},
					},
				},
			},
		},
	}
	subDoc := map[string]any{
		"record": map[string]any{
			"identity": map[string]any{"sessionId": "dsh-sub-1", "cwd": ws},
			"rows": map[string]any{
				"workingDirectory": map[string]any{"val": ws},
				"subagent":         map[string]any{"val": map[string]any{"identity": map[string]any{"parent": "dsh-main-1"}}},
				"subagentTiming":   map[string]any{"val": map[string]any{"descriptorSeen": true}},
				"turnOutline": map[string]any{
					"val": map[string]any{
						"turns": []map[string]any{
							{"turn": 1, "seq": 1, "prompt": "sub prompt", "response": "sub response"},
						},
					},
				},
			},
		},
	}

	b1, _ := json.Marshal(mainDoc)
	b2, _ := json.Marshal(subDoc)
	_ = os.WriteFile(filepath.Join(sessDir, "dsh-main-1.json"), b1, 0o600)
	_ = os.WriteFile(filepath.Join(sessDir, "dsh-sub-1.json"), b2, 0o600)

	cursors := &CursorState{Sessions: map[string]CursorEntry{}}
	turns, updates, err := CollectDSH(dshDir, cursors)
	if err != nil {
		t.Fatalf("CollectDSH failed: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("got %d turns, want 2 (subagent excluded): %#v", len(turns), turns)
	}
	if turns[0].UserText != "Explain full untruncated architectural design of baton" {
		t.Fatalf("expected titleInput.first.text on turn 1, got %q", turns[0].UserText)
	}
	if turns[0].Workspace != ws || turns[0].SourceIDE != "dsh" {
		t.Fatalf("unexpected dsh turn 0: %#v", turns[0])
	}

	for k, v := range updates {
		cursors.Sessions[k] = v
	}
	turns2, _, err := CollectDSH(dshDir, cursors)
	if err != nil || len(turns2) != 0 {
		t.Fatalf("expected 0 turns on unchanged cache, got %d (%v)", len(turns2), err)
	}
}

func TestCollectClaudeAndDiscovery(t *testing.T) {
	tmp := t.TempDir()
	claudeDir := filepath.Join(tmp, ".claude-ds")
	projDir := filepath.Join(claudeDir, "projects", "e-baton")
	subDir := filepath.Join(projDir, "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(tmp, "ws-claude")

	mainJSONL := stringsJoinLines(
		`{"type":"attachment","sessionId":"cl-1","attachment":{"type":"environment","snapshot":{"workingDirectory":`+mustJSON(ws)+`}}}`,
		`{"type":"user","isSidechain":false,"sessionId":"cl-1","gitBranch":"feat/ds","timestamp":"2026-12-06T11:00:00Z","message":{"role":"user","content":"Check DeepSeek endpoint config"}}`,
		`{"type":"assistant","isSidechain":false,"sessionId":"cl-1","timestamp":"2026-12-06T11:00:02Z","message":{"role":"assistant","content":[{"type":"thinking","text":"..."},{"type":"text","text":"Reading config now"},{"type":"tool_use","name":"Read"}]}}`,
		`{"type":"user","isSidechain":false,"sessionId":"cl-1","timestamp":"2026-12-06T11:00:03Z","message":{"role":"user","content":[{"type":"tool_result","content":"file body"}]}}`,
		`{"type":"assistant","isSidechain":false,"sessionId":"cl-1","timestamp":"2026-12-06T11:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"ANTHROPIC_BASE_URL points to DeepSeek."}]}}`,
		`{"type":"assistant","isSidechain":false,"isApiErrorMessage":true,"sessionId":"cl-1","timestamp":"2026-12-06T11:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"API Error: 500"}]}}`,
		`{"type":"user","isSidechain":true,"sessionId":"cl-1","timestamp":"2026-12-06T11:00:06Z","message":{"role":"user","content":"sidechain ignore"}}`,
	)
	_ = os.WriteFile(filepath.Join(projDir, "cl-1.jsonl"), []byte(mainJSONL), 0o600)
	_ = os.WriteFile(filepath.Join(subDir, "helper.jsonl"), []byte(`{"type":"user","message":{"role":"user","content":"subagent"}}`), 0o600)

	cursors := &CursorState{Sessions: map[string]CursorEntry{}}
	turns, updates, err := CollectClaude(claudeDir, cursors, true)
	if err != nil {
		t.Fatalf("CollectClaude failed: %v", err)
	}
	if len(turns) != 1 {
		t.Fatalf("got %d turns, want 1: %#v", len(turns), turns)
	}
	if turns[0].SourceIDE != "claude" || turns[0].SessionID != "cl-1" || turns[0].Workspace != ws {
		t.Fatalf("unexpected claude metadata: %#v", turns[0])
	}
	if turns[0].UserText != "Check DeepSeek endpoint config" {
		t.Fatalf("unexpected user text: %q", turns[0].UserText)
	}
	if turns[0].AssistantText != "ANTHROPIC_BASE_URL points to DeepSeek." {
		t.Fatalf("expected final non-tool assistant reply, got %q", turns[0].AssistantText)
	}
	if turns[0].GitBranch != "feat/ds" {
		t.Fatalf("expected fallback gitBranch feat/ds, got %q", turns[0].GitBranch)
	}

	for k, v := range updates {
		cursors.Sessions[k] = v
	}
	turns2, _, _ := CollectClaude(claudeDir, cursors, true)
	if len(turns2) != 0 {
		t.Fatalf("expected 0 turns on 2nd pass, got %d", len(turns2))
	}

	// Verify DefaultSources contains all 7 sources and DisableDefaultHomeDiscovery respects ExtraDirs only.
	var names []string
	for _, s := range DefaultSources() {
		names = append(names, s.Name())
	}
	wantNames := []string{"antigravity", "cursor", "zcode", "minimax", "kimi", "dsh", "claude"}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("DefaultSources = %v, want %v", names, wantNames)
	}

	opts := Options{
		DisableDefaultHomeDiscovery: true,
		ExtraDirs: map[string][]string{
			"claude": {claudeDir, claudeDir, filepath.Join(tmp, "missing")},
		},
	}
	var claudeSrc Source
	for _, s := range DefaultSources() {
		if s.Name() == "claude" {
			claudeSrc = s
		}
	}
	dirs := claudeSrc.DiscoverDirs(opts)
	if len(dirs) != 1 || dirs[0] != claudeDir {
		t.Fatalf("DiscoverDirs(ExtraDirs) = %v, want [%s]", dirs, claudeDir)
	}
}

func stringsJoinLines(lines ...string) string {
	out := ""
	for _, l := range lines {
		out += l + "\n"
	}
	return out
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestDiscoverAllAndCustomClaudeProfiles(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	zcodeDir := filepath.Join(fakeHome, ".zcode")
	claudeGLMProjects := filepath.Join(fakeHome, ".claude-glm", "projects")
	claudeNoise := filepath.Join(fakeHome, ".claude-empty-no-projects")
	if err := os.MkdirAll(zcodeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claudeGLMProjects, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claudeNoise, 0o755); err != nil {
		t.Fatal(err)
	}

	opts := Options{
		ExtraDirs: map[string][]string{
			"dsh": {filepath.Join(fakeHome, "custom-dsh")},
		},
	}
	_ = os.MkdirAll(filepath.Join(fakeHome, "custom-dsh"), 0o755)

	rep := DiscoverAll(opts, func(name string) bool {
		return name != "claude"
	})
	if len(rep.Sources) != 7 {
		t.Fatalf("len(rep.Sources) = %d, want 7", len(rep.Sources))
	}
	if rep.FoundCount < 3 {
		t.Fatalf("FoundCount = %d, want >= 3 (zcode, dsh, claude)", rep.FoundCount)
	}

	byName := make(map[string]DiscoveredSource, len(rep.Sources))
	for _, s := range rep.Sources {
		byName[s.Name] = s
	}
	if !byName["zcode"].Found || !byName["zcode"].Enabled {
		t.Fatalf("unexpected zcode discovery: %+v", byName["zcode"])
	}
	if !byName["dsh"].Found || len(byName["dsh"].ExtraDirs) != 1 {
		t.Fatalf("unexpected dsh discovery: %+v", byName["dsh"])
	}
	cl := byName["claude"]
	wantGLM := filepath.Join(fakeHome, ".claude-glm")
	if !cl.Found || cl.Enabled {
		t.Fatalf("expected claude found=true enabled=false, got %+v", cl)
	}
	if len(cl.Dirs) != 1 || cl.Dirs[0] != wantGLM {
		t.Fatalf("claude dirs = %v, want [%s] (noise dir without projects/ must be excluded)", cl.Dirs, wantGLM)
	}
}
