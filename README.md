# Baton

自托管、单二进制的个人跨设备 / 跨任务 AI Agent 连续认知系统（Antigravity + Cursor）。

- 设计定稿：[`DESIGN.md`](DESIGN.md)
- 工程约束：[`AGENTS.md`](AGENTS.md)
- 全局 Agent 规则片段：[`docs/agent-rules-snippet.md`](docs/agent-rules-snippet.md)

## 子命令概览（单 Go 二进制）

- `baton serve`：运行于云端 VPS（如 GCP `e2-micro`），提供全密文 `POST /api/v1/rpc` 与异步记忆消化。
- `baton sync`：运行于每台个人设备（Windows / macOS / Linux），增量同步 Antigravity / Cursor 对话并本地脱敏，刷新 `~/.baton/briefing.md`。
- `baton mcp`：本地 `stdio` MCP Server，供 Antigravity / Cursor 接入，所有出网调用走加密 RPC。
- `baton ui`：本机启动 `127.0.0.1:7788` 极简 4 页管理台（不暴露公网）。
- `baton token`：管理按设备签发的访问凭据。
- `baton version`：打印版本信息。
