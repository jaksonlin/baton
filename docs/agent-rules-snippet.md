# Baton 全局 Agent 规则片段（用于 Antigravity / Cursor 全局规则）

> 建议在实现 M1 后，将以下精简规则贴入 Antigravity 全局规则与 Cursor User Rules：

```markdown
## 跨设备连续记忆（Baton）
- 开启新任务或用户提到“之前做的 / 另一台电脑 / 换设备继续 / 接着上次”时：
  1. 优先读取本机 `~/.baton/briefing.md` 获取最近跨设备近况（若不存在或需最新状态，调用 MCP 工具 `baton_briefing`）。
  2. 确认要续接某个具体任务后，调用 `baton_resume_task` 拉取完整的跨设备进展、已拍板决策与文件线索。
  3. 需要查历史细节、踩坑或过往结论时，调用 `baton_recall` 检索。
- 当你在本轮完成关键里程碑、定位到重要坑点、做出方案取舍，或用户明确要求记住偏好/纠正过时结论时：
  - 主动调用 `baton_checkpoint` 或 `baton_remember`（纠正旧结论时传入 `supersedes_id` 替代旧记忆）。
```
