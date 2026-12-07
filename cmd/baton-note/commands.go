package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"baton/internal/collector"
	"baton/internal/note"
)

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			*m = append(*m, p)
		}
	}
	return nil
}

func runInit(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	vaultFlag := fs.String("vault", "", "Obsidian-compatible notes output directory")
	stateFlag := fs.String("state-dir", "", "State directory for cursors.json (defaults to config file dir)")
	runnerFlag := fs.String("runner", "", "Default runner (auto|kimi|cursor|claude|openai|custom|prompt)")
	modelFlag := fs.String("model", "", "Optional model override for runner")
	var redactFlags multiFlag
	fs.Var(&redactFlags, "redact", "Custom redaction term(s), comma-separated or repeated")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*vaultFlag) != "" {
		cfg.VaultDir = *vaultFlag
	}
	if strings.TrimSpace(*stateFlag) != "" {
		cfg.StateDir = *stateFlag
	}
	if strings.TrimSpace(*runnerFlag) != "" {
		cfg.Runner = *runnerFlag
	}
	if strings.TrimSpace(*modelFlag) != "" {
		cfg.Model = *modelFlag
	}
	if len(redactFlags) > 0 {
		cfg.RedactTerms = append(cfg.RedactTerms, redactFlags...)
	}
	if err := note.SaveConfig(*cfgPath, cfg); err != nil {
		return err
	}
	cfg.ApplyDefaults()
	for _, sub := range []string{"topics", "_drafts", "_bundles"} {
		if err := os.MkdirAll(filepath.Join(cfg.VaultDir, sub), 0o755); err != nil {
			return err
		}
	}
	indexPath := filepath.Join(cfg.VaultDir, "_index.md")
	if _, err := os.Stat(indexPath); os.IsNotExist(err) {
		if err := note.RebuildIndex(cfg.VaultDir); err != nil {
			return err
		}
	}

	fmt.Fprintf(stdout, "已初始化 baton-note（纯本机离线，零云端同步）:\n")
	fmt.Fprintf(stdout, "  配置文件: %s\n", note.ExpandHome(*cfgPath))
	fmt.Fprintf(stdout, "  笔记目录: %s (topics / _drafts / _bundles)\n", cfg.VaultDir)
	fmt.Fprintf(stdout, "  默认模型: %s\n", cfg.Runner)
	fmt.Fprintln(stdout, "下一步: 运行 `baton-note doctor` 检查环境，或 `baton-note scan --since 7d` 预览待整理会话。")
	return nil
}

func runDoctor(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	cOpts := collector.Options{
		DisableDefaultHomeDiscovery: cfg.DisableDefaultHomeDiscovery,
		CursorWorkspaceStorageDir:   cfg.CursorWorkspaceStorageDir,
		ExtraDirs:                   cfg.ExtraDirs,
	}
	if !cfg.DisableDefaultHomeDiscovery && cfg.WSLAutoEnabled() {
		cOpts.WSLDistros = collector.DiscoverRunningWSLDistros()
	}
	rep := collector.DiscoverAll(cOpts, func(name string) bool {
		if len(cfg.Sources) == 0 {
			return true
		}
		for _, s := range cfg.Sources {
			if strings.EqualFold(strings.TrimSpace(s), name) {
				return true
			}
		}
		return false
	})

	fmt.Fprintf(stdout, "=== Baton-Note 本机诊断 ===\n")
	fmt.Fprintf(stdout, "配置路径: %s\n", note.ExpandHome(*cfgPath))
	fmt.Fprintf(stdout, "笔记仓库: %s\n", cfg.VaultDir)
	fmt.Fprintf(stdout, "状态目录: %s\n\n", cfg.StateDir)

	fmt.Fprintln(stdout, "1. 本地会话来源:")
	for _, s := range rep.Sources {
		status := "未发现"
		if s.Found {
			status = fmt.Sprintf("已发现 (%d 个目录)", len(s.Dirs))
		}
		fmt.Fprintf(stdout, "  - %-12s %-18s %s\n", s.Name, status, s.Hint)
	}

	fmt.Fprintln(stdout, "\n2. 可用本机模型 Runner:")
	for _, r := range note.DetectRunners(cfg) {
		mark := "[未就绪]"
		if r.Available {
			mark = "[可用]  "
		}
		binInfo := ""
		if r.Binary != "" {
			binInfo = " (" + r.Binary + ")"
		}
		fmt.Fprintf(stdout, "  - %-8s %s %s%s\n", r.Name, mark, r.Detail, binInfo)
	}

	topics, _ := note.ListExistingTopics(cfg.VaultDir)
	drafts, prompts, _ := note.ListDrafts(cfg.VaultDir)
	fmt.Fprintf(stdout, "\n3. 当前笔记库: %d 个已入库主题, %d 篇待审草稿, %d 个导出 Prompt 素材\n",
		len(topics), len(drafts), len(prompts))
	return nil
}

func runScan(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	sinceStr := fs.String("since", "", "Filter turns after e.g. 7d, 24h, 2026-12-01")
	allFlag := fs.Bool("all", false, "Scan full history ignoring cursors (read-only)")
	var srcFlags multiFlag
	fs.Var(&srcFlags, "sources", "Filter collector sources (e.g. antigravity,cursor,kimi,claude)")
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

	res, err := note.CollectBatches(cfg, note.CollectOptions{
		Since:         sincePtr,
		Sources:       srcFlags,
		IgnoreCursors: *allFlag,
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "扫描结果（只读，未改动游标）: %d 轮新增对话, %d 个会话, 拆为 %d 个批次 (已自动跳过自提炼回合 %d 轮)\n",
		res.TotalTurns, res.TotalSessions, len(res.Batches), res.SkippedSelfTurns)
	for _, b := range res.Batches {
		ts := "-"
		if !b.MaxTime.IsZero() {
			ts = b.MaxTime.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(stdout, "  #%02d [%-11s] %s · %d 轮 (~%d chars) @ %s\n",
			b.BatchIndex, b.SourceIDE, b.Workspace, len(b.Turns), b.CharCount, ts)
	}
	return nil
}

func runDistill(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("distill", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", note.DefaultConfigPath(), "Path to baton-note config.toml")
	sinceStr := fs.String("since", "", "Filter turns after e.g. 7d, 24h, 2026-12-01")
	runnerFlag := fs.String("runner", "", "Override runner (auto|kimi|cursor|claude|openai|custom|prompt)")
	modelFlag := fs.String("model", "", "Override model name")
	autoApproveFlag := fs.Bool("auto-approve", false, "Directly merge notes into topics/ instead of staging in _drafts/")
	dryRunFlag := fs.Bool("dry-run", false, "Preview sanitized batches without invoking any model or advancing cursors")
	resetCursors := fs.Bool("reset-cursors", false, "Ignore existing cursors and re-scan history")
	advanceCursors := fs.Bool("advance-cursors", false, "Advance cursors even in --runner prompt mode")
	var srcFlags multiFlag
	fs.Var(&srcFlags, "sources", "Filter collector sources")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := note.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*modelFlag) != "" {
		cfg.Model = *modelFlag
	}
	if strings.TrimSpace(*runnerFlag) != "" {
		cfg.Runner = strings.ToLower(strings.TrimSpace(*runnerFlag))
	}

	sinceTime, err := note.ParseSince(*sinceStr, time.Now())
	if err != nil {
		return err
	}
	var sincePtr *time.Time
	if !sinceTime.IsZero() {
		sincePtr = &sinceTime
	}

	res, err := note.CollectBatches(cfg, note.CollectOptions{
		Since:         sincePtr,
		Sources:       srcFlags,
		IgnoreCursors: *resetCursors,
	})
	if err != nil {
		return err
	}
	if len(res.Batches) == 0 {
		if len(res.PendingCursors) > 0 && !*dryRunFlag {
			_ = note.CommitCursors(cfg.CursorsPath(), res.State, res.PendingCursors, nil)
		}
		fmt.Fprintln(stdout, "没有待提炼的新增会话回合。")
		return nil
	}

	if *dryRunFlag {
		fmt.Fprintf(stdout, "[dry-run] 待提炼 %d 轮 / %d 批次（未调用模型、未写入文件、未更新游标）:\n", res.TotalTurns, len(res.Batches))
		for _, b := range res.Batches {
			fmt.Fprintf(stdout, "  #%02d [%s] %s (%d 轮, ~%d chars)\n", b.BatchIndex, b.SourceIDE, b.Workspace, len(b.Turns), b.CharCount)
		}
		return nil
	}

	runner, err := note.SelectRunner(cfg, *runnerFlag)
	if err != nil {
		return err
	}

	existingTopics, _ := note.ListExistingTopics(cfg.VaultDir)
	autoApprove := *autoApproveFlag || cfg.AutoApprove

	failedKeys := make(map[string]struct{})
	var batchErrs []string
	var draftCount, approvedCount, promptCount int

	for i, batch := range res.Batches {
		fmt.Fprintf(stdout, "[%d/%d] 使用 %s 提炼 %s (%d 轮)...\n",
			i+1, len(res.Batches), runner.Name(), batch.SourceIDE, len(batch.Turns))
		dRes, dErr := runner.Distill(ctx, note.DistillRequest{
			Batch:          batch,
			ExistingTopics: existingTopics,
			RedactTerms:    cfg.RedactTerms,
		})
		if dErr != nil {
			fmt.Fprintf(stderr, "  失败: %v\n", dErr)
			batchErrs = append(batchErrs, dErr.Error())
			for _, ck := range batch.CursorKeys {
				failedKeys[ck] = struct{}{}
			}
			continue
		}
		if dRes.PromptFile != "" {
			promptCount++
			fmt.Fprintf(stdout, "  -> 已导出脱敏素材: %s\n", dRes.PromptFile)
			continue
		}
		if len(dRes.Notes) == 0 {
			fmt.Fprintln(stdout, "  -> 无跨项目可复用技术经验，跳过。")
			continue
		}
		for _, n := range dRes.Notes {
			info, wErr := note.WriteDraft(cfg.VaultDir, n, []string{batch.SourceIDE}, cfg.RedactTerms)
			if wErr != nil {
				fmt.Fprintf(stderr, "  写入草稿失败: %v\n", wErr)
				batchErrs = append(batchErrs, wErr.Error())
				for _, ck := range batch.CursorKeys {
					failedKeys[ck] = struct{}{}
				}
				continue
			}
			draftCount++
			warnLabel := ""
			if len(info.Warnings) > 0 {
				warnLabel = " [警告: " + strings.Join(info.Warnings, ", ") + "]"
			}
			if autoApprove {
				if appRes, aErr := note.ApproveDraft(cfg.VaultDir, info.Path); aErr == nil {
					approvedCount++
					fmt.Fprintf(stdout, "  -> 已直接归档: %s (+%d)%s\n", appRes.TopicPath, appRes.Added, warnLabel)
				} else {
					fmt.Fprintf(stderr, "  自动合并失败 (%s): %v\n", info.FileName, aErr)
				}
			} else {
				fmt.Fprintf(stdout, "  -> 草稿: %s (%s)%s\n", info.FileName, info.Title, warnLabel)
			}
		}
	}

	shouldCommitCursors := runner.Name() != "prompt" || *advanceCursors
	if shouldCommitCursors {
		if err := note.CommitCursors(cfg.CursorsPath(), res.State, res.PendingCursors, failedKeys); err != nil {
			return err
		}
	}

	if runner.Name() == "prompt" {
		fmt.Fprintf(stdout, "\n已导出 %d 份脱敏素材到 %s（未推进游标；整理完后可加 --advance-cursors 推进）。\n",
			promptCount, filepath.Join(cfg.VaultDir, "_drafts"))
	} else {
		fmt.Fprintf(stdout, "\n完成: 新增草稿 %d 篇, 直接归档 %d 篇。\n", draftCount, approvedCount)
		if draftCount > 0 && !autoApprove {
			fmt.Fprintln(stdout, "下一步: 运行 `baton-note drafts` 检查是否有敏感词警告，确认后 `baton-note approve --all` 入库。")
		}
	}
	if len(batchErrs) > 0 {
		return fmt.Errorf("%d 个批次执行失败（对应会话游标已保留以便下次重试）", len(batchErrs))
	}
	return nil
}
