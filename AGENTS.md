# AGENTS.md — Baton 开发约束

## 一句话定位

**Baton** 是面向个人的自托管、单二进制 **跨设备/跨任务 Agent 连续认知系统**（主力客户端：Antigravity + Cursor；运行设备：Windows / macOS / Linux SSH；云端部署：GCP `e2-micro` 1 GB RAM）。

## 核心架构

- **单 Go 二进制**：同一二进制承担云端 `serve` 与本机 `sync` / `mcp` / `ui` / `token` / `backup`（纯 Go 显式构造函数注入，零 CGO）。
- **单数据库**：单个 SQLite 文件（`modernc.org/sqlite`，开启 WAL + FTS5 `trigram` + 可选 Embedding BLOB）。
- **核心模型封顶**：只围绕 `Device`、`Task`、`Checkpoint`、`Memory`（支持 `superseded_by`）、`RawTurn` 五个核心对象生长。

## 反膨胀铁律（绝对禁止）

1. **不做企业文档 RAG**：禁止引入 PDF/Office 解析、分片上传、Docling、Milvus、etcd、MinIO、Redis、Casdoor、Google Wire 或微前端（MFE）。
2. **不设前置审批门**：Agent 与后台同步的写入默认直接生效；人类在极简 Web 页或对话里事后纠偏，靠自动 `superseded_by` 防止翻旧账。
3. **不在服务端养多套 LLM 流水线**：仅允许 1 个防抖批处理的异步轻量模型做进度提炼与旧记忆替代；无 Key 或 API 失败时自动降级到 SQLite FTS5 原文检索。
4. **全链路应用层加密出网**：所有离开设备的流量（`sync` / `mcp` / `ui`）必须走 `X25519` 公钥钉扎 + 双向 `XChaCha20-Poly1305` 加密 RPC（`POST /api/v1/rpc`），不信任裸 HTTPS 或中间代理。
5. **上传前本机强制脱敏**：`baton sync` 推送前必须清洗 `sk-`、`AIza`、`ghp_`、JWT、私钥块与 `.env` 密钥等敏感凭据。

## 工程与测试纪律

- **先实测，后编码**：对接 Antigravity / Cursor 本地会话文件前，先在真实机器上验证其落盘格式与路径，不靠臆测写解析器。
- **测试只测行为与状态变更**：使用内存或临时 SQLite 验证状态流转与检索结果；禁止使用 interaction mock 刷覆盖率。
- **保持克制**：单文件控制在 ~400 行以内，M1 核心闭环总 Go 源码控制在 ~3,000 行以内；任何新引入的外部依赖或数据表必须先确认是否违背“单机 < 60 MB 内存”。
