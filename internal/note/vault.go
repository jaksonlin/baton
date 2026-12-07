package note

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	reEntryID = regexp.MustCompile(`^<!--\s*entry-id:\s*([a-zA-Z0-9_-]+)\s*-->$`)
	reDatedH2 = regexp.MustCompile(`^##\s+(\d{4}-\d{2}-\d{2})\s*(?:·|-|:)?\s*(.*)$`)
	reNonSlug = regexp.MustCompile(`[^a-z0-9]+`)
)

// Frontmatter stores Obsidian-compatible YAML metadata for topic master documents and drafts.
type Frontmatter struct {
	Title     string
	Topic     string
	Date      string
	Updated   string
	Weeks     []string
	Tags      []string
	Sources   []string
	Sanitized bool
	Status    string
	Warnings  []string
}

// DraftInfo summarizes a pending draft file in <vault>/_drafts/.
type DraftInfo struct {
	Path     string
	FileName string
	Topic    string
	Title    string
	Date     string
	Warnings []string
	EntryID  string
}

// ApproveResult reports one approved draft merged into a master topic document.
type ApproveResult struct {
	DraftPath string
	TopicPath string
	TopicSlug string
	Added     int
	Skipped   int
}

// EntrySection represents one immutable dated experience block inside a topic or draft Markdown file.
type EntrySection struct {
	ID   string
	Date string
	Raw  string
}

// NormalizeSlug maps arbitrary topic names into safe lowercase ASCII kebab-case slugs.
func NormalizeSlug(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "general-engineering"
	}
	lower := strings.ToLower(trimmed)
	slug := strings.Trim(reNonSlug.ReplaceAllString(lower, "-"), "-")
	if slug == "" {
		return "topic-" + shortSHA256(trimmed, 6)
	}
	return slug
}

// ISOWeekString converts YYYY-MM-DD to ISO week "YYYY-Www" (falling back to current week if unparseable).
func ISOWeekString(dateStr string) string {
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(dateStr), time.Local)
	if err != nil {
		t = time.Now()
	}
	y, w := t.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

// ListExistingTopics reads frontmatter and entry counts from <vault>/topics/*.md.
func ListExistingTopics(vaultDir string) ([]TopicMeta, error) {
	topicsDir := filepath.Join(vaultDir, "topics")
	files, err := filepath.Glob(filepath.Join(topicsDir, "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	out := make([]TopicMeta, 0, len(files))
	for _, p := range files {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fm, body, _ := ParseFrontmatterAndBody(string(raw))
		slug := strings.TrimSuffix(filepath.Base(p), ".md")
		if fm.Topic != "" {
			slug = NormalizeSlug(fm.Topic)
		}
		_, entries := ParseTopicEntries(body, slug)
		out = append(out, TopicMeta{
			Slug:       slug,
			Title:      firstNonEmpty(fm.Title, slug),
			Updated:    firstNonEmpty(fm.Updated, fm.Date),
			EntryCount: len(entries),
			Tags:       fm.Tags,
			Weeks:      fm.Weeks,
			FilePath:   p,
		})
	}
	return out, nil
}

// WriteDraft sanitizes note, checks residual leak warnings, and writes a review draft into <vault>/_drafts/.
func WriteDraft(vaultDir string, note DistilledNote, sources []string, extraTerms []string) (DraftInfo, error) {
	slug := NormalizeSlug(firstNonEmpty(note.Topic, note.Title, note.EntryTitle))
	dateStr := normalizeDateStr(note.Date)
	title := cleanInline(SanitizeForDistill(firstNonEmpty(note.Title, slug), extraTerms))
	summary := cleanInline(SanitizeForDistill(note.Summary, extraTerms))
	entryTitle := cleanInline(SanitizeForDistill(firstNonEmpty(note.EntryTitle, title), extraTerms))
	symptoms := SanitizeForDistill(strings.TrimSpace(note.Symptoms), extraTerms)
	rootCause := SanitizeForDistill(strings.TrimSpace(note.RootCause), extraTerms)
	solution := SanitizeForDistill(strings.TrimSpace(note.Solution), extraTerms)

	tags := normalizeTags(note.Tags, extraTerms)
	srcs := dedupSortedLower(sources)
	week := ISOWeekString(dateStr)

	entryID := shortSHA256(slug+"|"+entryTitle+"|"+solution, 12)
	entryBlock := formatEntrySection(entryID, dateStr, entryTitle, tags, srcs, symptoms, rootCause, solution, note.Pitfalls, extraTerms)

	warnings := ScanWarnings(title+"\n"+summary+"\n"+entryBlock, extraTerms)
	fm := Frontmatter{
		Title:     title,
		Topic:     slug,
		Date:      dateStr,
		Updated:   dateStr,
		Weeks:     []string{week},
		Tags:      tags,
		Sources:   srcs,
		Sanitized: true,
		Status:    "draft",
		Warnings:  warnings,
	}

	var doc strings.Builder
	doc.WriteString(FormatFrontmatter(fm))
	doc.WriteString("\n# " + title + "\n\n")
	if summary != "" {
		doc.WriteString("> **主题摘要**：" + summary + "\n\n")
	}
	doc.WriteString(entryBlock)

	draftsDir := filepath.Join(vaultDir, "_drafts")
	if err := os.MkdirAll(draftsDir, 0o755); err != nil {
		return DraftInfo{}, err
	}
	fileName := fmt.Sprintf("%s-%s-%s.md", dateStr, entryID[:6], slug)
	outPath := filepath.Join(draftsDir, fileName)
	if err := writeFileAtomic(outPath, []byte(doc.String())); err != nil {
		return DraftInfo{}, err
	}
	return DraftInfo{
		Path:     outPath,
		FileName: fileName,
		Topic:    slug,
		Title:    title,
		Date:     dateStr,
		Warnings: warnings,
		EntryID:  entryID,
	}, nil
}

// ListDrafts lists pending review drafts in <vault>/_drafts/ (excluding prompt-*.md helper inputs).
func ListDrafts(vaultDir string) ([]DraftInfo, []string, error) {
	draftsDir := filepath.Join(vaultDir, "_drafts")
	files, err := filepath.Glob(filepath.Join(draftsDir, "*.md"))
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(files)

	var drafts []DraftInfo
	var promptFiles []string
	for _, p := range files {
		base := filepath.Base(p)
		if strings.HasPrefix(base, "prompt-") {
			promptFiles = append(promptFiles, p)
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fm, body, _ := ParseFrontmatterAndBody(string(raw))
		slug := NormalizeSlug(firstNonEmpty(fm.Topic, strings.TrimSuffix(base, ".md")))
		_, entries := ParseTopicEntries(body, slug)
		entryID := ""
		if len(entries) > 0 {
			entryID = entries[0].ID
		}
		drafts = append(drafts, DraftInfo{
			Path:     p,
			FileName: base,
			Topic:    slug,
			Title:    firstNonEmpty(fm.Title, slug),
			Date:     firstNonEmpty(fm.Updated, fm.Date),
			Warnings: fm.Warnings,
			EntryID:  entryID,
		})
	}
	return drafts, promptFiles, nil
}

// ApproveDraft merges one draft file into <vault>/topics/<topic>.md, removes the draft, and rebuilds _index.md.
func ApproveDraft(vaultDir, draftPathOrName string) (ApproveResult, error) {
	path := ResolveDraftPath(vaultDir, draftPathOrName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return ApproveResult{}, err
	}
	dfm, dBody, hasFM := ParseFrontmatterAndBody(string(raw))
	if !hasFM {
		return ApproveResult{}, fmt.Errorf("draft %q missing YAML frontmatter", path)
	}
	slug := NormalizeSlug(firstNonEmpty(dfm.Topic, strings.TrimSuffix(filepath.Base(path), ".md")))
	dHeader, dEntries := ParseTopicEntries(dBody, slug)
	if len(dEntries) == 0 {
		return ApproveResult{}, fmt.Errorf("draft %q contains no note entries", path)
	}

	topicsDir := filepath.Join(vaultDir, "topics")
	if err := os.MkdirAll(topicsDir, 0o755); err != nil {
		return ApproveResult{}, err
	}
	topicPath := filepath.Join(topicsDir, slug+".md")

	var existingFM Frontmatter
	var existingIntro string
	var existingEntries []EntrySection
	if curRaw, err := os.ReadFile(topicPath); err == nil {
		efm, eBody, _ := ParseFrontmatterAndBody(string(curRaw))
		existingFM = efm
		existingIntro, existingEntries = ParseTopicEntries(eBody, slug)
	} else if !errors.Is(err, os.ErrNotExist) {
		return ApproveResult{}, err
	}

	seenIDs := make(map[string]struct{}, len(existingEntries))
	for _, e := range existingEntries {
		seenIDs[e.ID] = struct{}{}
	}

	mergedEntries := append([]EntrySection(nil), existingEntries...)
	added, skipped := 0, 0
	for _, de := range dEntries {
		if _, dup := seenIDs[de.ID]; dup {
			skipped++
			continue
		}
		seenIDs[de.ID] = struct{}{}
		mergedEntries = append(mergedEntries, de)
		added++
	}

	intro := strings.TrimSpace(existingIntro)
	if intro == "" {
		intro = strings.TrimSpace(dHeader)
	}
	if intro == "" {
		intro = "# " + firstNonEmpty(existingFM.Title, dfm.Title, slug)
	}

	mergedFM := mergeFrontmatter(existingFM, dfm, slug, mergedEntries)
	var out strings.Builder
	out.WriteString(FormatFrontmatter(mergedFM))
	out.WriteString("\n" + intro + "\n")
	for _, e := range mergedEntries {
		out.WriteString("\n" + strings.TrimSpace(e.Raw) + "\n")
	}

	if err := writeFileAtomic(topicPath, []byte(out.String())); err != nil {
		return ApproveResult{}, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ApproveResult{}, err
	}
	if err := RebuildIndex(vaultDir); err != nil {
		return ApproveResult{}, err
	}
	return ApproveResult{
		DraftPath: path,
		TopicPath: topicPath,
		TopicSlug: slug,
		Added:     added,
		Skipped:   skipped,
	}, nil
}

// ApproveAll approves every pending draft in <vault>/_drafts/ (excluding prompt-*.md material files).
func ApproveAll(vaultDir string) ([]ApproveResult, error) {
	drafts, _, err := ListDrafts(vaultDir)
	if err != nil {
		return nil, err
	}
	var results []ApproveResult
	for _, d := range drafts {
		res, err := ApproveDraft(vaultDir, d.Path)
		if err != nil {
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

// RebuildIndex regenerates Obsidian MOC <vault>/_index.md from curated documents in topics/.
func RebuildIndex(vaultDir string) error {
	topics, err := ListExistingTopics(vaultDir)
	if err != nil {
		return err
	}
	sort.SliceStable(topics, func(i, j int) bool {
		if topics[i].Updated != topics[j].Updated {
			return topics[i].Updated > topics[j].Updated
		}
		return topics[i].Slug < topics[j].Slug
	})

	var b strings.Builder
	b.WriteString("# Baton-Note 工程经验主题索引\n\n")
	fmt.Fprintf(&b, "> 更新时间：%s · 共 %d 个主题（均已本地脱敏、去业务化整理）\n\n", time.Now().Format("2006-01-02 15:04"), len(topics))
	if len(topics) == 0 {
		b.WriteString("暂无已审核入库的主题文档。运行 `baton-note distill` 与 `baton-note approve --all` 即可生成。\n")
	} else {
		b.WriteString("| 主题 | 条目数 | 最近更新 | 标签 | 周次 |\n")
		b.WriteString("| --- | ---: | --- | --- | --- |\n")
		for _, tp := range topics {
			tags := strings.Join(tp.Tags, ", ")
			if tags == "" {
				tags = "-"
			}
			weeks := strings.Join(tp.Weeks, ", ")
			if weeks == "" {
				weeks = "-"
			}
			fmt.Fprintf(&b, "| [[topics/%s|%s]] | %d | %s | %s | %s |\n",
				tp.Slug, escapePipe(tp.Title), tp.EntryCount, firstNonEmpty(tp.Updated, "-"), escapePipe(tags), escapePipe(weeks))
		}
	}
	return writeFileAtomic(filepath.Join(vaultDir, "_index.md"), []byte(b.String()))
}

// ResolveDraftPath resolves either a literal file path or a filename relative to <vault>/_drafts/.
func ResolveDraftPath(vaultDir, nameOrPath string) string {
	nameOrPath = ExpandHome(nameOrPath)
	if _, err := os.Stat(nameOrPath); err == nil {
		return nameOrPath
	}
	return filepath.Join(vaultDir, "_drafts", filepath.Base(nameOrPath))
}
