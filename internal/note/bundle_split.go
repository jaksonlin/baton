package note

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

var reInlineEntryID = regexp.MustCompile(`(?m)^[ \t]*<!--\s*entry-id:\s*[a-zA-Z0-9_-]+\s*-->[ \t]*\r?\n?`)

func stripEntryIDComments(s string) string {
	if !strings.Contains(s, "entry-id:") {
		return s
	}
	return reInlineEntryID.ReplaceAllString(s, "")
}

func writeSplitBundleFiles(vaultDir, label, outPath string, parts []string) ([]string, error) {
	if len(parts) == 0 {
		return nil, nil
	}
	var stemPath, ext string
	if strings.TrimSpace(outPath) == "" {
		stemPath = filepath.Join(vaultDir, "_bundles", fmt.Sprintf("notebooklm-%s", NormalizeSlug(label)))
		ext = ".md"
	} else {
		expanded := ExpandHome(outPath)
		ext = filepath.Ext(expanded)
		if ext == "" {
			ext = ".md"
			stemPath = expanded
		} else {
			stemPath = strings.TrimSuffix(expanded, ext)
		}
	}

	paths := make([]string, len(parts))
	for i, part := range parts {
		p := fmt.Sprintf("%s-part-%02d%s", stemPath, i+1, ext)
		if err := writeFileAtomic(p, []byte(part)); err != nil {
			return nil, err
		}
		paths[i] = p
	}
	return paths, nil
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
