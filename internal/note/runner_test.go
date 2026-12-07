package note

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHelperCustomRunnerProcess(t *testing.T) {
	if os.Getenv("GO_WANT_BATON_NOTE_RUNNER") != "1" {
		return
	}
	inputPath := os.Getenv("BATON_NOTE_INPUT_FILE")
	raw, err := os.ReadFile(inputPath)
	if err != nil || !strings.Contains(string(raw), DistillSentinel) {
		fmt.Fprintln(os.Stderr, "missing input.md or sentinel")
		os.Exit(3)
	}
	fmt.Println(`• ` + "```json")
	fmt.Println(`{"notes":[{"topic":"go-concurrency","title":"Go 并发控制经验","summary":"通用 Go 并发超时管理","entry_title":"使用 context 控制下游调用超时","date":"2026-12-07","tags":["go","context"],"symptoms":"上游超时但子调用仍阻塞","root_cause":"未使用 WithTimeout 传递取消信号","solution":"统一传递带超时的 context 并监听 Done()","pitfalls":["避免泄漏 cancel 函数"]}]}`)
	fmt.Println("```")
	fmt.Println("To resume this session: mock-cli -r session_123")
	os.Exit(0)
}

func TestParseDistillJSONVariants(t *testing.T) {
	t.Parallel()

	rawKimi := strings.Join([]string{
		"• 我先读取了 input.md。",
		"• ```json",
		`• {"notes":[{"topic":"sqlite-wal","title":"SQLite WAL 实践","summary":"并发读写与打包","entry_title":"避免 WAL 锁竞争","date":"2026-12-07","tags":["sqlite"],"symptoms":"出现 SQLITE_BUSY","root_cause":"多连接并发写","solution":"限制单写者连接池并开启 busy_timeout","pitfalls":["记得清理 wal"]}]}` ,
		"• ```",
		"To resume this session: kimi -r session_abc",
	}, "\n")
	notes, err := ParseDistillJSON(rawKimi)
	if err != nil || len(notes) != 1 || notes[0].Topic != "sqlite-wal" {
		t.Fatalf("ParseDistillJSON kimi failed: notes=%+v err=%v", notes, err)
	}

	emptyNotes, err := ParseDistillJSON(`{"notes": []}`)
	if err != nil || len(emptyNotes) != 0 {
		t.Fatalf("expected empty notes slice without error, got %+v err=%v", emptyNotes, err)
	}

	dup := "{\"notes\":[]}\nSome text\n{\"notes\":[{\"topic\":\"go-http\",\"title\":\"Go HTTP\",\"entry_title\":\"Bounded body\",\"solution\":\"Use LimitReader\"}]}"
	dupNotes, err := ParseDistillJSON(dup)
	if err != nil || len(dupNotes) != 1 || dupNotes[0].Topic != "go-http" {
		t.Fatalf("expected last valid JSON block, got %+v err=%v", dupNotes, err)
	}

	if _, err := ParseDistillJSON("no json here"); err == nil {
		t.Fatal("expected error when no JSON present")
	}
}

func TestOpenAIRunner(t *testing.T) {
	t.Setenv("TEST_BATON_NOTE_OAI_KEY", "test-secret-key")
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), DistillSentinel) {
			t.Errorf("prompt missing sentinel: %s", string(body))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{
					"content": `{"notes":[{"topic":"http-client","title":"HTTP 客户端最佳实践","summary":"超时与重试","entry_title":"显式设置 HTTP Client Timeout","date":"2026-12-07","tags":["http"],"symptoms":"默认 client 无超时","root_cause":"http.DefaultClient Timeout 为 0","solution":"为每个服务构造带显式 Timeout 的 http.Client","pitfalls":["防止重试放大雪崩"]}]}`,
				}},
			},
		})
	}))
	defer srv.Close()

	cfg := Config{
		Runner:          "openai",
		Model:           "qwen-local",
		OpenAIBaseURL:   srv.URL,
		OpenAIAPIKeyEnv: "TEST_BATON_NOTE_OAI_KEY",
		TimeoutSeconds:  10,
	}
	cfg.ApplyDefaults()

	r, err := SelectRunner(cfg, "")
	if err != nil {
		t.Fatalf("SelectRunner: %v", err)
	}
	res, err := r.Distill(context.Background(), DistillRequest{
		Batch: SessionBatch{
			BatchIndex: 1,
			SourceIDE:  "cursor",
			MaxTime:    time.Now(),
			Turns:      []SessionTurn{{TurnSeq: 1, UserText: "timeout issue", AssistantText: "set client.Timeout"}},
		},
	})
	if err != nil || len(res.Notes) != 1 || res.Notes[0].Topic != "http-client" {
		t.Fatalf("openai Distill failed: res=%+v err=%v", res, err)
	}
	if gotAuth != "Bearer test-secret-key" {
		t.Fatalf("expected Bearer auth header, got %q", gotAuth)
	}
}

func TestCustomAndPromptRunners(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GO_WANT_BATON_NOTE_RUNNER", "1")

	vaultDir := t.TempDir()
	cfg := Config{
		VaultDir:       vaultDir,
		StateDir:       t.TempDir(),
		Runner:         "custom",
		RunnerBin:      exe,
		RunnerArgs:     []string{"-test.run=^TestHelperCustomRunnerProcess$"},
		TimeoutSeconds: 20,
	}
	cfg.ApplyDefaults()

	cr, err := SelectRunner(cfg, "custom")
	if err != nil {
		t.Fatalf("SelectRunner custom: %v", err)
	}
	req := DistillRequest{
		Batch: SessionBatch{
			BatchIndex: 1,
			SourceIDE:  "kimi",
			Workspace:  "<home>/repo",
			Turns:      []SessionTurn{{TurnSeq: 1, UserText: "goroutine leak", AssistantText: "pass context"}},
		},
	}
	cRes, err := cr.Distill(context.Background(), req)
	if err != nil || len(cRes.Notes) != 1 || cRes.Notes[0].Topic != "go-concurrency" {
		t.Fatalf("custom Distill failed: res=%+v err=%v", cRes, err)
	}

	pr, err := SelectRunner(cfg, "prompt")
	if err != nil {
		t.Fatalf("SelectRunner prompt: %v", err)
	}
	pRes, err := pr.Distill(context.Background(), req)
	if err != nil || pRes.PromptFile == "" {
		t.Fatalf("prompt Distill failed: res=%+v err=%v", pRes, err)
	}
	data, err := os.ReadFile(pRes.PromptFile)
	if err != nil || !strings.HasPrefix(string(data), DistillSentinel) {
		t.Fatalf("prompt file invalid: err=%v data=%q", err, string(data))
	}
}
