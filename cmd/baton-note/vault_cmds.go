package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"baton/internal/note"
)

func runSaveDraft(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("save-draft", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	fileFlag := fs.String("file", "", "Read JSON notes payload from file instead of stdin")
	autoApproveFlag := fs.Bool("auto-approve", false, "Directly merge notes into topics/ instead of staging in _drafts/")
	var sourceFlags multiFlag
	fs.Var(&sourceFlags, "source", "Source IDE name(s), comma-separated or repeated (default: agent)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}

	var rawBytes []byte
	if p := strings.TrimSpace(*fileFlag); p != "" {
		rawBytes, err = os.ReadFile(note.ExpandHome(p))
		if err != nil {
			return fmt.Errorf("read %q: %w", p, err)
		}
	} else if stdin != nil {
		rawBytes, err = io.ReadAll(io.LimitReader(stdin, 4<<20))
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
	} else {
		return fmt.Errorf("请通过 --file 或 stdin 传入 JSON 内容")
	}

	autoApprove := *autoApproveFlag || cfg.AutoApprove
	drafts, approved, err := note.SaveDraftsFromJSON(cfg.VaultDir, string(rawBytes), sourceFlags, cfg.RedactTerms, autoApprove)
	if err != nil {
		return err
	}
	if len(drafts) == 0 {
		fmt.Fprintln(stdout, "JSON 中不包含可保存的经验条目 (notes 为空)，已跳过。")
		return nil
	}
	for i, d := range drafts {
		warn := ""
		if len(d.Warnings) > 0 {
			warn = " [警告: " + strings.Join(d.Warnings, ", ") + "]"
		}
		if autoApprove && i < len(approved) {
			fmt.Fprintf(stdout, "已直接归档 [%s]: %s (+%d)%s\n", approved[i].TopicSlug, approved[i].TopicPath, approved[i].Added, warn)
		} else {
			fmt.Fprintf(stdout, "已写入草稿: %s [%s] (%s)%s\n", d.FileName, d.Topic, d.Title, warn)
		}
	}
	return nil
}

func runDrafts(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("drafts", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	drafts, prompts, err := note.ListDrafts(cfg.VaultDir)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "待审核草稿 (%d 篇):\n", len(drafts))
	for _, d := range drafts {
		warn := "无警告"
		if len(d.Warnings) > 0 {
			warn = "警告: " + strings.Join(d.Warnings, ", ")
		}
		fmt.Fprintf(stdout, "  - %-40s [%-24s] %s (%s)\n", d.FileName, d.Topic, d.Title, warn)
	}
	if len(prompts) > 0 {
		fmt.Fprintf(stdout, "\n导出 Prompt 素材 (%d 份): %s\n", len(prompts), filepath.Join(cfg.VaultDir, "_drafts"))
	}
	return nil
}

func runApprove(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	allFlag := fs.Bool("all", false, "Approve all drafts in _drafts/")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}

	var results []note.ApproveResult
	if *allFlag {
		results, err = note.ApproveAll(cfg.VaultDir)
		if err != nil {
			return err
		}
	} else {
		targets := fs.Args()
		if len(targets) == 0 {
			return fmt.Errorf("请指定草稿文件名或使用 --all")
		}
		for _, t := range targets {
			res, aErr := note.ApproveDraft(cfg.VaultDir, t)
			if aErr != nil {
				return aErr
			}
			results = append(results, res)
		}
	}
	for _, r := range results {
		fmt.Fprintf(stdout, "已合入主题 [%s]: %s (+%d 新增, %d 去重跳过)\n",
			r.TopicSlug, r.TopicPath, r.Added, r.Skipped)
	}
	if len(results) == 0 {
		fmt.Fprintln(stdout, "没有可审核合入的草稿。")
	} else {
		fmt.Fprintf(stdout, "已更新索引: %s\n", filepath.Join(cfg.VaultDir, "_index.md"))
	}
	return nil
}

func runTopics(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("topics", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	topics, err := note.ListExistingTopics(cfg.VaultDir)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "已入库主题 (%d 个):\n", len(topics))
	for _, tp := range topics {
		fmt.Fprintf(stdout, "  - %-28s %2d 条  更新:%-10s  %s\n",
			tp.Slug, tp.EntryCount, tp.Updated, tp.Title)
	}
	return nil
}

func runBundle(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("bundle", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	weekFlag := fs.String("week", "", "ISO week selector: current, last, or YYYY-Www")
	sinceStr := fs.String("since", "", "Include entries on/after e.g. 7d or YYYY-MM-DD")
	allFlag := fs.Bool("all", false, "Bundle all curated entries across topics/")
	outFlag := fs.String("out", "", "Custom output file path")
	maxCharsFlag := fs.Int("max-chars", 0, "Split output semantically into parts of at most N chars (e.g. 15000)")
	partFlag := fs.Int("part", 1, "1-based part index when --max-chars splits output")
	splitFilesFlag := fs.Bool("split-files", false, "Write each semantic chunk as a separate numbered -part-XX.md file")
	copyFlag := fs.Bool("copy", false, "Copy rendered Markdown (or selected --part) directly to system clipboard")
	stdoutFlag := fs.Bool("stdout", false, "Print rendered Markdown (or selected --part) cleanly to stdout")
	noFileFlag := fs.Bool("no-file", false, "Skip writing bundle .md file (useful with --copy / --stdout)")
	var topicFlags multiFlag
	fs.Var(&topicFlags, "topic", "Topic slug(s), comma-separated or repeated")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	sinceTime, err := note.ParseSince(*sinceStr, time.Now())
	if err != nil {
		return err
	}
	var sincePtr *time.Time
	if !sinceTime.IsZero() {
		sincePtr = &sinceTime
	}

	res, err := note.BuildBundle(cfg.VaultDir, note.BundleOptions{
		Week:             *weekFlag,
		Topics:           topicFlags,
		Since:            sincePtr,
		All:              *allFlag,
		OutPath:          *outFlag,
		MaxChars:         *maxCharsFlag,
		SplitFiles:       *splitFilesFlag,
		NoFile:           *noFileFlag,
		ExtraRedactTerms: cfg.RedactTerms,
	})
	if err != nil {
		return err
	}

	parts := res.Parts
	if len(parts) == 0 {
		parts = []string{res.Content}
	}
	if *partFlag < 1 || *partFlag > len(parts) {
		return fmt.Errorf("无效分段 --part=%d（当前共 %d 段）", *partFlag, len(parts))
	}
	selected := parts[*partFlag-1]

	if *copyFlag {
		if err := note.WriteClipboard(selected); err != nil {
			return fmt.Errorf("写入剪贴板失败: %w", err)
		}
	}

	statusW := stdout
	if *stdoutFlag {
		_, _ = io.WriteString(stdout, selected+"\n")
		statusW = stderr
	}

	if len(res.PartPaths) > 0 {
		fmt.Fprintf(statusW, "已生成 NotebookLM 分片合集 (%d 个文件):\n", len(res.PartPaths))
		for _, p := range res.PartPaths {
			fmt.Fprintf(statusW, "  - %s\n", p)
		}
	} else if res.Path != "" {
		fmt.Fprintf(statusW, "已生成 NotebookLM 合集: %s\n", res.Path)
	}
	fmt.Fprintf(statusW, "  范围: %s · 收录 %d 个主题 / %d 条经验 (%d bytes)\n",
		res.Label, res.TopicCount, res.EntryCount, res.Bytes)
	if len(parts) > 1 || *maxCharsFlag > 0 {
		fmt.Fprintf(statusW, "  分段: 第 %d/%d 段（本段 %d 字符，上限 %d）\n",
			*partFlag, len(parts), utf8.RuneCountInString(selected), *maxCharsFlag)
	}
	if *copyFlag {
		fmt.Fprintf(statusW, "  剪贴板: 已复制（%d 字符，可直接 Ctrl+V 粘贴至 NotebookLM「复制的文本」）\n",
			utf8.RuneCountInString(selected))
	}
	if len(res.Warnings) > 0 {
		fmt.Fprintf(statusW, "  警告: %s\n", strings.Join(res.Warnings, ", "))
	}
	return nil
}

func runBoard(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("board", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	weekFlag := fs.String("week", "current", "ISO week for weekly tab (current, last, or YYYY-Www)")
	maxCharsFlag := fs.Int("max-chars", 15000, "Max chars per weekly chunk on the copy board")
	outFlag := fs.String("out", "", "Custom copy-board.html output path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	res, err := note.BuildCopyBoard(cfg.VaultDir, note.BoardOptions{
		Week:             *weekFlag,
		MaxChars:         *maxCharsFlag,
		OutPath:          *outFlag,
		ExtraRedactTerms: cfg.RedactTerms,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "已生成离线一键复制看板（零端口，浏览器直接打开即可）:\n  %s\n", res.Path)
	fmt.Fprintf(stdout, "  本周合集 (%s): %d 段 · 已入库主题: %d 个 · 待审草稿: %d 篇\n",
		res.WeekLabel, res.WeekParts, res.TopicCount, res.DraftCount)
	return nil
}

func runSkill(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("skill", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outFlag := fs.String("out", "", "Write SKILL.md to file path instead of stdout")
	refOutFlag := fs.String("ref-out", "", "Optional output path for references/format.md")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tpl := note.SkillTemplate()
	if strings.TrimSpace(*refOutFlag) != "" {
		refDst := note.ExpandHome(*refOutFlag)
		if err := os.MkdirAll(filepath.Dir(refDst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(refDst, []byte(note.SkillFormatReference()), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "已写入参考文档: %s\n", refDst)
	}
	if strings.TrimSpace(*outFlag) == "" {
		if strings.TrimSpace(*refOutFlag) == "" {
			_, err := io.WriteString(stdout, tpl)
			return err
		}
		return nil
	}
	dst := note.ExpandHome(*outFlag)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, []byte(tpl), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "已写入 Skill 模板: %s\n", dst)
	return nil
}
