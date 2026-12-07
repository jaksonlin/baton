package note

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	reISOWeek  = regexp.MustCompile(`(?i)^(\d{4})-W(\d{1,2})$`)
	reWikiLink = regexp.MustCompile(`\[\[([^\]|]+)\|([^\]]+)\]\]|\[\[([^\]]+)\]\]`)
)

// BundleOptions controls NotebookLM single-file Markdown bundling from curated topics/.
type BundleOptions struct {
	Week             string
	Topics           []string
	Since            *time.Time
	All              bool
	OutPath          string
	MaxChars         int
	NoFile           bool
	ExtraRedactTerms []string
}

// BundleResult summarizes a generated NotebookLM Markdown bundle file.
type BundleResult struct {
	Path       string
	Label      string
	TopicCount int
	EntryCount int
	Bytes      int
	Content    string
	Parts      []string
	Warnings   []string
}

// BuildBundle reads ONLY curated <vault>/topics/*.md files (never _drafts/), filters entries
// by week/topic/since/all, strips Obsidian wikilinks & HTML IDs, re-applies sanitization,
// and writes a self-contained Markdown source file ready for Google NotebookLM upload.
func BuildBundle(vaultDir string, opts BundleOptions) (BundleResult, error) {
	targetWeek, err := resolveTargetWeek(opts.Week, time.Now())
	if err != nil {
		return BundleResult{}, err
	}
	topicFilter := normalizeTopicFilter(opts.Topics)
	hasSince := opts.Since != nil && !opts.Since.IsZero()
	if targetWeek == "" && len(topicFilter) == 0 && !hasSince && !opts.All {
		return BundleResult{}, fmt.Errorf("请指定至少一种打包范围：--week current|last|YYYY-Www、--topic <slug>、--since <日期> 或 --all")
	}

	topicsDir := filepath.Join(vaultDir, "topics")
	files, err := filepath.Glob(filepath.Join(topicsDir, "*.md"))
	if err != nil {
		return BundleResult{}, err
	}
	sort.Strings(files)

	type bundledTopic struct {
		slug    string
		title   string
		summary string
		entries []string
	}
	var matched []bundledTopic
	totalEntries := 0

	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fm, body, _ := ParseFrontmatterAndBody(string(raw))
		slug := NormalizeSlug(firstNonEmpty(fm.Topic, strings.TrimSuffix(filepath.Base(p), ".md")))
		if len(topicFilter) > 0 {
			if _, ok := topicFilter[slug]; !ok {
				continue
			}
		}

		intro, entries := ParseTopicEntries(body, slug)
		var kept []string
		for _, e := range entries {
			eDate := firstNonEmpty(e.Date, fm.Updated, fm.Date)
			if targetWeek != "" && ISOWeekString(eDate) != targetWeek {
				continue
			}
			if hasSince && !dateAtOrAfter(eDate, *opts.Since) {
				continue
			}
			cleanEntry := stripForNotebookLM(e.Raw)
			if cleanEntry != "" {
				kept = append(kept, cleanEntry)
			}
		}
		if len(kept) == 0 {
			continue
		}

		matched = append(matched, bundledTopic{
			slug:    slug,
			title:   firstNonEmpty(fm.Title, slug),
			summary: extractSummaryLine(intro),
			entries: kept,
		})
		totalEntries += len(kept)
	}

	label := buildBundleLabel(targetWeek, topicFilter, opts.Since, opts.All)
	var b strings.Builder
	fmt.Fprintf(&b, "# 个人工程经验合集（%s）\n\n", label)
	fmt.Fprintf(&b, "> 打包时间：%s · 收录主题：%d 个 · 经验条目：%d 条 · 已完成去业务化与本地脱敏\n\n",
		time.Now().Format("2006-01-02 15:04"), len(matched), totalEntries)

	if len(matched) == 0 {
		b.WriteString("当前筛选条件下暂无已审核入库的工程经验。\n")
	} else {
		for _, tp := range matched {
			fmt.Fprintf(&b, "## %s (`%s`)\n\n", tp.title, tp.slug)
			if tp.summary != "" {
				fmt.Fprintf(&b, "> %s\n\n", stripForNotebookLM(tp.summary))
			}
			for _, ent := range tp.entries {
				b.WriteString(ent + "\n\n")
			}
		}
	}

	rendered := SanitizeForDistill(b.String(), opts.ExtraRedactTerms)
	warnings := ScanWarnings(rendered, opts.ExtraRedactTerms)
	parts := SplitMarkdownParts(rendered, opts.MaxChars)

	outPath := ""
	if !opts.NoFile {
		outPath = strings.TrimSpace(opts.OutPath)
		if outPath == "" {
			outPath = filepath.Join(vaultDir, "_bundles", fmt.Sprintf("notebooklm-%s.md", NormalizeSlug(label)))
		} else {
			outPath = ExpandHome(outPath)
		}
		if err := writeFileAtomic(outPath, []byte(rendered)); err != nil {
			return BundleResult{}, err
		}
	}

	return BundleResult{
		Path:       outPath,
		Label:      label,
		TopicCount: len(matched),
		EntryCount: totalEntries,
		Bytes:      len(rendered),
		Content:    rendered,
		Parts:      parts,
		Warnings:   warnings,
	}, nil
}

// SplitMarkdownParts splits rendered Markdown on section/paragraph boundaries so each chunk
// stays within maxChars runes for comfortable web copy-paste into NotebookLM.
func SplitMarkdownParts(content string, maxChars int) []string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if trimmed == "" {
		return []string{""}
	}
	if maxChars <= 0 || utf8.RuneCountInString(trimmed) <= maxChars {
		return []string{trimmed}
	}

	budget := maxChars
	if budget > 160 {
		budget -= 56
	}

	blocks := splitHeadingBlocks(trimmed, budget)
	var rawChunks []string
	var cur strings.Builder
	curRunes := 0
	flush := func() {
		if cur.Len() > 0 {
			rawChunks = append(rawChunks, strings.TrimSpace(cur.String()))
			cur.Reset()
			curRunes = 0
		}
	}

	for _, blk := range blocks {
		blkRunes := utf8.RuneCountInString(blk)
		if curRunes > 0 && curRunes+2+blkRunes > budget {
			flush()
		}
		if cur.Len() > 0 {
			cur.WriteString("\n\n")
			curRunes += 2
		}
		cur.WriteString(blk)
		curRunes += blkRunes
	}
	flush()

	if len(rawChunks) <= 1 {
		return rawChunks
	}
	parts := make([]string, len(rawChunks))
	for i, chunk := range rawChunks {
		parts[i] = fmt.Sprintf("> [分段 %d/%d · 可直接粘贴至 NotebookLM「复制的文本」]\n\n%s", i+1, len(rawChunks), chunk)
	}
	return parts
}

func splitHeadingBlocks(text string, budget int) []string {
	lines := strings.Split(text, "\n")
	var sections []string
	var buf []string
	flush := func() {
		if len(buf) == 0 {
			return
		}
		sec := strings.TrimSpace(strings.Join(buf, "\n"))
		buf = buf[:0]
		if sec == "" {
			return
		}
		if utf8.RuneCountInString(sec) <= budget {
			sections = append(sections, sec)
			return
		}
		sections = append(sections, splitParagraphBlocks(sec, budget)...)
	}
	for _, line := range lines {
		if (strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ")) && len(buf) > 0 {
			flush()
		}
		buf = append(buf, line)
	}
	flush()
	return sections
}

func splitParagraphBlocks(sec string, budget int) []string {
	paras := strings.Split(sec, "\n\n")
	var out []string
	for _, p := range paras {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if utf8.RuneCountInString(p) <= budget {
			out = append(out, p)
			continue
		}
		// Fallback to line-level packing if a single paragraph exceeds budget.
		var lbuf strings.Builder
		lRunes := 0
		for _, ln := range strings.Split(p, "\n") {
			lr := utf8.RuneCountInString(ln)
			if lRunes > 0 && lRunes+1+lr > budget {
				out = append(out, strings.TrimSpace(lbuf.String()))
				lbuf.Reset()
				lRunes = 0
			}
			if lbuf.Len() > 0 {
				lbuf.WriteByte('\n')
				lRunes++
			}
			lbuf.WriteString(ln)
			lRunes += lr
		}
		if lbuf.Len() > 0 {
			out = append(out, strings.TrimSpace(lbuf.String()))
		}
	}
	return out
}

func resolveTargetWeek(raw string, now time.Time) (string, error) {
	w := strings.TrimSpace(raw)
	if w == "" {
		return "", nil
	}
	switch strings.ToLower(w) {
	case "current", "this":
		y, wk := now.ISOWeek()
		return fmt.Sprintf("%04d-W%02d", y, wk), nil
	case "last", "prev", "previous":
		y, wk := now.AddDate(0, 0, -7).ISOWeek()
		return fmt.Sprintf("%04d-W%02d", y, wk), nil
	}
	m := reISOWeek.FindStringSubmatch(w)
	if len(m) != 3 {
		return "", fmt.Errorf("invalid --week %q (expected current, last, or YYYY-Www)", raw)
	}
	var y, wk int
	_, _ = fmt.Sscanf(m[1]+" "+m[2], "%d %d", &y, &wk)
	if wk < 1 || wk > 53 {
		return "", fmt.Errorf("invalid ISO week number in %q", raw)
	}
	return fmt.Sprintf("%04d-W%02d", y, wk), nil
}

func normalizeTopicFilter(topics []string) map[string]struct{} {
	if len(topics) == 0 {
		return nil
	}
	out := make(map[string]struct{})
	for _, t := range topics {
		for _, part := range strings.Split(t, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out[NormalizeSlug(part)] = struct{}{}
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func dateAtOrAfter(dateStr string, since time.Time) bool {
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(dateStr), time.Local)
	if err != nil {
		return false
	}
	sinceDay := time.Date(since.Local().Year(), since.Local().Month(), since.Local().Day(), 0, 0, 0, 0, time.Local)
	return !t.Before(sinceDay)
}

func stripForNotebookLM(raw string) string {
	var kept []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if reEntryID.MatchString(trimmed) {
			continue
		}
		if strings.HasPrefix(trimmed, "## ") {
			line = "#" + trimmed
		}
		line = reWikiLink.ReplaceAllStringFunc(line, func(m string) string {
			sub := reWikiLink.FindStringSubmatch(m)
			if len(sub) == 4 {
				if sub[2] != "" {
					return sub[2]
				}
				return sub[3]
			}
			return m
		})
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func extractSummaryLine(intro string) string {
	for _, line := range strings.Split(strings.ReplaceAll(intro, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, ">") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
		}
	}
	return ""
}

func buildBundleLabel(week string, topics map[string]struct{}, since *time.Time, all bool) string {
	var parts []string
	if week != "" {
		parts = append(parts, week)
	}
	if len(topics) > 0 {
		slugs := make([]string, 0, len(topics))
		for s := range topics {
			slugs = append(slugs, s)
		}
		sort.Strings(slugs)
		parts = append(parts, strings.Join(slugs, "-"))
	}
	if since != nil && !since.IsZero() {
		parts = append(parts, "since-"+since.Local().Format("2006-01-02"))
	}
	if all && len(parts) == 0 {
		parts = append(parts, "all")
	}
	return strings.Join(parts, "_")
}
