package note

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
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
	SplitFiles       bool
	NoFile           bool
	ExtraRedactTerms []string
}

// BundleResult summarizes a generated NotebookLM Markdown bundle file.
type BundleResult struct {
	Path       string
	PartPaths  []string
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

	rendered := stripEntryIDComments(SanitizeForDistill(b.String(), opts.ExtraRedactTerms))
	warnings := ScanWarnings(rendered, opts.ExtraRedactTerms)
	maxChars := opts.MaxChars
	if opts.SplitFiles && maxChars <= 0 {
		maxChars = 15000
	}
	parts := SplitMarkdownParts(rendered, maxChars)

	outPath := ""
	var partPaths []string
	if !opts.NoFile {
		if opts.SplitFiles {
			partPaths, err = writeSplitBundleFiles(vaultDir, label, opts.OutPath, parts)
			if err != nil {
				return BundleResult{}, err
			}
			if len(partPaths) > 0 {
				outPath = partPaths[0]
			}
		} else {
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
	}

	return BundleResult{
		Path:       outPath,
		PartPaths:  partPaths,
		Label:      label,
		TopicCount: len(matched),
		EntryCount: totalEntries,
		Bytes:      len(rendered),
		Content:    rendered,
		Parts:      parts,
		Warnings:   warnings,
	}, nil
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
