package note

import (
	"encoding/json"
	"fmt"
	"strings"
)

// FormatFrontmatter serializes Obsidian-compatible YAML frontmatter deterministically without third-party YAML deps.
func FormatFrontmatter(fm Frontmatter) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", yamlQuote(fm.Title))
	fmt.Fprintf(&b, "topic: %s\n", yamlQuote(fm.Topic))
	if fm.Date != "" {
		fmt.Fprintf(&b, "date: %s\n", yamlQuote(fm.Date))
	}
	if fm.Updated != "" {
		fmt.Fprintf(&b, "updated: %s\n", yamlQuote(fm.Updated))
	}
	fmt.Fprintf(&b, "weeks: %s\n", yamlStringList(fm.Weeks))
	fmt.Fprintf(&b, "tags: %s\n", yamlStringList(fm.Tags))
	fmt.Fprintf(&b, "sources: %s\n", yamlStringList(fm.Sources))
	fmt.Fprintf(&b, "sanitized: %t\n", fm.Sanitized)
	if fm.Status != "" {
		fmt.Fprintf(&b, "status: %s\n", yamlQuote(fm.Status))
	}
	if fm.Status != "" || len(fm.Warnings) > 0 {
		fmt.Fprintf(&b, "warnings: %s\n", yamlStringList(fm.Warnings))
	}
	b.WriteString("---\n")
	return b.String()
}

// ParseFrontmatterAndBody extracts YAML frontmatter (supporting inline arrays, quoted strings, and "-" list items)
// plus the remaining Markdown body.
func ParseFrontmatterAndBody(raw string) (Frontmatter, string, bool) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(norm, "---\n") {
		return Frontmatter{}, norm, false
	}
	rest := norm[4:]
	endIdx := strings.Index(rest, "\n---\n")
	bodyOffset := 5
	if endIdx < 0 {
		if strings.HasSuffix(rest, "\n---") {
			endIdx = len(rest) - 4
			bodyOffset = 4
		} else {
			return Frontmatter{}, norm, false
		}
	}

	header := rest[:endIdx]
	body := strings.TrimLeft(rest[endIdx+bodyOffset:], "\n")

	var fm Frontmatter
	currentListKey := ""
	for _, line := range strings.Split(header, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "- ") && currentListKey != "" {
			item := unquoteYAML(strings.TrimSpace(trimmed[2:]))
			if item != "" {
				appendFMList(&fm, currentListKey, item)
			}
			continue
		}

		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			currentListKey = ""
			continue
		}
		key := strings.ToLower(strings.TrimSpace(trimmed[:colon]))
		val := strings.TrimSpace(trimmed[colon+1:])
		if val == "" {
			currentListKey = key
			continue
		}
		currentListKey = ""

		switch key {
		case "title":
			fm.Title = unquoteYAML(val)
		case "topic":
			fm.Topic = unquoteYAML(val)
		case "date":
			fm.Date = unquoteYAML(val)
		case "updated":
			fm.Updated = unquoteYAML(val)
		case "status":
			fm.Status = unquoteYAML(val)
		case "sanitized":
			fm.Sanitized = strings.EqualFold(unquoteYAML(val), "true")
		case "weeks":
			fm.Weeks = parseInlineYAMLList(val)
		case "tags":
			fm.Tags = parseInlineYAMLList(val)
		case "sources":
			fm.Sources = parseInlineYAMLList(val)
		case "warnings":
			fm.Warnings = parseInlineYAMLList(val)
		}
	}
	return fm, body, true
}

// ParseTopicEntries splits a draft or topic document body into its intro header and dated entry sections.
func ParseTopicEntries(body, slug string) (headerIntro string, entries []EntrySection) {
	norm := strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if norm == "" {
		return "", nil
	}
	lines := strings.Split(norm, "\n")

	type rawMarker struct {
		startLine int
		id        string
		date      string
	}
	var markers []rawMarker
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if m := reEntryID.FindStringSubmatch(trimmed); len(m) == 2 {
			dateStr := ""
			if i+1 < len(lines) {
				if dm := reDatedH2.FindStringSubmatch(strings.TrimSpace(lines[i+1])); len(dm) >= 2 {
					dateStr = dm[1]
				}
			}
			markers = append(markers, rawMarker{startLine: i, id: m[1], date: dateStr})
			continue
		}
		if dm := reDatedH2.FindStringSubmatch(trimmed); len(dm) >= 2 {
			// Skip if immediately preceded by <!-- entry-id: ... -->
			if i > 0 && reEntryID.MatchString(strings.TrimSpace(lines[i-1])) {
				continue
			}
			markers = append(markers, rawMarker{startLine: i, id: "", date: dm[1]})
		}
	}

	if len(markers) == 0 {
		return norm, nil
	}

	headerIntro = strings.TrimSpace(strings.Join(lines[:markers[0].startLine], "\n"))
	for i, mk := range markers {
		end := len(lines)
		if i+1 < len(markers) {
			end = markers[i+1].startLine
		}
		rawSec := strings.TrimSpace(strings.Join(lines[mk.startLine:end], "\n"))
		id := mk.id
		if id == "" {
			id = shortSHA256(slug+"|"+rawSec, 12)
			rawSec = fmt.Sprintf("<!-- entry-id: %s -->\n%s", id, rawSec)
		}
		entries = append(entries, EntrySection{
			ID:   id,
			Date: mk.date,
			Raw:  rawSec,
		})
	}
	return headerIntro, entries
}

func appendFMList(fm *Frontmatter, key, val string) {
	switch key {
	case "weeks":
		fm.Weeks = append(fm.Weeks, val)
	case "tags":
		fm.Tags = append(fm.Tags, val)
	case "sources":
		fm.Sources = append(fm.Sources, val)
	case "warnings":
		fm.Warnings = append(fm.Warnings, val)
	}
}

func parseInlineYAMLList(val string) []string {
	val = strings.TrimSpace(val)
	if !strings.HasPrefix(val, "[") || !strings.HasSuffix(val, "]") {
		if single := unquoteYAML(val); single != "" {
			return []string{single}
		}
		return nil
	}
	var jsonArr []string
	if err := json.Unmarshal([]byte(val), &jsonArr); err == nil {
		return jsonArr
	}
	inner := strings.TrimSpace(val[1 : len(val)-1])
	if inner == "" {
		return nil
	}
	parts := strings.Split(inner, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if item := unquoteYAML(strings.TrimSpace(p)); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func yamlQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func yamlStringList(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(items)
	return string(b)
}

func unquoteYAML(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		var s string
		if err := json.Unmarshal([]byte(val), &s); err == nil {
			return s
		}
		return val[1 : len(val)-1]
	}
	if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
		return strings.ReplaceAll(val[1:len(val)-1], "''", "'")
	}
	return val
}
