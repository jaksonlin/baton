package note

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func formatEntrySection(
	entryID, dateStr, entryTitle string,
	tags, srcs []string,
	symptoms, rootCause, solution string,
	pitfalls []string,
	extraTerms []string,
) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- entry-id: %s -->\n", entryID)
	fmt.Fprintf(&b, "## %s · %s\n", dateStr, entryTitle)
	var meta []string
	if len(tags) > 0 {
		quoted := make([]string, len(tags))
		for i, t := range tags {
			quoted[i] = "`" + t + "`"
		}
		meta = append(meta, "**标签**："+strings.Join(quoted, " "))
	}
	if len(srcs) > 0 {
		quoted := make([]string, len(srcs))
		for i, s := range srcs {
			quoted[i] = "`" + s + "`"
		}
		meta = append(meta, "**来源**："+strings.Join(quoted, " "))
	}
	if len(meta) > 0 {
		b.WriteString("- " + strings.Join(meta, " · ") + "\n")
	}
	if symptoms != "" {
		b.WriteString("- **适用场景 / 症状**：" + indentMultiline(symptoms) + "\n")
	}
	if rootCause != "" {
		b.WriteString("- **根因 / 原理**：" + indentMultiline(rootCause) + "\n")
	}
	if solution != "" {
		b.WriteString("- **通用解法**：" + indentMultiline(solution) + "\n")
	}
	if len(pitfalls) > 0 {
		var cleanPitfalls []string
		for _, p := range pitfalls {
			cp := cleanInline(SanitizeForDistill(p, extraTerms))
			if cp != "" {
				cleanPitfalls = append(cleanPitfalls, cp)
			}
		}
		if len(cleanPitfalls) > 0 {
			b.WriteString("- **避坑清单**：\n")
			for _, cp := range cleanPitfalls {
				b.WriteString("  - " + cp + "\n")
			}
		}
	}
	return b.String()
}

func indentMultiline(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	if !strings.Contains(s, "\n") {
		return s
	}
	lines := strings.Split(s, "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = "  " + lines[i]
	}
	return strings.Join(lines, "\n")
}

func normalizeDateStr(raw string) string {
	raw = strings.TrimSpace(raw)
	if _, err := time.Parse("2006-01-02", raw); err == nil {
		return raw
	}
	return time.Now().Format("2006-01-02")
}

func normalizeTags(tags []string, extraTerms []string) []string {
	var clean []string
	for _, t := range tags {
		s := strings.ToLower(cleanInline(SanitizeForDistill(t, extraTerms)))
		if s != "" && !strings.Contains(s, "[redacted") {
			clean = append(clean, s)
		}
	}
	return dedupSortedLower(clean)
}

func dedupSortedLower(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	var out []string
	for _, item := range in {
		v := strings.ToLower(strings.TrimSpace(item))
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func dedupSortedExact(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	var out []string
	for _, item := range in {
		v := strings.TrimSpace(item)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func mergeFrontmatter(existing, draft Frontmatter, slug string, entries []EntrySection) Frontmatter {
	dateMin := minDate(existing.Date, draft.Date)
	dateMax := maxDate(existing.Updated, draft.Updated, draft.Date)
	var weeks []string
	weeks = append(weeks, existing.Weeks...)
	weeks = append(weeks, draft.Weeks...)
	for _, e := range entries {
		if e.Date != "" {
			weeks = append(weeks, ISOWeekString(e.Date))
		}
	}
	var tags []string
	tags = append(tags, existing.Tags...)
	tags = append(tags, draft.Tags...)
	var srcs []string
	srcs = append(srcs, existing.Sources...)
	srcs = append(srcs, draft.Sources...)

	return Frontmatter{
		Title:     firstNonEmpty(existing.Title, draft.Title, slug),
		Topic:     slug,
		Date:      firstNonEmpty(dateMin, normalizeDateStr("")),
		Updated:   firstNonEmpty(dateMax, normalizeDateStr("")),
		Weeks:     dedupSortedExact(weeks),
		Tags:      dedupSortedLower(tags),
		Sources:   dedupSortedLower(srcs),
		Sanitized: true,
	}
}

func minDate(vals ...string) string {
	best := ""
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if !reDateOnly.MatchString(v) {
			continue
		}
		if best == "" || v < best {
			best = v
		}
	}
	return best
}

func maxDate(vals ...string) string {
	best := ""
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if !reDateOnly.MatchString(v) {
			continue
		}
		if v > best {
			best = v
		}
	}
	return best
}

func cleanInline(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func escapePipe(s string) string {
	return strings.ReplaceAll(s, "|", `\|`)
}

func shortSHA256(s string, hexChars int) string {
	sum := sha256.Sum256([]byte(s))
	enc := hex.EncodeToString(sum[:])
	if hexChars > 0 && hexChars < len(enc) {
		return enc[:hexChars]
	}
	return enc
}

func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".baton-note-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	_ = os.Chmod(tmpName, 0o644)
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
