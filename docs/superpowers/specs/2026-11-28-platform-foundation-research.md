# 平台底座调研结论（Rust sys_seed）

> 状态：调研已完成，仓库已删除（`.local/sys_seed` 不入库）。
> 集成工作推迟，本文保留**对 AI-Bridge 有约束力的结论**，避免将来重新调研。

## 一、对方是什么

`sys_seed` 是你的 Rust 平台基座，定位 **平台 + 网关**：

| 层 | 内容 |
|---|---|
| API 分组 | `/api/iam` `/api/rbac` `/api/tenant` `/api/org` `/api/config` `/api/audit` `/api/notify` `/api/storage` `/api/tasks` `/api/meta` `/api/oauth` `/api/app` `/api/feature-flags` |
| crate | `platform-core` / `db` / `iam` / `rbac` / `org` / `audit` / `observability` / `storage` / `notify` / `schema` / `server` / ... |
| 迁移 | 66 个 `.up/.down.sql` 成对 |
| 业务挂接 | `extension-points` 的 5 个 Rust trait（`PlatformModule` / `Repository` / `Auditable` / `NotificationSender` / `WorkflowHandler`） |

**它负责横切关注点，不负责业务。** 业务通过 trait 编译进同进程。

## 二、四条对 AI-Bridge 有约束力的结论

### 1. 管理面边界：有状态归我们，持久化归平台

判据：**活在内存/OS 里的 → AI-Bridge 管；持久化且跨系统共享的 → 平台管。**

| 能力 | 归属 | 理由 |
|---|---|---|
| 认证（登录 / MFA / SSO / JWKS） | 平台 | 它的 IAM 完整，重复实现必然漂移 |
| 权限判定（RBAC） | 平台 | 同上 |
| 审计存储与哈希链校验 | 平台 | 契约 C12 要求哈希由数据库函数写入，我们只能提交事件体 |
| 租户隔离 | 平台 | `platform-db` 的 `SET LOCAL` 模型 |
| 配置分层 / feature flag | 平台 | `/api/config` `/api/feature-flags` |
| **Run 生命周期（ListRuns / KillRun）** | **我们** | PID、killGrace 是 OS 层面的 |
| **Engine 注册表** | **我们** | argv 模板、parser 选择是 AI-Bridge 专有 |
| **信任度门禁** | **我们** | 平台无对应概念，是产品核心 |
| **工具目录聚合（页面 + 后端 MCP）** | **我们** | 刚实现，会话级概念 |
| **会话历史** | **我们（内存 + 宿主持久化）** | 可能含 PII，红线禁止进平台库 |

### 2. 三条红线（不可推翻）

1. **不用平台 RBAC 限制"AI 能调用什么工具"** —— 工具能力归信任度 + 业务 token。
   平台 RBAC 只用于"谁能管理控制台"。
2. **不依赖平台 IAM 认证业务用户** —— 嵌入形态 C 的第三方站点无法接平台 IAM，
   这是产品最大卖点。
3. **不把会话历史搬进平台库** —— 内存 + 宿主持久化，可能含 PII。

### 3. 契约缺口（集成前必须先补）

平台契约用**正本/快照**机制：正本在 BA 分支 `contracts/<name>/<version>.md`，
代码分支的 `docs/contracts/` 是只读快照，`scripts/sync-contracts.sh` 生成，CI 强制一致。

已 ratified：

| 契约 | 版本 | 内容 |
|---|---|---|
| `api-conventions` | v3 | C1~C14：API 前缀分组、路径形式、上下文请求头、权限点映射、越权码、错误体、分页、幂等、配置键、审计字段、命名规范、OAuth 例外 |
| `extension-points` | v2 | 5 个 Rust trait + C-1~C-5 |

**缺口：没有"服务间异构"契约。** `api-conventions` 只管 HTTP 约定，
`extension-points` 是 Rust trait（RPITIT 形态，不可用于 trait object），
**都不覆盖「Rust 网关 ↔ Go 服务」这条边界。**

补契约时需要三件事：

- **`/api/aibridge` 前缀**加进 C1 的分配表（现在 AI-Bridge 没有位置）
- **跨语言服务契约**：HTTP + Problem Details / gRPC + protobuf / 消息，三选一
- **审计 ingest 接口**：C12 定了表字段，没定"业务系统怎么把事件送进来"

### 4. 平台没有 gRPC 依赖

平台后端不直接调 sidecar 的 gRPC。要暴露 HTTP 管理端点，或用 Go 单独部署 BFF。

---

## 三、值得借鉴的设计（已用于 AI-Bridge 持久层）

### 1. 租户隔离：不给裸连接 + `SET LOCAL`

```rust
// TenantDb 的公开方法全部要带 RequestContext，
// 裸 PgPool / Transaction 不出现在任何公开签名里 —— 业务代码拿不到，
// 也就绕不过租户条件。
```

**`SET LOCAL` vs `SET` 的坑（原文照录）**：

> 连接池会把连接借出去再还回来。`SET app.tenant_id = 'a'` 事后连接**仍带着 `a`** ——
> 下一个请求借到这条连接时租户是上一个租户 → **串租户**。
> `SET LOCAL` 只在当前事务内有效，事务结束自动失效。
>
> 这条要求是本层**最容易被做错、后果最严重**的一处：
> 一旦用了普通 `SET`，串租户这类 bug **极难复现**（取决于连接池的调度顺序）。

补充细节：用 `set_config('app.tenant_id', $1, true)` 而非字面 `SET LOCAL`，
因为 **`SET` 不接受绑定参数**（`$1` 会变语法错误），而 `set_config` 的
`is_local => true` 与 `SET LOCAL` 语义完全一致。

### 2. 管理面鉴权链顺序

```rust
// ⚠️ 鉴权层必须是外层：authenticate 跑在 require_permission 之前
// 否则鉴权层拿不到用户 → 一律 401（fail closed），永远分不清 403/401
Router::new()
    .merge(read).merge(verify).merge(archive)
    .layer(from_fn_with_state(state, authenticate))
```

权限点分成 `events:read` / `verify:run` / `archive:run` 三档，不是单一 token。

**AI-Bridge 现状差距**：管理面只有一个 Bearer token，**无权限分层、无 TLS、无限流**。

### 3. 审计哈希链（契约 C12）

固定字段：

```
id / tenant_id / actor_id / action / object_type / object_id /
before / after / ip / user_agent / created_at / prev_hash / hash
```

- `hash = sha256(prev_hash + 规范化事件体)`
- 表**只允许 INSERT**，不允许 UPDATE / DELETE（权限层面禁止）
- 哈希由数据库 `SECURITY DEFINER` 函数写入 —— **业务系统不能自己算**

对 AI-Bridge 的含义：我们只能提交"事件体"（action / object_type / object_id /
before / after / actor_id / ip / user_agent），`prev_hash` / `hash` 由平台算。

### 4. 越权响应码口径（契约 C5）

| 场景 | 响应码 | 理由 |
|---|---|---|
| 资源类越权（访问不属于自己的资源） | **404** | 不泄露资源是否存在 |
| 动作类越权（有资源但无操作权限） | **403** | 资源本可见，是操作被拒 |

两类都不得在响应体或 `detail` 中暴露被拒资源的存在性细节。

### 5. 统一错误体（契约 C6，RFC 9457 Problem Details）

```json
{
  "type": "https://errors.base.example/insufficient-permission",
  "title": "Insufficient permission",
  "status": 403,
  "detail": "role lacks order:invoice:approve",
  "instance": "/api/order/invoice/approve",
  "code": "INSUFFICIENT_PERMISSION",
  "trace_id": "01H8X...",
  "params": { "required": "order:invoice:approve" }
}
```

- `code` 是稳定的机器可读错误码（大写+下划线），前端据此做逻辑判断
- `detail` **英文**（面向开发者）；面向用户的中文由前端 i18n 渲染，**后端不拼中文**
- `trace_id` 必带

### 6. 命名与编码（契约 C13）

| 场景 | 约定 |
|---|---|
| JSON 字段 | camelCase |
| 数据库列 | snake_case |
| 时间 | 一律 UTC 存储（`timestamptz`），展示按用户时区 |
| 金额 | 最小单位整数（如分），禁止浮点 |
| 布尔 | JSON 用 `true` / `false`，不用 `0` / `1` |

### 7. 权限点编码（契约 C4）

`module:resource:action`，全小写连字符分隔，允许通配 `order:*`。

在 manifest 声明，平台汇总进注册表；**前端 `can()` 与后端鉴权读同一份注册表**，
不允许各自维护映射。

对 AI-Bridge 管理面的建议命名：`aibridge:run:list` / `aibridge:run:kill` /
`aibridge:config:update` / `aibridge:tool:resync`。

---

## 四、集成时的三个待定问题

1. **管理面挂网关下还是独立暴露？**
   - 挂 `/api/aibridge/*`：认证/权限/审计白拿，但必须遵守 C6 错误体 + C3 上下文，且要等它演进
   - 独立端口（现状 9101）：独立演进不阻塞，但认证要自己实现

   **建议**：现在按 C6/C4/C5/C12 的**词汇表**实现，但独立部署。将来只改部署方式，不改 API 形态。

2. **`Site.TenantID` 从哪一刻开始赋值？**
   现在全仓库零赋值零使用。若启用，必须说清是启动配置、平台下发、还是请求上下文，
   否则永远是个死字段。

3. **权限点：只声明还是自己校验？**
   平台契约 C-5 要求「已登记权限点必须有鉴权调用点」。若 AI-Bridge 自己实现一套，
   将来接网关会出现两套 RBAC 对账不一致。
   **建议**：先只声明权限点（登记到 manifest / 配置），鉴权由网关做。

---

## 五、将来集成时的追问清单

- 若倾向 L3 多租户，先问：**"现在有几个真实客户？"**
- 若想管理端做 schema 驱动，问：**"实时会话列表和 KillRun 按钮怎么用 5 种字段表达？"**
- 若想让 Go 侧自己实现权限校验，问：**"两套 RBAC 怎么对账？为什么不是只声明、由网关校验？"**
