# Changelog

本项目遵循 [SemVer](https://semver.org/lang/zh-CN/)。
Go 模块与 JS 包版本号保持同步。

---

## [0.1.0] — 2026-11-29

首个可独立运行、无需平台底座即可使用的版本。

### 核心能力

- **MCP 服务端**：外部 agent（pi / codex）作为 stdio MCP 客户端接入，
  框架本身零 LLM 耦合。
- **三种前端形态**：
  - A 声明式（React / Vue / Svelte 的 `<AiTool>`）
  - B DOM 挂载（老项目，原子原语 `click` / `fill` / `select`）
  - C 外链嵌入（`embed.js`，一行 script）
- **信任度分级**（guide / assist / act）：三道防线 ——
  工具自声明 `minTrust`（取 max(声明, 推断)）、`Catalog` 过滤、`Executor` 强制校验。
  页面工具与后端工具一视同仁。
- **sidecar 进程管理**：两层接口 —— 调用面 HTTP+SSE，管理面 gRPC。
  agent 会话 id = 框架 `Turn.SessionID`，sidecar 无状态。

### 持久化

- 异构 DB 适配层（`pkg/store`）：**SQLite + PostgreSQL 同一份代码**。
  方言抽象 8 处真实差异（自增主键 / `now()` / 布尔 / 时间戳 / 占位符 /
  UPSERT / 连接数 / 并发写能力），不抽象 SQL 语义。
- 迁移执行器：迁移是 Go 代码（才能拼方言），版本记录在 `schema_migrations`，
  每版本独立事务，失败不留半截 schema。
- SQLite 驱动用 `modernc.org/sqlite`（纯 Go 无 cgo），v1.59.0
  （更高版本要求 Go 1.26）。

### 可观测性

- 审计：`Auditor` 接口（`ToolInvoked` / `TurnFinished`），默认写 slog，
  只记元数据不记 token 与参数内容。
- 指标：`/metrics` JSON 快照。
- 前端日志上报通道（`client.log`），页面内可查看。

### 生产化（sidecar）

- **退出时杀光所有 run**（`KillAll`）：先于 HTTP/gRPC 关闭，预算 = `killGrace + 3s`。
- **崩溃后清理孤儿**：run 启动写 `run.json`（含 PID），正常退出删除；
  下次启动扫描并对存活 PID 发 kill。Windows 走 `OpenProcess`（`Signal(0)` 不可用）。
- **run goroutine 双层 recover**：外层 `defer m.finish` panic 会泄漏并发配额。
- **会话目录生命周期**：按 mtime 删超期目录（默认 7 天），启动 + 每小时各一次。
  有活动 run / 有 `run.json` / 保留期内 / 顶层普通文件一律跳过。

### 后端 MCP 工具接入

- 框架启动时聚合外部 MCP 端点（`pkg/upstream`），按前缀注册为服务端工具，
  调用转发回去。**工具表只有一个来源：框架** —— sidecar 只做纯转发。
- 信任度解析优先级：上游 `_meta["aiBridge/minTrust"]` → 配置 `defaultMinTrust`
  → `TrustAct`（服务端默认最严格）；`trustCap` 是**下限抬升**，不降低声明值。
- `POST /admin/upstream/resync` 刷新上游工具表（先移除该前缀再重拉）。

### 修复的重要缺陷

- `Inbound.TrustLevel` 曾声明为 `string`，前端发数字导致**整条消息 decode 失败
  被静默丢弃** —— 表现为「点授权按钮完全没反应」，长期未定位。
- `Catalog.Expose` 曾**只对页面工具做信任度过滤**，服务端工具不过滤 ——
  guide 档能看到并调用 act 级的后端写操作。
- `ToolHost.defineTool` 幂等语义无法区分「同一持有者重渲染」与「另一持有者首次注册」，
  导致两个组件声明同名工具时先卸载的一方连坐。新增 `acquireTool`。
- pi 默认挂载 `read`/`bash`/`edit`/`write`，网页助手场景下会去翻本地文件系统。
  现强制 `defaultTools: []`。
- `mcp-proxy` 曾不转发 `tools/list_changed`，信任度调整后 agent 拿不到新工具。
- 回合 goroutine 缺 `recover`，一个用户 panic 会带崩整个框架进程。
- sidecar 曾在工具表上做**第二套合并逻辑**，与框架过滤不一致导致信任度越权。

### 前端

- **Markdown 渲染**（自研，不引三方库）：标题 / 强调 / 代码块 / 链接 / 列表 /
  引用 / 分隔线 / **表格**（含对齐、单元格行内语法、列数不匹配补空）。
  先转义再生成标签，`javascript:` / `data:` / `vbscript:` 链接一律拒绝。
- **`@ai-bridge/lifecycle`**：框架无关的桥接层。react / svelte / vue / embed
  都基于它，不再各写一遍「连接 + 工具注册 + dispose 顺序 + 状态跟踪」。
- 会话持久化：`sessionId` → localStorage（跨标签页共享），
  `clientId` → sessionStorage（每标签页独立）。
- 页面路由：工具调用按 `pageId` **精确投递**（不广播，避免多标签页串台）；
  会话级事件（`chat.delta` / `trust.changed`）广播到该会话所有连接。

### 已知限制

- **Windows 上优雅关闭难以触发**：`taskkill /F` 是 SIGKILL，会跳过 shutdown 逻辑。
  靠启动自检（P1）兜底。
- 管理面 gRPC 只有单一 Bearer token，**无权限分层、无 TLS、无限流**；
  跨机器暴露前必须加密与限流。
- `codex` 引擎的 parser 已实现，但 MCP 配置未实测。
- 多副本部署时会话不共享（会话在内存）。

### 未包含

- 平台底座（Rust）集成。设计已调研并记录于
  `docs/superpowers/specs/2026-11-28-platform-foundation-research.md`，
  接入契约已发布（`external-module-integration`），**尚未开始实现**。
- 配置外置、租户隔离落库、审计 outbox 投递。

### 测试规模

| 层 | 数量 |
|---|---|
| Go（agent / core / server / store / upstream） | 7 包 |
| sidecar | 8 包 |
| JS（core / lifecycle / dom / embed / react / svelte / vue） | 272 |
| Python（参考实现） | 13 |
