# 平台接入实施规划

> 目标：把 AI-Bridge 接入 Rust 平台底座（`external-module-integration v1`）。
>
> **前提约束**：平台集成是**可选增强**。不接入时必须功能完整
>（已由 `TestServerStartsWithoutPlatform` / `TestStoreIsOptional` 锁定）。
>
> 契约来源：`sys_seed` 分支 `demand` 的
> `contracts/external-module-integration/{v1.md,INTEGRATION-GUIDE.md}`
> ⚠️ **以 INTEGRATION-GUIDE.md 为准** —— 它标注了哪些已实现，
> 契约正文有若干尚未实现的形态（HMAC 入站签名、proxy.http、manifest Pull）。

---

## 零、已确定的口径

| 项 | 决定 |
|---|---|
| `tenantId` | 环境变量 `AIBRIDGE_TENANT_ID`（平台创建租户后注入） |
| 配置写入 | **我们不做** —— 写入只经平台 UI（服务令牌写配置返回 403） |
| 配置读取 | 服务令牌 + `GET /api/config/apps/aibridge?scope=effective&tenantId=` |
| 入站端点 | **我们不做** —— 平台无 HMAC 签名头，全部走我们出站调用 |
| 管理页 | 平台渲染（`admin-ui`），我们只写 manifest `admin` 段 |
| 能力声明 | `["manifest", "config", "admin-ui", "events", "audit.management"]` |

**关键推论**：全部出站 → 不需要实现验签中间件、不需要暴露 `/internal/events`、
不需要 `proxy.http`。接入成本比契约 v1.md 描述的低很多。

---

## 进度（2026-11-29）

| 阶段 | 状态 | 提交 |
|---|---|---|
| P0 基础贯穿（tenantId + 配置抽象） | ✅ 完成 | `91d9691` |
| P1 manifest 与配置模型 | ✅ 完成 | `0714cb8` |
| P2 审计 outbox | ✅ 完成 | `9bda1df` |
| P3 配置托管（读 + 快照 + 轮询） | ✅ 完成 | `42acba7` |
| P4 事件长轮询 | ✅ 完成 | `9567be7` |
| P5 admin-ui | ⏸ 仅 manifest 段已声明，平台侧渲染 | — |
| P6 验收 | ⏸ 需真实平台联调 | — |

**P5 / P6 未做**的原因：P5 的页面由平台渲染（我们零前端代码，
manifest 段已在 P1 里写好），实际效果只能在平台上看到；
P6 是 12 项联调自检，需要真实的平台实例与服务令牌。

不接平台的能力已用测试锁定：
`TestServerStartsWithoutPlatform` / `TestStoreIsOptional`
（P0–P4 全部完成后仍通过）。

---

## 一、阶段划分与依赖

```
P0 基础贯穿（tenantId + 配置抽象）        ← 无平台依赖，纯重构
  ├──────────────────────┬─────────────────────┐
  ▼                      ▼                     ▼
P1 manifest           P2 审计 outbox       （可并行）
  │  （定义配置模型）        │
  ▼                      │
P3 配置托管（读+快照+轮询）  │
  │                      │
  ▼                      ▼
P4 事件长轮询           P5 验收
  │
  ▼
P5 admin-ui（manifest 段，无前端代码）
```

依赖说明：

- **P1 必须先于 P3**：配置键必须先在 manifest 声明并 `activate`，
  否则读写都返回 `CONFIG_KEY_NOT_REGISTERED`
- **P2 独立于 P1/P3**：审计只需 `tenantId` + 服务令牌，不依赖 manifest 激活
- **P4 依赖 P1**：事件订阅要 appId 已注册

---

## 二、P0：基础贯穿（tenantId + 配置抽象）

**目标**：让 `tenantId` 成为一等概念，把配置读取抽成接口。
**不依赖平台**，可立即做。纯重构，现有行为不变。

### 交付物

1. **`core.ConversationSession` 加 `TenantID` 字段**

   顺带解决 `core.Site.TenantID` 那个一直零赋值的死字段：
   `Site.TenantID` 从 env 读入并透传到会话。

2. **会话键从 `siteID|userID` → `tenantID|siteID|userID`**

   现状 `hub.active` 是 `map[string]string`，键为 `"siteID|userID"`。
   加租户前缀后同一 `siteId` 在不同租户下不串。

3. **`ConfigSource` 接口 + `EnvSource` 实现**

   ```go
   // pkg/config/source.go
   type ConfigSource interface {
       Load(ctx context.Context) (ServerConfig, error)
       // 变更通知（EnvSource 返回 nil channel，表示"无变更"）
       Watch() <-chan struct{}
   }
   ```

   把散在 `cmd/ai-bridge/main.go` 里的 7 个 `os.Getenv` 收进 `EnvSource`。

### 验收

- `go test ./...` 全绿（现有测试不改）
- 新增：同一 `siteId+userId` 在**不同 tenantId** 下得到不同会话
- 新增：不设 `AIBRIDGE_TENANT_ID` 时用默认值（空串或 `default`），行为与现在一致

### 风险

会话键变更影响 `hub.active` 的全部读写。需要确认没有其他代码硬编码 `"|"` 拼接。

---

## 三、P1：manifest 与配置模型

**目标**：定义配置模型并推到平台。

### 交付物

1. **`manifest.json`**（照 `examples/manifest.aibridge.json`）
   - `id: aibridge`、`version`、`contract: "1.0"`
   - `capabilities`：5 项
   - `config`：三个 descriptor
     - `app.aibridge.maxTrustLevel`（enum：guide/assist/act，scopes platform+tenant）
     - `app.aibridge.defaultTrustLevel`（enum：guide/assist，scopes platform+tenant）
     - `app.aibridge.allowedOrigins`（stringList，scopes platform+tenant）
   - `admin`：一个 `placement: app` 页，两个 `form` 区块（信任策略 / 来源白名单）
   - `errorCodes`：`AIBRIDGE_ORIGIN_NOT_ALLOWED`
2. **`contentHash` 计算**：规范化 JSON（键排序、无多余空白）的 SHA-256
3. **推送工具**：`cmd/platform-cli`（或 shell 脚本）实现
   - `PUT /api/apps/aibridge/manifest`
   - `POST /api/apps/aibridge/manifest/activate`
   - `GET /api/apps/aibridge/manifest`（确认生效版本）

### 关键注意（契约明写的坑）

- 推送**不会**因 manifest 有问题返回 4xx —— 返回 `200` + `action: "app.manifest.reject"` + `issues`。
  **必须读 `action`**，不能只看状态码。
- 同 `version` 不同 `contentHash` → `409 MANIFEST_VERSION_CONFLICT`
- 同 `contentHash` 重复提交 → 幂等 200

### 验收

- `action == "app.manifest.publish"`，`issues` 无 Error
- `activate` 成功，`GET /manifest` 返回的 version 一致
- 服务令牌 `GET /api/config/apps/aibridge?tenantId=<tid>` 能看到 `source=default` 的三项

---

## 四、P2：审计 outbox

**目标**：业务管理事件进平台审计链（`audit.management`）。
**最独立** —— 不依赖 manifest 激活，不依赖配置托管。

### 交付物

1. **表结构**（契约 §8.2 给了完整 SQL，改用我们的方言层）

   ```sql
   CREATE TABLE aibridge_audit_outbox (
     event_id        TEXT PRIMARY KEY,
     tenant_id       TEXT NOT NULL,
     payload         TEXT NOT NULL,        -- PG 用 JSONB
     created_at      TIMESTAMP NOT NULL,
     attempts        INTEGER NOT NULL DEFAULT 0,
     next_attempt_at TIMESTAMP NOT NULL,
     delivered_at    TIMESTAMP,
     last_error      TEXT
   );
   -- 部分索引：WHERE delivered_at IS NULL
   ```

   **方言差异**：PG 用 `JSONB` + `timestamptz`，SQLite 用 `TEXT`。
   需要给 `dialect.Dialect` 加 `JSONType()` 方法。

2. **投递器**
   - 批量 ≤100（超过整批 400）
   - `eventId` 幂等 → 平台返回 `duplicates` 视为成功
   - **`500 AUDIT_SINK_UNAVAILABLE` 必须重试**，不能吞
   - 指数退避：1s → 2s → 4s …上限 5 分钟，**10 次进死信**
   - `429 RATE_LIMITED` 也要退避重试
   - 4xx（除 429）→ 不重试，直接死信（配置/实现错误）

3. **敏感键过滤**
   - 子串匹配（大小写不敏感）：`token`、`password`、`secret`、`authorization`、
     `cookie`、`accesskey`、`privatekey`、`credential`
   - **在写入 outbox 之前**过滤（不要指望平台兜）
   - `before`/`after` 含敏感键 → 该条不发（我们自己丢，避免整条进 `rejected`）

4. **事件构造**
   - `action` 用 `<resource>.<verb>`（如 `run.kill`、`site.update`）
   - `eventId` 全局唯一
   - `result` 只 `success`/`failure`；`failure` 必须带 `errorCode`
   - `changedKeys` ≤200

5. **接入点**：扩展 `Auditor` 接口或新增实现
   - 管理操作（`KillRun` / `UpdateConfig` / `upstream resync`）必须入 outbox
   - 现有 `ToolInvoked` / `TurnFinished` 是**高频低价值**事件 →
     默认**不进审计链**（采样或关闭），避免打爆配额（600/分钟）

### 验收

- sqlite 与 pg 两种方言都能建表 + 写入 + 投递
- 重复投递同一 `eventId` → 平台返回 `duplicates`，我们标记已投递
- 模拟 500 → 重试；模拟 11 次失败 → 进死信
- 含 `userToken` 的 `before` 被我们自己拦下，不发出去

---

## 五、P3：配置托管（读 + 快照 + 轮询）

**目标**：配置从平台读，替代环境变量。

### 交付物

1. **`PlatformSource` 实现 `ConfigSource`**
   - `GET /api/config/apps/aibridge?scope=effective&tenantId=<tid>`
   - 服务令牌
   - 解析 `items[]` 为 `ServerConfig`

2. **本地快照**（契约 §9.6 六条规则，逐条实现）

   ```
   1. 启动读本地快照（磁盘 JSON，含 revision / etag / 全量值 / 校验和）
   2. 拉平台成功 → 原子替换快照并应用
   3. 拉取失败 → 用快照继续启动，进入"配置冻结"
   4. 无快照且拉取失败 → 启动失败（fail closed）
   5. 运行期 30s 轮询（If-None-Match，304 不做事）
   6. 单键缺失 → 用 descriptor 默认值；默认值也没有 → 启动失败
   ```

3. **TTL 跟随平台**
   - 响应头 `x-base-config-ttl`（10–300 秒，默认 120）
   - 缓存有效期用它，不硬编码

4. **`CachedSource`**：包一层 `PlatformSource`，实现 last-known-good

5. **迁移**：`EnvSource` → `PlatformSource` 的开关
   - `AIBRIDGE_CONFIG_SOURCE=env|platform`（默认 `env`，向后兼容）
   - `platform` 时 `AIBRIDGE_TENANT_ID` 必填，否则启动失败

### 关键注意

- **快照原子替换**：写临时文件 + rename，避免半写状态
- **无快照 + 拉取失败 = 启动失败**（契约硬要求），不能静默降级
- `304` 时**不更新** TTL 计时？—— 契约没说，我的判断：**应该更新**
  （304 意味着平台侧 revision 未变，缓存仍有效）

### 验收

- 有快照 + 平台不可用 → 启动成功，用快照值
- 无快照 + 平台不可用 → 启动失败，错误信息明确
- 配置变更 → 30s 内（或事件触发）生效
- 304 处理正确（不重新解析、不重写快照）

---

## 六、P4：事件长轮询

**目标**：配置变更立即生效（加速信号，非正确性保证）。

### 交付物

1. **长轮询客户端**
   - `GET /api/apps/aibridge/events?wait=25&since=<lastEventId>`
   - 服务令牌
   - 200 → 处理；204 → 立即重新挂起（超时无事件）
   - 记 `lastEventId` 用于续传
2. **事件处理**
   - `config.changed` / `config.user.changed` → 触发 P3 的立即拉取
   - **未知类型 → 忽略并正常返回**（契约要求，不能报错）
   - **不处理** `app.disabled` / `key.rotated` 等（平台无触发点，别写逻辑）
3. **多副本提示写进文档**：事件总线是进程内的，轮询可能落在没事件的实例上。
   **每个副本独立轮询**，不能假设广播。

### 验收

- 改租户配置 → `wait` 内收到 `config.changed`
- 断线重连用 `since` 续传，不丢事件
- 未知事件类型不崩

---

## 七、P5：admin-ui

**目标**：平台渲染管理页，**我们零前端代码**。

### 交付物

1. manifest `admin` 段（P1 已含）
2. i18n 资源（`labelKey` / `descriptionKey` 对应的翻译）
3. **不做**：会话列表 / KillRun 按钮 —— 需要 `proxy` 数据源，
   而平台无入站签名（§12「未实现」）

### 验收

- 平台管理页能看到两个配置表单
- 保存后进审计（平台侧完成）
- `profile` 页（如声明）只显示 `userEditable` 项 —— 我们的三项都是 `false`，故只做 `app` 页

---

## 八、P6：验收

### 契约测试（INTEGRATION-GUIDE §10 自检清单，12 项）

- [ ] `PUT /manifest` 返回 `action = app.manifest.publish`
- [ ] `POST /manifest/activate` 成功
- [ ] `GET /manifest` version 一致
- [ ] 服务令牌读配置能看到 `source=default`
- [ ] 服务令牌读用户级配置
- [ ] 服务令牌 `PUT` 配置返回 403（确认我们没走错路）
- [ ] 写 `scope=user`（本人）成功
- [ ] `audit/ingest` accepted；再来一次进 duplicates
- [ ] 改租户配置 → `wait` 内收到 `config.changed`
- [ ] `rbac/evaluate` 有/无权限分别 true/false
- [ ] 吊销令牌后 401
- [ ] A 应用令牌打 B 应用路径 → 403

### 不退化验证

- [ ] `TestServerStartsWithoutPlatform` 仍通过
- [ ] `TestStoreIsOptional` 仍通过
- [ ] 不设任何平台 env → 完全独立运行（现有 demo/live 可用）

---

## 九、明确不做

| 项 | 理由 |
|---|---|
| 配置**写入**端点 | 契约：写入只经平台 UI（服务令牌写返回 403） |
| 入站 HMAC 验签中间件 | 平台无签名头，无入站链路 |
| `POST /internal/events` | 用长轮询替代 |
| `proxy.http` / `identity` / `authorization` | 平台无运行时，声明了也无用 |
| 管理页的会话列表 / KillRun | 依赖 `proxy` 数据源，同上 |
| 平台库 | 红线：会话历史可能含 PII，不进平台库 |
| 用平台 RBAC 限制"AI 能调什么工具" | 红线：工具能力归信任度 |

---

## 十、开放问题（开工前需确认）

| # | 问题 | 影响 | 我的建议 |
|---|---|---|---|
| 1 | `upstreamMCP` 配置要不要托管到平台 | 它是数组+对象的复杂结构，契约 schema 子集（深度≤4、无 oneOf）能否表达 | 先留 env。投产后再评估 |
| 2 | `ADDR` / `CHAT_URL` / `EMBED_JS` 是否保留 env | 它们是"部署拓扑"不是"应用配置" | 保留。需与平台方确认验收口径 |
| 3 | 会话历史的持久化边界 | 现在内存 + 宿主持久化 | 本期不动，`pkg/store` 只做 outbox |
| 4 | 审计是否覆盖工具调用 | 高频（可能上千/分钟），配额 600/分钟 | 默认不覆盖，只覆盖管理操作 |
| 5 | 配置变更后已存在的会话如何处理 | 会话级信任度可能被新门禁压低 | 新门禁 < 会话信任度时 clamp 并通知（已有 `clampTrust` 逻辑） |
