# Baton v1 设计稿

> **北极星目标**：我在设备 A（比如公司 Windows 的 Cursor）和 Agent 聊完直接合上电脑走人，换到设备 B（比如家里 Mac 的 Antigravity 或 Linux SSH）开新对话，Agent 不需要我手动贴“复活记忆”，就能天然知道我们最近在哪些设备做过什么任务、当前进度、拍板了什么决定、踩过什么坑、下一步干什么——且不会把早已否决的旧方案翻出来当真。

---

## 1. 定位与范围

- **服务对象**：100% 为个人多设备工作流服务（先行跑顺日常体验，不背多租户、SaaS、商业化或开源通用化的提前设计债）。
- **设备覆盖**：多台 Windows 桌面、macOS、Linux 开发机 / 远程 SSH。
- **主力客户端**：Antigravity、Cursor（通过原生支持的本地 `stdio` MCP + 后台 `baton sync` 协同）。
- **内容边界**：工程开发与通用工作混合（代码任务、架构讨论、决策结论、个人偏好、踩坑记录），跨项目默认打通，允许相互联想。
- **安全前提**：**不信任公网传输层 HTTPS**（防公司代理、TLS 劫持、中间人或反代日志窥探）；所有离开设备的流量必须经过应用层公钥钉扎强加密。云端仅部署在自己可控的廉价 VPS（如 GCP Always Free `e2-micro`，1 GB RAM）。

---

## 2. 整体架构：一个 `baton` 二进制，两端协同

```mermaid
flowchart LR
    subgraph DevA["设备 A (Win / Mac / Linux SSH)"]
        IDE1["Antigravity / Cursor"]
        MCP1["baton mcp (stdio)"]
        SYNC1["baton sync (后台 <15MB)\n• 增量监听会话 + 分支/文件名\n• 本机密钥脱敏\n• 刷新 ~/.baton/briefing.md"]
        IDE1 <-->|"本机 stdio"| MCP1
        IDE1 -. "本地会话轨迹" .-> SYNC1
    end

    subgraph DevB["设备 B (换一台电脑)"]
        IDE2["Antigravity / Cursor"]
        MCP2["baton mcp (stdio)"]
        SYNC2["baton sync"]
        UI["baton ui (127.0.0.1:7788)"]
        IDE2 <-->|"本机 stdio"| MCP2
        SYNC2 -. "热启动简报" .-> IDE2
    end

    subgraph VPS["GCP e2-micro (1GB RAM · 总占用 ~60MB)"]
        CADDY["Caddy (仅反代 /api/v1/rpc 与 /health)"]
        SRV["baton serve (单 Go 进程)"]
        DIGEST["异步消化器 (防抖批处理)"]
        DB[("baton.db\nSQLite WAL + FTS5 + 可选向量")]
        CADDY --> SRV
        SRV --> DB
        SRV --> DIGEST --> DB
    end

    MCP1 & SYNC1 -->|"POST /api/v1/rpc\nX25519 + XChaCha20-Poly1305 全密文"| CADDY
    MCP2 & SYNC2 & UI -->|"POST /api/v1/rpc\nX25519 + XChaCha20-Poly1305 全密文"| CADDY
```

### 单二进制子命令分工

| 子命令 | 运行位置 | 职责 |
|---|---|---|
| `baton serve` | 云端 VPS | 加载 `/data/server.key` 与 `baton.db`，暴露全密文 `POST /api/v1/rpc` 与 `GET /health`，运行异步消化器 |
| `baton sync` | 每台个人设备 | 后台增量采集 Antigravity / Cursor 对话 + Git 上下文 → 本机脱敏 → 加密推送；定期拉回 ~300 字 `~/.baton/briefing.md` |
| `baton mcp` | 每台个人设备 | 供 Antigravity / Cursor 启动的 `stdio` MCP Server，将 6 个工具调用转发为加密 RPC，绝不出明文流量 |
| `baton ui` | 按需在本机起 | 启动 `http://127.0.0.1:7788` 内嵌极简 4 页控制台，所有读写走加密 RPC，**公网不暴露管理后台** |
| `baton token` | VPS / CLI | `create` / `list` / `revoke` 按设备签发与吊销 Bearer Token（`bt_dev_...`） |
| `baton backup` | VPS / CLI | SQLite 在线热备份（`VACUUM INTO`）与导出 |

---

## 3. 应用层加密传输协议（方案 A：公钥钉扎 + 双向 AEAD）

不依赖标准库之外的复杂框架，仅使用 Go 官方密码原语（`crypto/ecdh`、`golang.org/x/crypto/chacha20poly1305`、`golang.org/x/crypto/hkdf`、`crypto/sha256`）：

1. **服务端长期密钥与公钥钉扎**
   - `baton serve` 首次启动生成 `X25519` 长期密钥对，私钥持久化于 `/data/server.key`（权限 `0600`）。
   - 每台设备初始化 `~/.baton/config.toml` 时，显式写入 **服务端公钥 `server_pubkey`（base64）** 与本机 **`device_token`**。任何伪造 CA 证书、代理中间人都无法解密或伪造服务端响应。
2. **前向保密会话密钥派生（每次 RPC 请求独立生成）**
   - 客户端为本次请求生成一次性临时 `X25519` 密钥对 `(e_priv, e_pub)`。
   - 计算共享密钥：`shared = ECDH(e_priv, S_pub)`。
   - 使用 `HKDF-SHA256(secret=shared, salt=e_pub || S_pub)` 派生两个独立 32-byte 密钥：
     - `k_req`（info = `"baton-v1-req"`）用于加密请求；
     - `k_resp`（info = `"baton-v1-resp"`）用于加密响应。
3. **请求密文信封（`POST /api/v1/rpc`）**
   - 明文 JSON 载荷包含：`{"v":1, "ts":<unix_sec>, "req_id":"<uuid>", "device_token":"<token>", "op":"<op>", "body":{...}}`。
   - 生成随机 24-byte `nonce_req`，使用 `XChaCha20-Poly1305` 加密，关联数据 `AAD = "baton-v1-req|" || e_pub`。
   - 线上传输仅包含 `{ "v": 1, "epk": <base64>, "nonce": <base64>, "ct": <base64> }` —— 中间网络连 `device_token`、方法名 `op`、查询词都完全不可见。
4. **服务端校验与防重放**
   - 校验时间戳窗口 `|now - ts| <= 120s`。
   - 在 5 分钟内存 LRU/TTL 表中查验 `req_id` 未被重放。
   - 计算 `sha256(device_token)` 匹配未吊销的 `devices` 记录，直接绑定请求来源 `device_id`。
5. **响应密文信封**
   - 服务端用 `k_resp` + 新随机 24-byte `nonce_resp` + `AAD = "baton-v1-resp|" || e_pub || req_id` 加密响应 JSON，防止响应篡改或跨请求掉包。
6. **安全边界诚实声明**
   - 本协议保证“离开设备 → 经过任意网络/代理 → 到达可控 VPS”全链路加密与防 MITM。
   - VPS 在异步消化时若配置了第三方便宜模型 API，发往模型接口的片段走标准 HTTPS（但内容已经在离开用户电脑前经过本机脱敏过滤器清洗）。

---

## 4. 数据模型（单 SQLite `baton.db`，WAL 模式）

### 4.1 `devices`（设备与现场）
| 列名 | 类型 | 说明 |
|---|---|---|
| `id` | `TEXT PK` | 设备 slug，如 `office-win`、`home-mac`、`gcp-dev` |
| `name` | `TEXT` | 人类可读名称，如“公司台式机” |
| `os` | `TEXT` | `windows` / `darwin` / `linux` |
| `default_client` | `TEXT` | `antigravity` / `cursor` / `mixed` |
| `token_hash` | `TEXT UNIQUE` | 设备 Bearer Token 的 SHA-256 十六进制摘要 |
| `last_seen_at` | `DATETIME` | 最近通信时间 |
| `last_workspace` | `TEXT` | 最近活跃工作区/项目名 |
| `revoked_at` | `DATETIME NULL` | 非空表示已吊销 |
| `created_at` | `DATETIME` | 创建时间 |

### 4.2 `tasks`（任务线 —— 跨设备交接主锚点）
| 列名 | 类型 | 说明 |
|---|---|---|
| `id` | `TEXT PK` | ULID（按时间天然有序） |
| `title` | `TEXT` | 简明任务标题 |
| `project` | `TEXT` | 关联项目/仓库名（支持空值用于跨项目事务） |
| `status` | `TEXT` | `active` / `blocked` / `paused` / `done` / `archived` |
| `goal` | `TEXT` | 任务目标 |
| `current_state` | `TEXT` | 当前做到哪一步（随 checkpoint/digest 刷新） |
| `next_steps` | `TEXT` | JSON 字符串数组：下一步待办 |
| `last_device_id` | `TEXT` | 最后推进该任务的设备 ID |
| `created_at` | `DATETIME` | 创建时间 |
| `updated_at` | `DATETIME` | 最近推进时间 |

### 4.3 `checkpoints`（按时间追加的工作快照）
| 列名 | 类型 | 说明 |
|---|---|---|
| `id` | `TEXT PK` | ULID |
| `task_id` | `TEXT` | 归属任务 ID |
| `device_id` | `TEXT` | 产生快照的设备 ID |
| `client` | `TEXT` | `antigravity` / `cursor` / `manual` |
| `workspace` | `TEXT` | 当时所在目录或项目 |
| `summary` | `TEXT` | 本阶段做了什么 |
| `decisions` | `TEXT` | JSON 数组：拍板的决定 |
| `blockers` | `TEXT` | JSON 数组：遇到的卡点/报错 |
| `artifacts` | `TEXT` | JSON 数组：`{kind, ref, note}`（文件、分支、commit、URL） |
| `created_at` | `DATETIME` | 记录时间 |

### 4.4 `memories`（跨任务长期认知 —— 双时态版本替代）
| 列名 | 类型 | 说明 |
|---|---|---|
| `id` | `TEXT PK` | ULID |
| `kind` | `TEXT` | `preference` / `decision` / `pitfall` / `fact` / `environment` |
| `scope` | `TEXT` | `global` / `project:<name>` / `device:<id>` |
| `content` | `TEXT` | 记忆正文 |
| `source_task_id` | `TEXT` | 可选来源任务 |
| `source_device_id` | `TEXT` | 来源设备 |
| `status` | `TEXT` | `active` / `superseded` / `retracted` |
| `superseded_by` | `TEXT` | 新替代记忆的 ID（保留完整演进史，默认检索排除已替代项） |
| `valid_from` | `DATETIME` | 生效起点 |
| `valid_until` | `DATETIME NULL` | 失效终点（可选） |
| `embedding` | `BLOB NULL` | 可选 float32 小端序向量（未配 Embedding Key 时为空） |
| `created_at` | `DATETIME` | 创建时间 |
| `updated_at` | `DATETIME` | 更新时间 |

### 4.5 `raw_turns`（原始同步增量与降级兜底）
| 列名 | 类型 | 说明 |
|---|---|---|
| `id` | `TEXT PK` | ULID |
| `device_id` | `TEXT` | 来源设备 |
| `source_ide` | `TEXT` | `antigravity` / `cursor` |
| `session_id` | `TEXT` | 本地会话 ID |
| `turn_seq` | `INTEGER` | 会话内递增序号（与前 3 列构成 `UNIQUE` 幂等键） |
| `workspace` | `TEXT` | 工作区路径/仓库名 |
| `git_branch` | `TEXT` | 当时 Git 分支 |
| `changed_files` | `TEXT` | JSON 数组：近期改动文件名（不含文件内容） |
| `user_text` | `TEXT` | 脱敏后的用户输入 |
| `assistant_text` | `TEXT` | 脱敏后的助手结论摘要 |
| `digested_at` | `DATETIME NULL` | 异步消化完成时间 |
| `created_at` | `DATETIME` | 入库时间 |

### 4.6 检索索引（`search_index`）
- 使用 SQLite **FTS5 `tokenize='trigram'`** 覆盖 `tasks`、`checkpoints`、`memories` 与 `raw_turns` 关键文本。
- 查询时在 Go 层将自然语言问句切分为英文词 + 中文 2~3 字切片（去停用词）并按 **OR 放宽 + BM25 排序**，彻底避免整句 `ILIKE` 零命中的问题。
- 若配置了任意 OpenAI 兼容 Embedding API，写入时计算 `embedding` BLOB，检索时内存扫描活跃记录计算余弦相似度并与 FTS5 做 **RRF 融合**。

---

## 5. 无感采集与异步消化器（Digest Worker）

1. **本地无感采集（`baton sync`）**
   - **Antigravity**：按游标增量读取 `<appDataDir>/brain/<conv-id>/.system_generated/logs/transcript.jsonl`，提取 `USER_INPUT` 与助手最终回复摘要，丢弃大段工具输出和文件内容。
   - **Cursor**：在实现 M1 前**先实测本机 Cursor 真实会话落盘路径与结构**，编写确定性增量读取器（并支持配置自定义目录）。
   - **轻量现场**：附带当前目录名、`git branch`、最近改动文件名列表。
   - **本机脱敏**：上传前过滤 OpenAI/DeepSeek/Google/GitHub/AWS 等 Key 前缀、Bearer/JWT、PEM 私钥块、`.env` `SECRET/TOKEN/PASSWORD=` 后半段。
   - **断网续传**：本地 `~/.baton/cursor.db` 或 JSON 游标文件记录每条会话已确认服务端收妥的 `turn_seq`，合盖断网后下次唤醒自动补传，服务端靠 `(device_id, source_ide, session_id, turn_seq)` 幂等去重。
2. **服务端防抖批处理（Digest Worker）**
   - 收到 `sync.turns` 后**立即落盘 `raw_turns` 并更新 FTS5**（确保合盖瞬间不丢记录）。
   - 不每轮调用 LLM：同一 `(device_id, session_id)` **静默 60 秒**（或未消化轮次达到阈值）后触发一次消化。
   - 提示词只携带：该会话未消化的脱敏轮次 + 现存 `active` 任务列表 + 相关 `active` 记忆列表。
   - 模型输出严格 JSON 增量补丁：`upsert_task`、`add_checkpoint`、`upsert_memory`（支持传 `supersedes_id` 自动将旧记忆标为 `superseded`）。
   - **降级兜底**：未配置模型 Key 或上游 API 失败时，标记延迟重试或跳过消化，所有对话仍可通过 FTS5 在 `baton_recall` 中查到原文片段。

---

## 6. 读取体验：热启动简报 + 6 个 MCP 工具

### 热启动（~300 字本地缓存）
- `baton sync` 定期（及每次推送后）通过加密 RPC 拉取最新简报写入 `~/.baton/briefing.md`。
- 内容严格控制在 ~300 中文字以内：最近活跃设备状态 + Top 活跃/阻塞任务（名称、进度、下一步、最后处理设备）+ 最近核心决策/偏好。
- 配合 `docs/agent-rules-snippet.md` 放进 Antigravity / Cursor 全局规则，新开对话即刻获知全局近况。

### 6 个核心 MCP 工具（通过本机 `baton mcp` `stdio` 暴露）
| 工具名 | 作用 |
|---|---|
| `baton_briefing` | 直接向云端拉取最新跨设备近况简报（适合刚连上的远程 SSH 等未运行 `sync` 的环境） |
| `baton_resume_task` | 按 `task_id` 或关键词获取任务完整目标、最近跨设备 Checkpoint 时间线、决策、卡点与文件线索 |
| `baton_recall` | 自然语言跨设备混合检索（FTS5 + 可选向量 RRF），支持按 `device_id`、`project`、`kind`、`since` 过滤 |
| `baton_checkpoint` | 对话中显式记录一个重要里程碑或交接点，立即刷新任务进度 |
| `baton_remember` | 对话中显式记录或修正一条长期偏好/决策/踩坑（支持传入 `supersedes_id` 立即覆盖旧记忆） |
| `baton_forget` | 软撤回写错的记忆或归档/关闭任务 |

---

## 7. 内嵌极简 Web 控制台（仅本机 `baton ui` 访问）

通过 `//go:embed` 打进同一二进制，由 `baton ui` 在 `http://127.0.0.1:7788` 启动，所有接口代理至加密 RPC，公网零暴露：
1. **概览（Overview）**：名下设备卡片（最后上线时间、系统、最后工作区）+ 活跃任务看板。
2. **任务时间线（Task Detail）**：按时间线查看跨设备推进轨迹、决策与文件线索，支持手动改状态/编辑下一步 TODO。
3. **记忆与纠偏（Memories）**：浏览/搜索当前生效与已被替代的历史记忆，支持一键修改、恢复或撤回。
4. **设备与接入（Devices）**：新增/吊销设备 Token，并直接生成可直接复制的 `~/.baton/config.toml` 与 Antigravity/Cursor `mcp.json` 配置片段。

---

## 8. 实施里程碑

| 阶段 | 核心交付 | 验收标准 |
|---|---|---|
| **M1：核心闭环** | `X25519 + XChaCha20-Poly1305` RPC 信道 + SQLite schema/FTS5 + 实测 Antigravity/Cursor 采集器 + 脱敏器 + `baton sync` + `baton mcp`（6 工具）+ 防抖异步消化器 | 在两台不同电脑上配置好同一个测试服务端：机器 A 聊完直接合盖，1 分钟后在机器 B 开新对话直接问“之前在另一台电脑做到哪了”，Agent 能无缝接上且不翻旧账。 |
| **M2：Web + 上 GCP** | 内嵌 4 页极简 Web（`baton ui`）+ `Dockerfile` + `Caddyfile` + GCP `e2-micro` 部署验证 | GCP `e2-micro`（1 GB RAM）稳定运行，容器总内存 < 80 MB；公网仅暴露 `/api/v1/rpc` 与 `/health`；本机浏览器打开 `127.0.0.1:7788` 可管理全部设备与记忆。 |
| **M3：手感打磨** | 可选 OpenAI 兼容 Embedding 混合召回 + `baton backup` 自动备份 + 根据一周真实使用体验微调消化 Prompt 与规则 | 连续日常使用 7 天，彻底告别手动写“复活记忆 Markdown”。 |
