package private

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"baton/internal/domain"
	"baton/internal/redact"
	"baton/internal/rpc"
	"baton/internal/store"
)

// ExportOptions controls NotebookLM-ready Markdown generation.
type ExportOptions struct {
	Scope            string
	Since            string
	IncludeTasks     bool
	ExtraRedactTerms []string
}

var reTaggedBullet = regexp.MustCompile(`^[-*]\s+\*\*\[([a-zA-Z]+)(?:\s*\|\s*([^\]]+))?\]\*\*\s+(.+)$`)

// ExportMarkdown formats local curated memories (or remote memories in read-write mode) into clean,
// sanitized Markdown ready for Google NotebookLM upload and offline review.
func ExportMarkdown(ctx context.Context, localStore *store.Store, backend rpc.Backend, opts ExportOptions) (string, int, error) {
	var sinceTime *time.Time
	if strings.TrimSpace(opts.Since) != "" {
		t, err := parseSince(opts.Since, time.Now().UTC())
		if err != nil {
			return "", 0, err
		}
		sinceTime = &t
	}

	var mems []domain.Memory
	var tasks []domain.Task
	var err error
	if localStore != nil {
		// In readonly-private mode, export strictly from private.db so cloud memories are not re-exported.
		mems, err = localStore.ListMemories(ctx, "active", "", 1000)
		if err != nil {
			return "", 0, err
		}
		if opts.IncludeTasks {
			tasks, err = localStore.ListTasks(ctx, nil, 50)
			if err != nil {
				return "", 0, err
			}
		}
	} else if backend != nil {
		res, err := backend.ListMemories(ctx, rpc.MemoryListRequest{Status: "active", Limit: 1000})
		if err != nil {
			return "", 0, err
		}
		mems = res.Memories
		if opts.IncludeTasks {
			ov, err := backend.Overview(ctx)
			if err != nil {
				return "", 0, err
			}
			tasks = ov.Tasks
		}
	}

	scopeFilter := strings.ToLower(strings.TrimSpace(opts.Scope))
	groups := map[domain.MemoryKind][]domain.Memory{}
	keptCount := 0
	for _, m := range mems {
		if scopeFilter != "" && !strings.HasPrefix(strings.ToLower(m.Scope), scopeFilter) {
			continue
		}
		if sinceTime != nil && m.CreatedAt.Before(*sinceTime) {
			continue
		}
		groups[m.Kind] = append(groups[m.Kind], m)
		keptCount++
	}

	var b strings.Builder
	b.WriteString("# Baton 通用知识沉淀（已脱敏）\n\n")
	fmt.Fprintf(&b, "> 导出时间：%s · 共 %d 条生效记忆", time.Now().Format("2006-01-02 15:04"), keptCount)
	if scopeFilter != "" {
		fmt.Fprintf(&b, " · 作用域：`%s`", opts.Scope)
	}
	b.WriteString("\n\n")

	order := []struct {
		kind  domain.MemoryKind
		title string
	}{
		{domain.MemoryKindDecision, "架构与技术决策 (decision)"},
		{domain.MemoryKindPreference, "工程偏好与规范 (preference)"},
		{domain.MemoryKindPitfall, "踩坑与排错结论 (pitfall)"},
		{domain.MemoryKindFact, "通用技术事实 (fact)"},
		{domain.MemoryKindEnvironment, "环境与工具经验 (environment)"},
	}
	for _, sec := range order {
		items := groups[sec.kind]
		if len(items) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n", sec.title)
		for _, m := range items {
			clean := collapseWhitespace(redact.TextWithTerms(m.Content, opts.ExtraRedactTerms))
			scopeClean := redact.TextWithTerms(m.Scope, opts.ExtraRedactTerms)
			fmt.Fprintf(&b, "- **[%s | %s]** %s\n", m.Kind, scopeClean, clean)
		}
		b.WriteString("\n")
	}

	if opts.IncludeTasks && len(tasks) > 0 {
		b.WriteString("## 本地阶段进展摘要（已脱敏）\n\n")
		for _, t := range tasks {
			if sinceTime != nil && t.UpdatedAt.Before(*sinceTime) {
				continue
			}
			title := collapseWhitespace(redact.TextWithTerms(t.Title, opts.ExtraRedactTerms))
			state := collapseWhitespace(redact.TextWithTerms(t.CurrentState, opts.ExtraRedactTerms))
			fmt.Fprintf(&b, "### %s (`%s`)\n", title, t.Status)
			if state != "" {
				fmt.Fprintf(&b, "- 当前状态：%s\n", state)
			}
			for _, ns := range t.NextSteps {
				stepClean := collapseWhitespace(redact.TextWithTerms(ns, opts.ExtraRedactTerms))
				if stepClean != "" {
					fmt.Fprintf(&b, "- 待办：%s\n", stepClean)
				}
			}
			b.WriteString("\n")
		}
	}

	return b.String(), keptCount, nil
}

// ParseMarkdownMemories parses exported Baton Markdown or generic bullet notes into MemoryRememberRequest items.
func ParseMarkdownMemories(md string, extraRedactTerms []string) []rpc.MemoryRememberRequest {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var out []rpc.MemoryRememberRequest
	inCode := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
			continue
		}
		if inCode || trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ">") {
			continue
		}
		if m := reTaggedBullet.FindStringSubmatch(trimmed); len(m) == 4 {
			kind := normalizeKind(m[1])
			scope := strings.TrimSpace(m[2])
			if scope == "" {
				scope = "global"
			}
			content := strings.TrimSpace(redact.TextWithTerms(m[3], extraRedactTerms))
			if content != "" {
				out = append(out, rpc.MemoryRememberRequest{
					Kind:    string(kind),
					Scope:   scope,
					Content: content,
				})
			}
			continue
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			body := strings.TrimSpace(trimmed[2:])
			body = strings.TrimSpace(redact.TextWithTerms(body, extraRedactTerms))
			if body != "" {
				out = append(out, rpc.MemoryRememberRequest{
					Kind:    string(domain.MemoryKindFact),
					Scope:   "global",
					Content: body,
				})
			}
		}
	}
	return out
}

// ImportMarkdownMemories imports deduplicated Markdown notes via backend.Remember.
func ImportMarkdownMemories(ctx context.Context, backend rpc.Backend, md string, extraRedactTerms []string) (imported, skipped int, err error) {
	if backend == nil {
		return 0, 0, fmt.Errorf("backend is not initialized")
	}
	reqs := ParseMarkdownMemories(md, extraRedactTerms)
	if len(reqs) == 0 {
		return 0, 0, nil
	}

	listQuery := ""
	if firstScope := strings.TrimSpace(reqs[0].Scope); firstScope != "" {
		sameScope := true
		for _, r := range reqs[1:] {
			if !strings.EqualFold(strings.TrimSpace(r.Scope), firstScope) {
				sameScope = false
				break
			}
		}
		if sameScope {
			listQuery = firstScope
		}
	}

	existingRes, err := backend.ListMemories(ctx, rpc.MemoryListRequest{Status: "active", Query: listQuery, Limit: 1000})
	if err != nil {
		return 0, 0, err
	}
	seen := make(map[string]struct{}, len(existingRes.Memories))
	for _, m := range existingRes.Memories {
		seen[memoryKey(string(m.Kind), m.Scope, m.Content)] = struct{}{}
	}

	for _, r := range reqs {
		k := memoryKey(r.Kind, r.Scope, r.Content)
		if _, ok := seen[k]; ok {
			skipped++
			continue
		}
		if _, err := backend.Remember(ctx, r); err != nil {
			return imported, skipped, err
		}
		seen[k] = struct{}{}
		imported++
	}
	return imported, skipped, nil
}

func memoryKey(kind, scope, content string) string {
	return strings.ToLower(strings.TrimSpace(kind)) + "|" +
		strings.ToLower(strings.TrimSpace(scope)) + "|" +
		strings.TrimSpace(content)
}

func normalizeKind(raw string) domain.MemoryKind {
	k := domain.MemoryKind(strings.ToLower(strings.TrimSpace(raw)))
	switch k {
	case domain.MemoryKindDecision, domain.MemoryKindPreference, domain.MemoryKindPitfall,
		domain.MemoryKindFact, domain.MemoryKindEnvironment:
		return k
	default:
		return domain.MemoryKindFact
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
