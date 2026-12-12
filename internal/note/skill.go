package note

import "fmt"

// SaveDraftsFromJSON parses distilled JSON emitted by an interactive IDE agent,
// enforces sanitization & leak scanning via WriteDraft, and optionally auto-approves into topics/.
func SaveDraftsFromJSON(
	vaultDir, rawJSON string,
	sources, extraTerms []string,
	autoApprove bool,
) ([]DraftInfo, []ApproveResult, error) {
	notes, err := ParseDistillJSON(rawJSON)
	if err != nil {
		return nil, nil, err
	}
	if len(sources) == 0 {
		sources = []string{"agent"}
	}
	drafts := make([]DraftInfo, 0, len(notes))
	var approved []ApproveResult
	for _, n := range notes {
		info, wErr := WriteDraft(vaultDir, n, sources, extraTerms)
		if wErr != nil {
			return drafts, approved, fmt.Errorf("write draft %q: %w", n.Topic, wErr)
		}
		drafts = append(drafts, info)
		if autoApprove {
			appRes, aErr := ApproveDraft(vaultDir, info.Path)
			if aErr != nil {
				return drafts, approved, fmt.Errorf("approve draft %q: %w", info.FileName, aErr)
			}
			approved = append(approved, appRes)
		}
	}
	return drafts, approved, nil
}

// SkillTemplate returns the SKILL.md packaged inside baton-note-distill.zip
// for Antigravity, Cursor, Claude Code, and Kimi Code.
func SkillTemplate() string {
	return `---
name: baton-note-distill
description: >-
  Distill local AI coding sessions into de-businessed, Obsidian-ready Markdown topic notes
  and copy-paste-ready NotebookLM summaries using bundled baton-note binaries (zero cloud upload).
  Use when the user asks to summarize recent sessions, organize engineering lessons, or copy notes to NotebookLM.
---

# Baton-Note Local Knowledge Distillation Skill

This skill packages self-contained ` + "`baton-note`" + ` binaries under [scripts/](./scripts/) so it runs on any Windows or macOS machine with **zero Go toolchain** and **zero cloud upload**.
See [references/format.md](./references/format.md) for the exact JSON schema and Frontmatter contract.

## Strict Privacy & Anti-Leak Rules

1. **Zero cloud upload**: ` + "`baton-note`" + ` never connects to any remote server or sync service.
2. **De-business & generalize everything**: Strip company names, customer names, repository/project codenames, database table/column names, internal domains/IPs, internal API path prefixes (e.g. ` + "`/v3/...`" + `), emails, and proprietary business rules. Also avoid transactional single-PR trivia such as file line numbers (` + "`FooPage.tsx(199,33)`" + `), local symbol renames (` + "`setXxx -> updateXxx`" + `), raw session counts, or "build not yet verified" status notes — extract durable engineering principles that remain useful 3–5 years later.
3. **Human review before copy-paste**: Always save drafts via ` + "`save-draft`" + `, show the draft list & any leak warnings to the user, and wait for confirmation before running ` + "`approve --all`" + ` or copying to the clipboard.
4. **Copy-paste friendly delivery (corporate DLP / aTrust safe)**: Never require uploading files to external websites when copying text is preferred — deliver approved general notes via ` + "`bundle --copy`" + ` (with ` + "`--max-chars 15000 --part N`" + ` when long) or the zero-port offline ` + "`board`" + ` HTML page.

## Command Wrapper (Pick by OS)

- **Windows**: ` + "`powershell -NoProfile -ExecutionPolicy Bypass -File ./scripts/run.ps1 <args>`" + `
- **macOS**: ` + "`./scripts/run.sh <args>`" + `

## Workflow

1. **Initialize once if needed & inspect pending turns**:
   - Run ` + "`scan --since 7d`" + ` (if uninitialized, run ` + "`init --vault ~/baton-notes --runner prompt`" + ` first; ask the user for any company project/domain terms to add via ` + "`--redact`" + `).
2. **Export sanitized prompt batches (does NOT advance cursors yet)**:
   ` + "```bash" + `
   <run> distill --runner prompt --since 7d
   ` + "```" + `
3. **Synthesize generalized notes directly**:
   - Read each generated ` + "`<vault>/_drafts/prompt-*.md`" + ` file and reuse existing topic slugs listed inside.
   - Produce strict JSON ` + "`{\"notes\": [...]}`" + ` per [references/format.md](./references/format.md) (skip trivial chatter with ` + "`{\"notes\": []}`" + `).
   - Persist drafts through ` + "`save-draft`" + ` (never hand-write raw drafts, so secondary redaction & ` + "`ScanWarnings`" + ` always run):
   ` + "```bash" + `
   <run> save-draft --source antigravity --file <temp-notes.json>
   ` + "```" + `
   - Remove the temporary JSON file after ` + "`save-draft`" + ` succeeds.
4. **Advance cursors only after all batches are distilled**, then inspect drafts:
   ` + "```bash" + `
   <run> distill --runner prompt --since 7d --advance-cursors
   <run> drafts
   ` + "```" + `
5. **Confirm with the user, approve, and copy-paste into NotebookLM**:
   - After user confirmation, merge into Obsidian topic master docs:
   ` + "```bash" + `
   <run> approve --all
   ` + "```" + `
   - To paste directly into NotebookLM (` + "`添加来源 -> 复制的文本`" + `):
     - Short digest: ` + "`<run> bundle --week current --copy`" + ` (or ` + "`--topic <slug> --copy`" + `).
     - Long digest (>15k chars): ` + "`<run> bundle --week current --max-chars 15000 --part 1 --copy`" + `, then ` + "`--part 2`" + `, etc.
     - Multi-file annual/topic export for NotebookLM upload: ` + "`<run> bundle --all --max-chars 15000 --split-files`" + ` (outputs clean numbered ` + "`-part-XX.md`" + ` files without ` + "`entry-id`" + ` comments).
     - Visual multi-card copy board (zero listening ports): ` + "`<run> board`" + ` and share the path to ` + "`<vault>/_bundles/copy-board.html`" + `.
`
}

// SkillFormatReference returns references/format.md packaged alongside SKILL.md.
func SkillFormatReference() string {
	return `# Baton-Note Draft JSON & Notebook Format Reference

## 1. Input Schema for ` + "`baton-note save-draft`" + `

Pipe JSON on ` + "`stdin`" + ` or pass ` + "`--file path.json`" + `:

` + "```json" + `
{
  "notes": [
    {
      "topic": "lowercase-kebab-case-slug",
      "title": "主题中文总标题",
      "summary": "一句话概括该主题涵盖的通用工程场景",
      "entry_title": "本次具体经验条目标题",
      "date": "2026-12-07",
      "tags": ["go", "http"],
      "symptoms": "通用故障现象或适用场景（禁止包含公司/项目/表名）",
      "root_cause": "底层原理或根因分析",
      "solution": "可复用的通用解法与设计原则",
      "pitfalls": ["避坑要点 1", "避坑要点 2"]
    }
  ]
}
` + "```" + `

## 2. Curated Obsidian Topic Master Document (` + "`topics/<slug>.md`" + `)

- YAML Frontmatter keys: ` + "`title`" + `, ` + "`topic`" + `, ` + "`date`" + `, ` + "`updated`" + `, ` + "`weeks`" + `, ` + "`tags`" + `, ` + "`sources`" + `, ` + "`sanitized: true`" + `.
- Entries are separated by ` + "`<!-- entry-id: <12hex> -->`" + ` + ` + "`## YYYY-MM-DD · <entry_title>`" + ` so repeated ` + "`approve`" + ` runs are strictly idempotent.

## 3. NotebookLM Copy-Paste & Multi-Part Export (` + "`bundle`" + ` & ` + "`board`" + `)

- Reads **only** ` + "`topics/*.md`" + ` (never ` + "`_drafts/`" + `).
- Strips ` + "`[[wikilink|alias]]`" + ` -> ` + "`alias`" + ` and removes all ` + "`<!-- entry-id: ... -->`" + ` comments.
- Keep notes focused on 3–5 year durable engineering principles (avoid single-PR line numbers, symbol renames, or internal URL prefixes).
- Use ` + "`--max-chars 15000 --part N --copy`" + ` to copy clean semantic chunks directly into the OS clipboard, ` + "`--all --max-chars 15000 --split-files`" + ` to write numbered ` + "`-part-XX.md`" + ` files, or ` + "`baton-note board`" + ` to open ` + "`_bundles/copy-board.html`" + ` locally in any browser.

## 4. Quarterly NotebookLM → Personal Baton ` + "`global`" + ` Rules Distillation

Run this prompt inside your NotebookLM notebook to distill 30–50 durable global rules for Baton Web UI import (` + "`导入 Markdown`" + ` / ` + "`baton import`" + `). **Output plain Markdown bullets without ` + "` ``` `" + ` fences**, because Baton's Markdown importer skips fenced code blocks:

> 请基于当前 Notebook 的全部来源，提炼 30～50 条未来 3～5 年依然成立、跨项目可复用的个人工程铁律。只保留架构取舍、状态一致性、数据库/缓存、测试边界、发布与运维可靠性方面的高价值结论，剔除一次性数字、文件名行号与局部符号改名。严格按以下格式逐行输出（每条 ≤ 120 字，不要加 ` + "` ``` `" + ` 代码块围栏）：
> - **[decision | global]** <原则或选型结论>
> - **[pitfall | global]** <常见陷阱及规避做法>
> - **[preference | global]** <个人偏好的工程规范与检查清单>
`
}
