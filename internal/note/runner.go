package note

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// DistilledNote represents one de-businessed, reusable engineering experience note extracted from a session batch.
type DistilledNote struct {
	Topic      string   `json:"topic"`
	Title      string   `json:"title"`
	Summary    string   `json:"summary"`
	EntryTitle string   `json:"entry_title"`
	Date       string   `json:"date"`
	Tags       []string `json:"tags"`
	Symptoms   string   `json:"symptoms"`
	RootCause  string   `json:"root_cause"`
	Solution   string   `json:"solution"`
	Pitfalls   []string `json:"pitfalls"`
}

// TopicMeta describes an existing curated master topic document in <vault>/topics/.
type TopicMeta struct {
	Slug       string
	Title      string
	Summary    string
	Updated    string
	EntryCount int
	Tags       []string
	Weeks      []string
	FilePath   string
}

// DistillRequest carries one sanitized session batch and existing vault topics for consistent slug reuse.
type DistillRequest struct {
	Batch          SessionBatch
	ExistingTopics []TopicMeta
	RedactTerms    []string
}

// DistillResult contains either parsed DistilledNotes or a generated PromptFile (for --runner prompt).
type DistillResult struct {
	Notes      []DistilledNote
	RawOutput  string
	PromptFile string
}

// Runner invokes a local AI CLI tool, local OpenAI-compatible server, or prompt exporter.
type Runner interface {
	Name() string
	Distill(ctx context.Context, req DistillRequest) (DistillResult, error)
}

// RunnerInfo describes probe status for a local runner backend.
type RunnerInfo struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Binary    string `json:"binary,omitempty"`
	Detail    string `json:"detail"`
}

// DetectRunners probes locally installed AI CLI tools and configured endpoints.
func DetectRunners(cfg Config) []RunnerInfo {
	cfg.ApplyDefaults()
	infos := make([]RunnerInfo, 0, 6)

	// 1. kimi
	kimiBin := firstFoundBinary(cfg.RunnerBinIf("kimi"), "kimi")
	infos = append(infos, RunnerInfo{
		Name:      "kimi",
		Available: kimiBin != "",
		Binary:    kimiBin,
		Detail:    availMsg(kimiBin != "", "kimi -p --output-format text", "未在 PATH 中找到 kimi"),
	})

	// 2. cursor (agent)
	curBin, _, curOK := resolveCursorCmdForConfig(cfg)
	infos = append(infos, RunnerInfo{
		Name:      "cursor",
		Available: curOK,
		Binary:    curBin,
		Detail:    availMsg(curOK, "Cursor agent CLI (--mode ask 只读模式)", "未找到 Cursor agent"),
	})

	// 3. claude
	claudeBin := firstFoundBinary(cfg.RunnerBinIf("claude"), "claude")
	infos = append(infos, RunnerInfo{
		Name:      "claude",
		Available: claudeBin != "",
		Binary:    claudeBin,
		Detail:    availMsg(claudeBin != "", "claude -p --no-session-persistence --tools \"\"", "未在 PATH 中找到 claude"),
	})

	// 4. openai (Ollama / internal endpoint)
	hasKey := strings.TrimSpace(os.Getenv(cfg.OpenAIAPIKeyEnv)) != ""
	oaiReachable := isLocalOpenAIReachable(cfg.OpenAIBaseURL)
	oaiAvail := strings.TrimSpace(cfg.OpenAIBaseURL) != "" && (hasKey || oaiReachable)
	oaiDetail := fmt.Sprintf("端点 %s（%s）", cfg.OpenAIBaseURL, availMsg(oaiAvail, "可用", "未检测到运行中的服务或 API Key"))
	infos = append(infos, RunnerInfo{
		Name:      "openai",
		Available: oaiAvail,
		Detail:    oaiDetail,
	})

	// 5. custom
	customOK := strings.TrimSpace(cfg.RunnerBin) != ""
	infos = append(infos, RunnerInfo{
		Name:      "custom",
		Available: customOK,
		Binary:    cfg.RunnerBin,
		Detail:    availMsg(customOK, "自定义 CLI runner_bin", "未配置 runner_bin"),
	})

	// 6. prompt (always available)
	infos = append(infos, RunnerInfo{
		Name:      "prompt",
		Available: true,
		Detail:    "生成脱敏素材文件到 _drafts/prompt-*.md，交由 Antigravity/Cursor 对话直接总结",
	})

	return infos
}

func (c Config) RunnerBinIf(name string) string {
	if strings.EqualFold(strings.TrimSpace(c.Runner), name) {
		return strings.TrimSpace(c.RunnerBin)
	}
	return ""
}

// SelectRunner resolves the concrete Runner based on override/config and auto-detection priority.
func SelectRunner(cfg Config, override string) (Runner, error) {
	cfg.ApplyDefaults()
	choice := strings.ToLower(strings.TrimSpace(override))
	if choice == "" {
		choice = cfg.Runner
	}
	if choice == "" || choice == "auto" {
		for _, info := range DetectRunners(cfg) {
			if info.Name == "prompt" || !info.Available {
				continue
			}
			choice = info.Name
			break
		}
		if choice == "" || choice == "auto" {
			return nil, fmt.Errorf("未检测到可用的本机模型 CLI（kimi / cursor agent / claude / ollama）。请先运行 baton-note doctor 检查，或使用 --runner prompt 导出脱敏素材让 Antigravity/Cursor 直接整理")
		}
	}

	switch choice {
	case "kimi":
		bin := firstFoundBinary(cfg.RunnerBinIf("kimi"), "kimi")
		if bin == "" {
			return nil, fmt.Errorf("kimi CLI not found in PATH (set runner_bin in config if installed elsewhere)")
		}
		return &kimiRunner{bin: bin, cfg: cfg}, nil
	case "cursor", "agent":
		bin, prefix, ok := resolveCursorCmdForConfig(cfg)
		if !ok {
			return nil, fmt.Errorf("cursor agent CLI not found (set runner_bin or install cursor-agent)")
		}
		return &cursorRunner{bin: bin, prefixArgs: prefix, cfg: cfg}, nil
	case "claude":
		bin := firstFoundBinary(cfg.RunnerBinIf("claude"), "claude")
		if bin == "" {
			return nil, fmt.Errorf("claude CLI not found in PATH")
		}
		return &claudeRunner{bin: bin, cfg: cfg}, nil
	case "openai", "ollama":
		if strings.TrimSpace(cfg.OpenAIBaseURL) == "" {
			return nil, fmt.Errorf("openai_base_url is required for openai runner")
		}
		return &openaiRunner{cfg: cfg}, nil
	case "custom":
		if strings.TrimSpace(cfg.RunnerBin) == "" {
			return nil, fmt.Errorf("runner_bin is required for custom runner")
		}
		return &customRunner{cfg: cfg}, nil
	case "prompt":
		return &promptRunner{cfg: cfg}, nil
	default:
		return nil, fmt.Errorf("unknown runner %q (supported: auto, kimi, cursor, claude, openai, custom, prompt)", choice)
	}
}

// BuildDistillPrompt constructs a strictly de-businessed distillation prompt with sanitized turns.
func BuildDistillPrompt(req DistillRequest) string {
	var b strings.Builder
	b.WriteString(DistillSentinel)
	b.WriteString("\n你是工程经验蒸馏助手。请从下面的脱敏 AI 对话记录中，提炼「纯通用、跨项目可复用」的技术经验笔记。\n\n")
	b.WriteString("## 严格脱敏与去业务化规则（必须全部遵守）\n")
	b.WriteString("1. **严禁出现专有标识**：绝不能保留公司名、客户名、内部项目/仓库代号、真实业务表名/字段名、内网域名、内网 IP、员工姓名/账号、内部 API 路径前缀（如 `/v3/...`、`/kapi`），或具体业务产品规则。\n")
	b.WriteString("2. **强泛化改写**：若原文出现具体模块名、文件名行号（如 `FooPage.tsx(199,33)`）、局部符号改名（如 `setXxx -> updateXxx`）或单次会话统计/PR 流水状态（如「修复已推未验容器」「共 9,338 条」），必须抽离成 3~5 年内依然成立的通用工程原理与检查清单。\n")
	b.WriteString("3. **只保留高价值通用工程模式**：优先沉淀排查根因、架构/协议取舍、性能/并发陷阱、工具链或命令行避坑、可复用设计与规范。\n")
	b.WriteString("4. **宁缺毋滥**：若本次对话只是日常寒暄、简单指令确认、重复状态查询或无通用技术沉淀，请直接返回 `{\"notes\": []}`。\n")
	b.WriteString("5. **复用已有主题 Slug**：若归属下列已有主题之一，请直接复用对应的 `topic`（lowercase kebab-case）：\n")
	if len(req.ExistingTopics) == 0 {
		b.WriteString("   - （当前暂无已有主题，请按技术领域自拟英文 lowercase kebab-case slug，例如 `go-http-timeouts`、`sqlite-fts5-tuning`）\n")
	} else {
		for i, tp := range req.ExistingTopics {
			if i >= 40 {
				break
			}
			fmt.Fprintf(&b, "   - `%s`：%s\n", tp.Slug, tp.Title)
		}
	}

	b.WriteString("\n## 输出格式要求（仅输出合法 JSON，不要附带任何前言、解释或修改任何文件）\n")
	b.WriteString("```json\n{\n  \"notes\": [\n    {\n      \"topic\": \"english-kebab-case-slug\",\n      \"title\": \"主题中文总标题（简洁明确）\",\n      \"summary\": \"一句话概括该主题涵盖的通用工程场景\",\n      \"entry_title\": \"本次经验条目标题（聚焦具体问题与结论）\",\n      \"date\": \"YYYY-MM-DD\",\n      \"tags\": [\"go\", \"concurrency\"],\n      \"symptoms\": \"适用场景与典型报错/现象（纯通用描述）\",\n      \"root_cause\": \"底层原因或技术原理\",\n      \"solution\": \"可复用的通用解决思路、设计原则或命令示例\",\n      \"pitfalls\": [\"避坑要点 1\", \"避坑要点 2\"]\n    }\n  ]\n}\n```\n\n")

	defaultDate := time.Now().Format("2006-01-02")
	if !req.Batch.MaxTime.IsZero() {
		defaultDate = req.Batch.MaxTime.Local().Format("2006-01-02")
	}
	fmt.Fprintf(&b, "## 会话批次信息（若模型无法判断日期，date 请填 `%s`）\n", defaultDate)
	fmt.Fprintf(&b, "- 来源工具：`%s`\n", req.Batch.SourceIDE)
	if req.Batch.Workspace != "" {
		fmt.Fprintf(&b, "- 脱敏工作区：`%s`\n", req.Batch.Workspace)
	}
	b.WriteString("\n## 脱敏后对话内容\n")
	for i, t := range req.Batch.Turns {
		ts := ""
		if !t.CreatedAt.IsZero() {
			ts = t.CreatedAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(&b, "\n### Turn %d (%s)\n", i+1, ts)
		if t.GitBranch != "" {
			fmt.Fprintf(&b, "- 分支：`%s`\n", t.GitBranch)
		}
		if len(t.ChangedFiles) > 0 {
			fmt.Fprintf(&b, "- 变更文件：%s\n", strings.Join(t.ChangedFiles, ", "))
		}
		fmt.Fprintf(&b, "**用户**：\n%s\n\n**助手**：\n%s\n", t.UserText, t.AssistantText)
	}
	return b.String()
}

type kimiRunner struct {
	bin string
	cfg Config
}

func (r *kimiRunner) Name() string { return "kimi" }

func (r *kimiRunner) Distill(ctx context.Context, req DistillRequest) (DistillResult, error) {
	return runPromptFileCLI(ctx, r.cfg.TimeoutSeconds, func(runCtx context.Context, tmpDir, _ string) *exec.Cmd {
		instruction := DistillSentinel + " 请阅读当前目录的 input.md，严格按照其中指令提炼通用工程经验，只输出合法 JSON（不要输出其他解释，也不要改动任何文件）。"
		args := []string{"-p", instruction, "--output-format", "text"}
		if m := strings.TrimSpace(r.cfg.Model); m != "" {
			args = append(args, "-m", m)
		}
		cmd := exec.CommandContext(runCtx, r.bin, args...)
		cmd.Dir = tmpDir
		return cmd
	}, BuildDistillPrompt(req), false)
}

type cursorRunner struct {
	bin        string
	prefixArgs []string
	cfg        Config
}

func (r *cursorRunner) Name() string { return "cursor" }

func (r *cursorRunner) Distill(ctx context.Context, req DistillRequest) (DistillResult, error) {
	return runPromptFileCLI(ctx, r.cfg.TimeoutSeconds, func(runCtx context.Context, tmpDir, _ string) *exec.Cmd {
		instruction := DistillSentinel + " Read input.md in the workspace and follow all instructions strictly. Output ONLY valid JSON matching the schema with no extra commentary."
		args := append([]string{}, r.prefixArgs...)
		args = append(args, "-p", "--mode", "ask", "--trust", "--workspace", tmpDir, "--output-format", "text")
		if m := strings.TrimSpace(r.cfg.Model); m != "" {
			args = append(args, "--model", m)
		}
		args = append(args, instruction)
		cmd := exec.CommandContext(runCtx, r.bin, args...)
		cmd.Dir = tmpDir
		return cmd
	}, BuildDistillPrompt(req), false)
}

type claudeRunner struct {
	bin string
	cfg Config
}

func (r *claudeRunner) Name() string { return "claude" }

func (r *claudeRunner) Distill(ctx context.Context, req DistillRequest) (DistillResult, error) {
	return runPromptFileCLI(ctx, r.cfg.TimeoutSeconds, func(runCtx context.Context, tmpDir, _ string) *exec.Cmd {
		args := []string{"-p", "--no-session-persistence", "--tools", "", "--output-format", "text"}
		if m := strings.TrimSpace(r.cfg.Model); m != "" {
			args = append(args, "--model", m)
		}
		cmd := exec.CommandContext(runCtx, r.bin, args...)
		cmd.Dir = tmpDir
		return cmd
	}, BuildDistillPrompt(req), true)
}

type customRunner struct {
	cfg Config
}

func (r *customRunner) Name() string { return "custom" }

func (r *customRunner) Distill(ctx context.Context, req DistillRequest) (DistillResult, error) {
	return runPromptFileCLI(ctx, r.cfg.TimeoutSeconds, func(runCtx context.Context, tmpDir, inputPath string) *exec.Cmd {
		cmd := exec.CommandContext(runCtx, r.cfg.RunnerBin, r.cfg.RunnerArgs...)
		cmd.Dir = tmpDir
		cmd.Env = append(os.Environ(), "BATON_NOTE_INPUT_FILE="+inputPath)
		return cmd
	}, BuildDistillPrompt(req), true)
}

func runPromptFileCLI(
	ctx context.Context,
	timeoutSec int,
	buildCmd func(runCtx context.Context, tmpDir, inputPath string) *exec.Cmd,
	prompt string,
	pipeStdin bool,
) (DistillResult, error) {
	tmpDir, err := os.MkdirTemp("", "baton-note-run-*")
	if err != nil {
		return DistillResult{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	inputPath := filepath.Join(tmpDir, "input.md")
	if err := os.WriteFile(inputPath, []byte(prompt), 0o600); err != nil {
		return DistillResult{}, err
	}

	if timeoutSec <= 0 {
		timeoutSec = DefaultTimeoutSeconds
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := buildCmd(runCtx, tmpDir, inputPath)
	hideCmdWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if pipeStdin {
		cmd.Stdin = strings.NewReader(prompt)
	}

	if err := cmd.Run(); err != nil {
		errText := snippetForErr(firstNonEmpty(stderr.String(), stdout.String()), 300)
		return DistillResult{RawOutput: stdout.String()}, fmt.Errorf("cli runner failed: %w (%s)", err, errText)
	}

	notes, err := ParseDistillJSON(stdout.String())
	if err != nil {
		return DistillResult{RawOutput: stdout.String()}, err
	}
	return DistillResult{Notes: notes, RawOutput: stdout.String()}, nil
}
