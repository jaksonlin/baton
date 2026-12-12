package note

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSplitMarkdownPartsSemanticBoundaries(t *testing.T) {
	t.Parallel()
	doc := strings.Join([]string{
		"# 合集标题",
		"",
		"## 主题 A",
		"",
		"### 2026-12-07 · 条目一",
		strings.Repeat("经验正文一。", 25),
		"",
		"## 主题 B",
		"",
		"### 2026-12-07 · 条目二",
		strings.Repeat("经验正文二。", 25),
	}, "\n")

	parts := SplitMarkdownParts(doc, 220)
	if len(parts) < 2 {
		t.Fatalf("expected >= 2 semantic chunks, got %d", len(parts))
	}
	for i, p := range parts {
		if rc := utf8.RuneCountInString(p); rc > 220 {
			t.Fatalf("part %d exceeded maxChars 220: got %d runes\n%s", i+1, rc, p)
		}
		if !strings.Contains(p, "[分段 ") {
			t.Fatalf("part %d missing segment header:\n%s", i+1, p)
		}
	}

	single := SplitMarkdownParts(doc, 5000)
	if len(single) != 1 || strings.Contains(single[0], "[分段 ") {
		t.Fatalf("expected unsplit single chunk without banner, got len=%d", len(single))
	}
}

func TestSaveDraftsFromJSONAndBuildCopyBoard(t *testing.T) {
	t.Parallel()
	vault := t.TempDir()
	terms := []string{"CORP_CANARY_XYZ"}

	kimiLikeJSON := strings.Join([]string{
		"• 已提炼：",
		"• ```json",
		`• {"notes":[`,
		`  {"topic":"go-cli-packaging","title":"Go 单二进制分发与剪贴板","summary":"跨平台静态工具实践","entry_title":"避免 </script> 破坏内嵌 HTML JSON","date":"2026-12-07","tags":["go","html"],"symptoms":"HTML 中内嵌 JSON 若包含 </script> 会提前闭合脚本标签","root_cause":"HTML 解析器优先识别 </script> 结束标签","solution":"序列化 JSON 后把 </ 转义为 <\\/ 并避免访问 CORP_CANARY_XYZ","pitfalls":["不要在 file:// 下依赖后端 API"]},`,
		`  {"topic":"sqlite-wal","title":"SQLite 离线并发读写","summary":"WAL 与连接控制","entry_title":"限制单写者连接避免 SQLITE_BUSY","date":"2026-12-07","tags":["sqlite"],"symptoms":"并发写报错","root_cause":"多连接竞争写锁","solution":"设置 SetMaxOpenConns(1) 与 busy_timeout","pitfalls":["备份前做 checkpoint"]}`,
		`]}`,
		"• ```",
		"To resume this session: kimi -r session_xyz",
	}, "\n")

	drafts, approved, err := SaveDraftsFromJSON(vault, kimiLikeJSON, []string{"kimi"}, terms, true)
	if err != nil {
		t.Fatalf("SaveDraftsFromJSON: %v", err)
	}
	if len(drafts) != 2 || len(approved) != 2 {
		t.Fatalf("expected 2 auto-approved notes, got drafts=%d approved=%d", len(drafts), len(approved))
	}

	// Add one unapproved draft as well to confirm the Drafts tab renders it separately.
	_, _, err = SaveDraftsFromJSON(vault, `{"notes":[{"topic":"pending-check","title":"待审草稿条目","entry_title":"保留在草稿箱","date":"2026-12-07","solution":"验证 192.168.1.10 已脱敏"}]}`, []string{"cursor"}, terms, false)
	if err != nil {
		t.Fatalf("SaveDraftsFromJSON pending: %v", err)
	}

	boardRes, err := BuildCopyBoard(vault, BoardOptions{
		Week:             "2026-W50",
		MaxChars:         350,
		ExtraRedactTerms: terms,
	})
	if err != nil {
		t.Fatalf("BuildCopyBoard: %v", err)
	}
	if boardRes.TopicCount != 2 || boardRes.DraftCount != 1 || boardRes.WeekParts < 2 {
		t.Fatalf("unexpected board summary: %+v", boardRes)
	}

	htmlBytes, err := os.ReadFile(boardRes.Path)
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlBytes)
	if strings.Contains(html, "CORP_CANARY_XYZ") {
		t.Fatalf("copy-board leaked canary term")
	}
	// Embedded JSON must escape </script> (Go json.Marshal uses \u003c/script>) so raw </script> only appears at real closing script tags.
	if strings.Count(html, "</script>") != 2 {
		t.Fatalf("expected exactly 2 real </script> tags, got %d", strings.Count(html, "</script>"))
	}
	if !strings.Contains(html, `\u003c/script\u003e`) && !strings.Contains(html, `<\/script>`) {
		t.Fatalf("expected escaped script close tag inside embedded board JSON")
	}

	splitRes, err := BuildBundle(vault, BundleOptions{
		All:              true,
		MaxChars:         350,
		SplitFiles:       true,
		ExtraRedactTerms: terms,
	})
	if err != nil {
		t.Fatalf("BuildBundle splitFiles: %v", err)
	}
	if len(splitRes.PartPaths) < 2 {
		t.Fatalf("expected >= 2 split part files, got %v", splitRes.PartPaths)
	}
	for _, pp := range splitRes.PartPaths {
		rawPart, rErr := os.ReadFile(pp)
		if rErr != nil {
			t.Fatalf("read split part %q: %v", pp, rErr)
		}
		if strings.Contains(string(rawPart), "entry-id:") {
			t.Fatalf("split part %q leaked entry-id comment", pp)
		}
	}

	prompt := BuildDistillPrompt(DistillRequest{
		Batch: SessionBatch{SourceIDE: "cursor", Turns: []SessionTurn{{TurnSeq: 1, UserText: "u", AssistantText: "a"}}},
	})
	if !strings.Contains(prompt, "FooPage.tsx(199,33)") || !strings.Contains(prompt, "/v3/...") {
		t.Fatalf("BuildDistillPrompt missing tightened anti-trivia constraints")
	}
}
