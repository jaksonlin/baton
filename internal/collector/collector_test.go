package collector

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestCollectAntigravityRealFormatAndIncremental(t *testing.T) {
	t.Parallel()
	agDir := t.TempDir()
	wsDir := filepath.Join(t.TempDir(), "baton-repo")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wsURI := (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(wsDir)}).String()

	// Create real conversation_summaries.db with main session + subagent session.
	db, err := sql.Open("sqlite", filepath.Join(agDir, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		workspace_uris TEXT NOT NULL DEFAULT '',
		parent_conversation_id TEXT NOT NULL DEFAULT ''
	);`)
	if err != nil {
		t.Fatal(err)
	}
	urisJSON, _ := json.Marshal([]string{wsURI})
	_, err = db.Exec(`INSERT INTO conversation_summaries VALUES ('conv-main', ?, ''), ('conv-sub', ?, 'conv-main')`,
		string(urisJSON), string(urisJSON))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	writeLog := func(convID string, lines []string) string {
		p := filepath.Join(agDir, "brain", convID, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	mainPath := writeLog("conv-main", []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:10:44Z","content":"<USER_REQUEST>\n实现 M1 加密信道\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nlocal\n</ADDITIONAL_METADATA>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:10:46Z","tool_calls":[{"name":"read_file"}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-06T03:10:47Z","content":"huge file dump should be dropped"}`,
		`{"step_index":3,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"DONE","created_at":"2026-12-06T03:10:48Z","error":"transient"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:10:50Z","content":"先问你一个问题：是否使用 XChaCha20？","tool_calls":[{"name":"ask_question"}]}`,
		`{"step_index":5,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:11:00Z","content":"<USER_REQUEST>\n是的\n</USER_REQUEST>"}`,
		`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:11:05Z","content":"进展中...","tool_calls":[{"name":"write_file"}]}`,
		`{"step_index":7,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:11:10Z","content":"已完成 X25519 + XChaCha20-Poly1305 加密信道。"}`,
	})
	writeLog("conv-sub", []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:10:44Z","content":"<USER_REQUEST>\nsubagent task\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:10:45Z","content":"subagent done"}`,
	})

	cursors := &CursorState{Sessions: map[string]CursorEntry{}}
	turns, updates, err := CollectAntigravity(agDir, cursors)
	if err != nil {
		t.Fatalf("CollectAntigravity: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("expected 2 turns from conv-main (excluding subagent & noise), got %d: %+v", len(turns), turns)
	}
	if turns[0].TurnSeq != 1 || turns[0].UserText != "实现 M1 加密信道" || !strings.Contains(turns[0].AssistantText, "XChaCha20") {
		t.Fatalf("unexpected turn 1: %+v", turns[0])
	}
	if turns[1].TurnSeq != 2 || turns[1].UserText != "是的" || turns[1].AssistantText != "已完成 X25519 + XChaCha20-Poly1305 加密信道。" {
		t.Fatalf("unexpected turn 2: %+v", turns[1])
	}
	if turns[0].Workspace != wsDir {
		t.Fatalf("expected workspace %q, got %q", wsDir, turns[0].Workspace)
	}

	for k, v := range updates {
		cursors.Sessions[k] = v
	}

	// Second pass with no changes produces 0 turns.
	turns2, _, err := CollectAntigravity(agDir, cursors)
	if err != nil || len(turns2) != 0 {
		t.Fatalf("expected 0 turns on unchanged file, got %d (err=%v)", len(turns2), err)
	}

	// Append turn 3 and verify incremental pickup.
	f, err := os.OpenFile(mainPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"step_index":8,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-06T03:12:00Z","content":"<USER_REQUEST>\n加上单元测试\n</USER_REQUEST>"}` + "\n")
	_, _ = f.WriteString(`{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-06T03:12:10Z","content":"单元测试全部通过。"}` + "\n")
	_ = f.Close()

	turns3, _, err := CollectAntigravity(agDir, cursors)
	if err != nil || len(turns3) != 1 || turns3[0].TurnSeq != 3 || turns3[0].UserText != "加上单元测试" {
		t.Fatalf("expected incremental turn 3, got %+v (err=%v)", turns3, err)
	}
}

func TestCollectCursorRealFormatAndWorkspaceMapping(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projDir := filepath.Join(root, "projects")
	wsStoreDir := filepath.Join(root, "workspaceStorage")
	localRepo := filepath.Join(root, "e", "workspace", "omni-base")
	if err := os.MkdirAll(localRepo, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write workspaceStorage/<hash>/workspace.json mapping slug back to hyphenated directory path.
	wsMetaDir := filepath.Join(wsStoreDir, "abc123")
	if err := os.MkdirAll(wsMetaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	folderURI := (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(localRepo)}).String()
	wsBytes, _ := json.Marshal(map[string]string{"folder": folderURI})
	if err := os.WriteFile(filepath.Join(wsMetaDir, "workspace.json"), wsBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	slug := normalizeCursorSlug(localRepo)
	sessID := "72fbcb93-2494-4437-9941-4b0b8b594b6a"
	sessDir := filepath.Join(projDir, slug, "agent-transcripts", sessID)
	if err := os.MkdirAll(filepath.Join(sessDir, "subagents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sessDir, "compaction"), 0o755); err != nil {
		t.Fatal(err)
	}

	mainJSONL := strings.Join([]string{
		`{"role":"user","message":{"content":[{"type":"text","text":"<timestamp>Sunday, Nov 8, 2026</timestamp>\n<user_query>\n检查 SQLite FTS5 trigram 分词\n</user_query>"}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"text","text":"先读一下 schema.sql。"},{"type":"tool_use","name":"Read","input":{"path":"schema.sql"}}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"tool_use","name":"Grep","input":{"pattern":"trigram"}}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"text","text":"已确认 trigram 对小于 3 字符词需走 LIKE 降级。"}]}}`,
		`{"type":"turn_ended","status":"success"}`,
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n太好了，提交前跑一遍单测\n</user_query>"}]}}`,
		`{"role":"assistant","message":{"content":[{"type":"text","text":"go test ./... 全部通过。"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(sessDir, sessID+".jsonl"), []byte(mainJSONL), 0o644); err != nil {
		t.Fatal(err)
	}
	// Subagent & compaction files MUST be ignored.
	_ = os.WriteFile(filepath.Join(sessDir, "subagents", "sub-1.jsonl"), []byte(`{"role":"user","message":{"content":[{"type":"text","text":"sub"}]}}`+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(sessDir, "compaction", "INDEX.md"), []byte("# compaction\n"), 0o644)

	cursors := &CursorState{Sessions: map[string]CursorEntry{}}
	turns, updates, err := CollectCursor(projDir, wsStoreDir, cursors, true)
	if err != nil {
		t.Fatalf("CollectCursor: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("expected 2 Cursor turns, got %d: %+v", len(turns), turns)
	}
	if turns[0].Workspace != localRepo {
		t.Fatalf("expected mapped workspace %q, got %q", localRepo, turns[0].Workspace)
	}
	if turns[0].UserText != "检查 SQLite FTS5 trigram 分词" || turns[0].AssistantText != "已确认 trigram 对小于 3 字符词需走 LIKE 降级。" {
		t.Fatalf("unexpected turn 1: %+v", turns[0])
	}
	if turns[1].TurnSeq != 2 || turns[1].AssistantText != "go test ./... 全部通过。" {
		t.Fatalf("unexpected trailing turn 2: %+v", turns[1])
	}

	// Verify atomic CursorState persistence roundtrip.
	for k, v := range updates {
		cursors.Sessions[k] = v
	}
	curPath := filepath.Join(root, "cursors.json")
	if err := SaveCursors(curPath, cursors); err != nil {
		t.Fatalf("SaveCursors: %v", err)
	}
	reloaded, err := LoadCursors(curPath)
	if err != nil {
		t.Fatalf("LoadCursors: %v", err)
	}
	turns2, _, err := CollectCursor(projDir, wsStoreDir, reloaded, true)
	if err != nil || len(turns2) != 0 {
		t.Fatalf("expected 0 turns after persisted cursor, got %d (err=%v)", len(turns2), err)
	}
}
