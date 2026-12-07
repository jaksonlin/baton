package note

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVaultDraftApproveMergeAndNotebookLMBundle(t *testing.T) {
	t.Parallel()
	vault := t.TempDir()
	terms := []string{"COMPANY_SECRET_SYS"}

	n1 := DistilledNote{
		Topic:      "Go HTTP Tuning",
		Title:      "Go HTTP 超时与流式传输",
		Summary:    "整理 Go HTTP 服务端与客户端的超时配置经验。",
		EntryTitle: "大包体场景下避免误设 WriteTimeout",
		Date:       "2026-12-03",
		Tags:       []string{"go", "http"},
		Symptoms:   "下载大文件时连接在固定秒数后被中断",
		RootCause:  "http.Server.WriteTimeout 覆盖整个响应写入周期",
		Solution:   "使用 ResponseController 按块刷新并参考 [[topics/go-concurrency|并发超时模式]]",
		Pitfalls:   []string{"避免对流式接口设过短 WriteTimeout"},
	}
	n2 := DistilledNote{
		Topic:      "go-http-tuning",
		Title:      "Go HTTP 超时与流式传输",
		EntryTitle: "小分片重试与指数退避",
		Date:       "2026-12-07",
		Tags:       []string{"retry", "http"},
		Symptoms:   "弱网下大文件拉取偶发超时",
		RootCause:  "单次分片过大且无退避重试",
		Solution:   "缩小分片并启用 gzip + 指数退避重试，禁止保留 COMPANY_SECRET_SYS 内部标识",
		Pitfalls:   []string{"控制单次请求超时上限"},
	}
	unapproved := DistilledNote{
		Topic:      "unapproved-draft-topic",
		Title:      "未审核草稿不应入合集",
		EntryTitle: "待审核测试条目",
		Date:       "2026-12-07",
		Solution:   "此条保持在 _drafts 中",
	}

	d1, err := WriteDraft(vault, n1, []string{"cursor"}, terms)
	if err != nil {
		t.Fatalf("WriteDraft 1: %v", err)
	}
	d2, err := WriteDraft(vault, n2, []string{"antigravity"}, terms)
	if err != nil {
		t.Fatalf("WriteDraft 2: %v", err)
	}
	if _, err := WriteDraft(vault, unapproved, []string{"kimi"}, terms); err != nil {
		t.Fatalf("WriteDraft unapproved: %v", err)
	}

	// Verify custom term was redacted and no leak warning fired.
	d2Raw, _ := os.ReadFile(d2.Path)
	if strings.Contains(string(d2Raw), "COMPANY_SECRET_SYS") {
		t.Fatalf("draft leaked black-listed term:\n%s", string(d2Raw))
	}

	// Approve d1 & d2 into topics/go-http-tuning.md, leaving unapproved in _drafts/.
	res1, err := ApproveDraft(vault, d1.FileName)
	if err != nil || res1.Added != 1 || res1.TopicSlug != "go-http-tuning" {
		t.Fatalf("ApproveDraft 1 failed: %+v err=%v", res1, err)
	}
	res2, err := ApproveDraft(vault, d2.Path)
	if err != nil || res2.Added != 1 {
		t.Fatalf("ApproveDraft 2 failed: %+v err=%v", res2, err)
	}

	// Re-writing same n2 draft and approving again must skip duplicate cleanly.
	d2Dup, err := WriteDraft(vault, n2, []string{"antigravity"}, terms)
	if err != nil {
		t.Fatal(err)
	}
	resDup, err := ApproveDraft(vault, d2Dup.Path)
	if err != nil || resDup.Added != 0 || resDup.Skipped != 1 {
		t.Fatalf("expected idempotent skip=1, got %+v err=%v", resDup, err)
	}

	topicRaw, err := os.ReadFile(res1.TopicPath)
	if err != nil {
		t.Fatal(err)
	}
	fm, body, ok := ParseFrontmatterAndBody(string(topicRaw))
	if !ok || fm.Date != "2026-12-03" || fm.Updated != "2026-12-07" || len(fm.Sources) != 2 {
		t.Fatalf("unexpected merged frontmatter: ok=%v fm=%+v", ok, fm)
	}
	if _, entries := ParseTopicEntries(body, "go-http-tuning"); len(entries) != 2 {
		t.Fatalf("expected 2 merged entries, got %d", len(entries))
	}

	indexRaw, err := os.ReadFile(filepath.Join(vault, "_index.md"))
	if err != nil || !strings.Contains(string(indexRaw), "[[topics/go-http-tuning|Go HTTP 超时与流式传输]]") {
		t.Fatalf("unexpected _index.md: err=%v\n%s", err, string(indexRaw))
	}

	// Weekly bundle for 2026-W49 contains only 2026-12-03 (entry 1), while 2026-W50 contains 2026-12-07 (entry 2).
	w49, err := BuildBundle(vault, BundleOptions{Week: "2026-W49", ExtraRedactTerms: terms})
	if err != nil {
		t.Fatalf("BuildBundle week 49: %v", err)
	}
	if w49.TopicCount != 1 || w49.EntryCount != 1 {
		t.Fatalf("expected 1 entry in 2026-W49, got: %+v", w49)
	}
	w50, err := BuildBundle(vault, BundleOptions{Week: "2026-W50", ExtraRedactTerms: terms})
	if err != nil || w50.EntryCount != 1 {
		t.Fatalf("expected 1 entry in 2026-W50, got %+v err=%v", w50, err)
	}

	// Topic bundle captures both weeks together and strips Obsidian syntax.
	bRes, err := BuildBundle(vault, BundleOptions{Topics: []string{"go-http-tuning"}, ExtraRedactTerms: terms})
	if err != nil {
		t.Fatalf("BuildBundle topic: %v", err)
	}
	if bRes.TopicCount != 1 || bRes.EntryCount != 2 {
		t.Fatalf("unexpected bundle counts: %+v", bRes)
	}
	bRaw, _ := os.ReadFile(bRes.Path)
	bText := string(bRaw)
	if strings.Contains(bText, "[[") || strings.Contains(bText, "entry-id:") {
		t.Fatalf("NotebookLM bundle should strip Obsidian wikilinks and entry-id markers:\n%s", bText)
	}
	if !strings.Contains(bText, "并发超时模式") {
		t.Fatalf("wikilink display alias should be preserved in bundle:\n%s", bText)
	}
	if strings.Contains(bText, "未审核草稿") {
		t.Fatalf("unapproved draft must NEVER appear in bundle:\n%s", bText)
	}
}

func TestScanWarningsDetectsResidualLeaks(t *testing.T) {
	t.Parallel()
	dirty := `Connect to 192.168.10.5 and git.corp.internal from C:\Projects\app, email a@b.com, key AIzaSyAbcdefghijklmnopqrstuvw`
	warns := ScanWarnings(dirty, []string{"SecretProject"})
	if len(warns) < 4 {
		t.Fatalf("expected multiple leak warnings, got %v", warns)
	}
}
