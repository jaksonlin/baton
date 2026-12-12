package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"baton/internal/note"
)

func TestHelperCLIRunnerProcess(t *testing.T) {
	if os.Getenv("GO_WANT_BATON_NOTE_CLI_RUNNER") != "1" {
		return
	}
	inputPath := os.Getenv("BATON_NOTE_INPUT_FILE")
	raw, err := os.ReadFile(inputPath)
	if err != nil || !strings.Contains(string(raw), note.DistillSentinel) {
		fmt.Fprintln(os.Stderr, "missing input prompt")
		os.Exit(2)
	}
	fmt.Println(`{"notes":[{"topic":"sqlite-fts5","title":"SQLite FTS5 中文检索调优","summary":"trigram 与短词回退模式","entry_title":"三字以下短词回退 LIKE 检索","date":"2026-12-07","tags":["sqlite","fts5"],"symptoms":"两字中文关键词在 trigram 索引下查不到","root_cause":"FTS5 trigram 分词要求至少 3 个连续字符","solution":"小于 3 字符词条自动回退到 LIKE 模糊匹配并保留过滤条件","pitfalls":["注意对 LIKE 通配符与 MATCH 引号转义"]}]}`)
	os.Exit(0)
}

func TestBatonNoteEndToEndCLI(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "state", "config.toml")
	vaultDir := filepath.Join(tmp, "vault")
	agDir := filepath.Join(tmp, "ag")

	// Seed one synthetic Antigravity session.
	convPath := filepath.Join(agDir, "brain", "conv-cli-e2e", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(convPath), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(convPath, []byte(strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-07T02:00:00Z","content":"<USER_REQUEST>\nWhy does FTS5 trigram miss 2-char queries in INTERNAL_ONLY_APP?\n</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-07T02:00:10Z","content":"Trigram requires >=3 chars; fallback to LIKE for short terms."}`,
	}, "\n")+"\n"), 0o644)

	runCLI := func(args ...string) (string, string, int) {
		var out, errBuf bytes.Buffer
		code := run(context.Background(), args, nil, &out, &errBuf)
		return out.String(), errBuf.String(), code
	}

	// 1. init (must anchor StateDir to tmp/state, never ~/.baton-note)
	if out, errOut, code := runCLI("init", "--config", cfgPath, "--vault", vaultDir, "--runner", "custom", "--redact", "INTERNAL_ONLY_APP"); code != 0 {
		t.Fatalf("init failed code=%d out=%s err=%s", code, out, errOut)
	}

	// Point config directly at isolated test dir & self-reexec custom runner.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := note.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StateDir != filepath.Join(tmp, "state") {
		t.Fatalf("expected isolated StateDir %q, got %q", filepath.Join(tmp, "state"), cfg.StateDir)
	}
	cfg.DisableDefaultHomeDiscovery = true
	cfg.ExtraDirs = map[string][]string{"antigravity": {agDir}}
	cfg.RunnerBin = exe
	cfg.RunnerArgs = []string{"-test.run=^TestHelperCLIRunnerProcess$"}
	if err := note.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	// 2. doctor + scan (read-only)
	if out, errOut, code := runCLI("doctor", "--config", cfgPath); code != 0 || !strings.Contains(out, "antigravity") {
		t.Fatalf("doctor failed code=%d out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := runCLI("scan", "--config", cfgPath); code != 0 || !strings.Contains(out, "1 轮新增对话") {
		t.Fatalf("scan failed code=%d out=%s err=%s", code, out, errOut)
	}

	// 3. distill --runner prompt must export prompt file without advancing cursors
	if out, errOut, code := runCLI("distill", "--config", cfgPath, "--runner", "prompt"); code != 0 || !strings.Contains(out, "prompt-") {
		t.Fatalf("distill prompt failed code=%d out=%s err=%s", code, out, errOut)
	}

	// 4. distill with custom runner -> _drafts + commits cursors
	t.Setenv("GO_WANT_BATON_NOTE_CLI_RUNNER", "1")
	if out, errOut, code := runCLI("distill", "--config", cfgPath); code != 0 || !strings.Contains(out, "新增草稿 1 篇") {
		t.Fatalf("distill custom failed code=%d out=%s err=%s", code, out, errOut)
	}

	// 5. scan again -> 0 pending turns
	if out, _, code := runCLI("scan", "--config", cfgPath); code != 0 || !strings.Contains(out, "0 轮新增对话") {
		t.Fatalf("scan after distill expected 0 turns, got code=%d out=%s", code, out)
	}

	// 6. drafts -> approve --all -> topics -> bundle -> skill
	if out, _, code := runCLI("drafts", "--config", cfgPath); code != 0 || !strings.Contains(out, "sqlite-fts5") {
		t.Fatalf("drafts failed code=%d out=%s", code, out)
	}
	if out, errOut, code := runCLI("approve", "--config", cfgPath, "--all"); code != 0 || !strings.Contains(out, "已合入主题 [sqlite-fts5]") {
		t.Fatalf("approve failed code=%d out=%s err=%s", code, out, errOut)
	}
	if out, _, code := runCLI("topics", "--config", cfgPath); code != 0 || !strings.Contains(out, "sqlite-fts5") {
		t.Fatalf("topics failed code=%d out=%s", code, out)
	}
	if out, errOut, code := runCLI("bundle", "--config", cfgPath, "--week", "2026-W50"); code != 0 || !strings.Contains(out, "收录 1 个主题 / 1 条经验") {
		t.Fatalf("bundle week failed code=%d out=%s err=%s", code, out, errOut)
	}
	bundlePath := filepath.Join(vaultDir, "_bundles", "notebooklm-2026-w50.md")
	bData, err := os.ReadFile(bundlePath)
	if err != nil || !strings.Contains(string(bData), "三字以下短词回退 LIKE 检索") {
		t.Fatalf("bundle file mismatch err=%v data=%s", err, string(bData))
	}

	skillPath := filepath.Join(tmp, "skills", "SKILL.md")
	refPath := filepath.Join(tmp, "skills", "references", "format.md")
	if _, errOut, code := runCLI("skill", "--out", skillPath, "--ref-out", refPath); code != 0 {
		t.Fatalf("skill failed code=%d err=%s", code, errOut)
	}
	if sData, err := os.ReadFile(skillPath); err != nil || !strings.Contains(string(sData), "save-draft") {
		t.Fatalf("unexpected SKILL.md: err=%v", err)
	}
	if rData, err := os.ReadFile(refPath); err != nil || !strings.Contains(string(rData), "save-draft") {
		t.Fatalf("unexpected format.md: err=%v", err)
	}

	// 7. save-draft (via stdin), approve, bundle (--max-chars --part --stdout --no-file), and board
	jsonPayload := `{"notes":[{"topic":"paste-test","title":"复制粘贴与分段测试","summary":"测试剪贴板分段导出","entry_title":"按主题边界安全分段","date":"2026-12-07","tags":["cli"],"symptoms":"超长正文无法一次粘贴","root_cause":"网页输入框长度受限","solution":"按主题边界分段并保留上下文说明，屏蔽 INTERNAL_ONLY_APP 名称","pitfalls":["避免在句子中间截断"]}]}`
	var sdOut, sdErr bytes.Buffer
	if code := run(context.Background(), []string{"save-draft", "--config", cfgPath, "--source", "cursor"}, strings.NewReader(jsonPayload), &sdOut, &sdErr); code != 0 || !strings.Contains(sdOut.String(), "paste-test") {
		t.Fatalf("save-draft failed code=%d out=%s err=%s", code, sdOut.String(), sdErr.String())
	}
	if _, errOut, code := runCLI("approve", "--config", cfgPath, "--all"); code != 0 {
		t.Fatalf("approve after save-draft failed code=%d err=%s", code, errOut)
	}
	if out, errOut, code := runCLI("bundle", "--config", cfgPath, "--week", "2026-W50", "--max-chars", "280", "--part", "1", "--stdout", "--no-file"); code != 0 || !strings.Contains(out, "[分段 1/") || !strings.Contains(errOut, "分段: 第 1/") {
		t.Fatalf("bundle stdout/part failed code=%d out=%s err=%s", code, out, errOut)
	}
	if out, errOut, code := runCLI("board", "--config", cfgPath, "--week", "2026-W50", "--max-chars", "280"); code != 0 || !strings.Contains(out, "copy-board.html") {
		t.Fatalf("board failed code=%d out=%s err=%s", code, out, errOut)
	}
	boardBytes, err := os.ReadFile(filepath.Join(vaultDir, "_bundles", "copy-board.html"))
	if err != nil || strings.Contains(string(boardBytes), "INTERNAL_ONLY_APP") || !strings.Contains(string(boardBytes), "复制粘贴与分段测试") {
		t.Fatalf("unexpected copy-board.html err=%v", err)
	}

	if out, errOut, code := runCLI("bundle", "--config", cfgPath, "--all", "--max-chars", "280", "--split-files"); code != 0 || !strings.Contains(out, "-part-01.md") || !strings.Contains(out, "-part-02.md") {
		t.Fatalf("bundle split-files failed code=%d out=%s err=%s", code, out, errOut)
	}
	partBytes, err := os.ReadFile(filepath.Join(vaultDir, "_bundles", "notebooklm-all-part-01.md"))
	if err != nil || strings.Contains(string(partBytes), "entry-id:") {
		t.Fatalf("unexpected split bundle part-01 err=%v", err)
	}
}
