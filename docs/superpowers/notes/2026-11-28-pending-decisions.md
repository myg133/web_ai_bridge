# 待定事项（阻塞于平台契约）

> 本文件记录**因外部契约未定而暂停**的设计决策。
> 契约到位后，按本文逐条落地，避免重新设计。
>
> 更新：2026-11-28

---

## 一、阻塞项：平台配置外置契约

**状态**：等契约。契约设计完成后由用户提供，届时针对契约调整实现。

### 背景

用户考虑把 AI-Bridge 的配置外置到 Rust 平台底座（`/api/config`，
契约 `api-conventions` C9 定义了配置键名规范 + 配置分层，
C10 定义 feature flag 响应）。平台侧契约正在设计中。

### 已完成的现状勘察（不需要重做）

框架侧配置全部来自环境变量，共 7 项：

| 配置 | 当前来源 | 性质 | 归属判断 |
|---|---|---|---|
| `AI_BRIDGE_ADDR` | env | 进程级：监听地址 | 部署工具 |
| `AI_BRIDGE_CHAT_URL` | env | 部署拓扑：agent 服务地址 | 部署工具 |
| `AI_BRIDGE_EMBED_JS` | env | 部署产物：前端文件路径 | 部署工具 |
| `AI_BRIDGE_DEFAULT_TRUST` | env | **站点策略**：新会话默认信任度 | 平台 |
| `AI_BRIDGE_MAX_TRUST` | env | **站点策略**：站点门禁上限 | 平台 |
| `AI_BRIDGE_ALLOWED_ORIGINS` | env | **站点策略**：Origin 白名单 | 平台 |
| `AI_BRIDGE_UPSTREAM_MCP` | env | **站点策略**：后端 MCP 端点列表 | 平台 |

sidecar 侧（`sidecar.yaml`）全部是进程级：`limits.*`（并发/超时）、
`engines.*`（agent 命令行模板）、`work_root`、`upstream_routes`、
`session_retention_hours`。**这些不建议外置** —— 它们是「这个进程怎么跑」，
进数据库会变成「改端口要改库」。

**判据**：`ADDR` / `CHAT_URL` / `EMBED_JS` 是「进程怎么跑」（部署工具），
`*_TRUST` / `ALLOWED_ORIGINS` / `UPSTREAM_MCP` 是「站点允许 AI 做什么」
（可变的业务策略，会想热改而不重启）。

### 契约到位后要回答的问题

1. **配置键空间**：AI-Bridge 的键长什么样？是否按 `siteId` 分键？
   若分键 = 等于提前上多租户（当前 AI-Bridge 是单站点：`Site` 从
   Origin 推断，无多站点配置）。
2. **失败语义**：启动时拉配置失败怎么办？三种选择：
   - fail closed（平台挂了 AI-Bridge 也挂）→ 平台成单点，雪崩
   - fail open（内置默认 + 后台重试）→ 可能短时放宽信任度，安全风险
   - **last-known-good**（缓存上次成功值到磁盘）→ 推荐：安全 + 可用
3. **热加载触发**：平台推送（webhook/SSE）还是 AI-Bridge 轮询？轮询间隔？
   失败时是否保留上一次有效值？
4. **租户模型**：`Site.TenantID` 现在**全仓库零赋值零使用**。
   若启用，必须说清「从哪一刻开始赋值」（启动配置？平台下发？请求上下文？），
   否则永远是死字段。

### 无论契约如何，这一步都不白做（可先做）

把配置读取抽成接口。现在散在 `go/cmd/ai-bridge/main.go` 里直接 `os.Getenv`：

```go
type ConfigSource interface {
    Load(ctx context.Context) (ServerConfig, error)
}
// 实现：
//   EnvSource          现在的行为
//   PlatformSource     平台下发（契约到位后）
//   CachedSource       包一层，实现 last-known-good
```

好处：改成平台下发时**只换一个实现**，不动 `server.NewServer` 的装配。
风险：低（纯重构，现有行为不变）。

### 持久化层的影响

**配置不进 AI-Bridge 的库。** 配置归平台（`/api/config`），
`pkg/store` 只管会话 / run 记录 / 审计 outbox。

因此表设计阶段**不建 site_config 表**。

---

## 二、其他待定（非契约阻塞，但表设计前要定）

### 1. 会话历史是否持久化

现有设计：**内存 + 宿主持久化**（`docs/superpowers/specs/2026-11-26-ai-bridge-design.md`）。
红线之一：会话历史可能含 PII，**不进平台库**。

表设计时需明确：

- 如果 AI-Bridge 自己也持久化会话历史 → 落在 `pkg/store`，与平台库隔离
- 还是继续「宿主持久化」（页面方自己存）→ `pkg/store` 不涉及会话正文

### 2. 审计事件如何出

平台契约 C12 规定审计表固定字段：

```
id / tenant_id / actor_id / action / object_type / object_id /
before / after / ip / user_agent / created_at / prev_hash / hash
```

- `hash = sha256(prev_hash + 规范化事件体)`
- 表只允许 INSERT
- **哈希由平台数据库 SECURITY DEFINER 函数写入** —— AI-Bridge 只能提交事件体

因此 AI-Bridge 侧需要 outbox（记录"待上报事件"），表设计要定：

| 决定 | 选项 |
|---|---|
| outbox 存本地库还是内存 | 本地库（崩溃不丢）vs 内存（简单） |
| 投递方式 | HTTP POST 给平台 ingest / 平台来拉 / 消息队列 |
| 幂等键 | 用 `(action, object_type, object_id, created_at)` 还是自生成 UUID |
| 失败重试 | 指数退避上限？超过上限是丢弃还是死信表？ |

**API 现状**：`pkg/server/observability.go` 的 `Auditor` 接口只有两个方法
（`ToolInvoked` / `TurnFinished`），默认 `slogAuditor` 只记元数据不记 token 与参数。
若要做 outbox，需要扩展这个接口或换实现。

### 3. 管理面边界（调研结论已存）

见 `docs/superpowers/specs/2026-11-28-platform-foundation-research.md`：

- 有状态且活在内存/OS 里的 → AI-Bridge 管（ListRuns / KillRun / Engine 注册表 / 信任度 / 工具目录）
- 持久化且跨系统共享的 → 平台管（认证 / RBAC / 审计存储 / 租户隔离 / 配置分层）

---

## 三、当前代码状态（基线）

| 项 | 状态 |
|---|---|
| 异构 DB 适配层 | ✅ 完成（`pkg/store/{dialect,migrate}`），7 包全绿 |
| 表设计 | 未开始（阻塞于上文的两个决定） |
| 管理面 | 现状：sidecar gRPC 5 方法 + 1 个无鉴权 HTTP `/admin/upstream/resync` |
| 配置外置 | 阻塞于契约 |
| 远端 | `afb1947` |
