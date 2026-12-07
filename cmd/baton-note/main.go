// Command baton-note is a standalone, local-only, zero-sync session-to-notebook distillation CLI.
// It collects sanitized local AI coding transcripts, invokes locally installed AI CLI tools
// (kimi, cursor agent, claude, ollama/openai, or prompt export), curates Obsidian-ready topic
// Markdown notes with YAML Frontmatter, and bundles weekly/topic digests for Google NotebookLM.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stdout)
		return 0
	}

	var err error
	switch args[0] {
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "baton-note %s\n", version)
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	case "init":
		err = runInit(args[1:], stdout, stderr)
	case "doctor":
		err = runDoctor(args[1:], stdout, stderr)
	case "scan":
		err = runScan(args[1:], stdout, stderr)
	case "distill":
		err = runDistill(ctx, args[1:], stdout, stderr)
	case "save-draft":
		err = runSaveDraft(args[1:], stdin, stdout, stderr)
	case "drafts":
		err = runDrafts(args[1:], stdout, stderr)
	case "approve":
		err = runApprove(args[1:], stdout, stderr)
	case "topics":
		err = runTopics(args[1:], stdout, stderr)
	case "bundle":
		err = runBundle(args[1:], stdout, stderr)
	case "board":
		err = runBoard(args[1:], stdout, stderr)
	case "skill":
		err = runSkill(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "baton-note: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}

	if err != nil {
		fmt.Fprintf(stderr, "baton-note %s: %v\n", args[0], err)
		return 2
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `baton-note — 纯本机、零联网会话复盘与个人笔记整理工具（Obsidian + NotebookLM 双兼容）

Usage:
  baton-note <command> [flags]

Commands:
  init      初始化本地配置文件与笔记目录（vault_dir/topics, _drafts, _bundles）
  doctor    检测本机可用会话来源与已安装的模型 CLI（kimi / cursor / claude / ollama）
  scan      只读预览待整理的新增会话与批次（不修改游标、不生成草稿）
  distill     增量采集、脱敏并调用本机模型提炼通用工程经验到 _drafts/
  save-draft  接收 Agent 提炼的 JSON，经统一脱敏巡检后写入 _drafts/
  drafts      查看待审核草稿与疑似残余敏感词/路径警告
  approve     审核合并草稿进入 topics/<topic>.md（幂等去重并重建 _index.md）
  topics      列出已沉淀的主文档主题列表
  bundle      打包某周或某主题合集（支持 --copy 进剪贴板 / --max-chars 分段 / --stdout）
  board       生成零端口离线 HTML 复制看板（_bundles/copy-board.html）
  skill       输出或安装 Antigravity / Cursor 使用的 SKILL.md 与参考文档
  version     显示版本信息`)
}
