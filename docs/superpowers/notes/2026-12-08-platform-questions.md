# 需平台方确认的问题清单（v4，2026-12-08 晚更新）

> **状态**：契约（文档）与平台（实现）都已对齐我方 P0 反馈。
> 剩余仅 2 项小问题（openapi 类型标注、缺版本发现端点），不阻塞接入。

> 契约已改为平台侧托管：`/contracts/external-module/v1/`（含 JSON 索引与全部文件）
> 索引端点：`GET /contracts/external-module/v1/` → `{version, contract, baseUrl, files[{path,sha256,size}]}`
>
> 本版基于**最新契约**（`v1.md` + `schema/*` + `openapi/*` + `examples/go-hello-module`）重新核对。

---

## ✅ 已解决（契约 2026-12-08 修订，无需回复）

| # | 我已提的问题 | 契约的回应 |
|---|---|---|
| P0-1 | ETag 不随配置变更递增 | ✅ 改为**内容摘要**；并把「收到事件必须无视 TTL/ETag 全量拉取」写成硬要求 |
| P0-2 | `actor`/`traceId` 必填但未标 | ✅ §8.1 补全必填字段清单，含系统调用格式 `system:<appId>` |
| P0-3 | 422 语义不明 | ✅ 明确「字段问题不可自动重试；修正后可重试，eventId 不变仍幂等」 |
| P1-4 | 权限点 module ≠ appId | ✅ §6 改为强制 `= appId`，并明确「声明成 aibridge:config:* 不会获得授权」 |
| P1-5 | `routes: null` 被 422 | ✅ schema 给 `routes`/`dependencies`/`errorCodes` 加 `"default": []` |
| P2-7 | i18n 怎么提供 | ✅ 纠正为「平台不托管文案，应用自行提供」 |
| — | revision 两种类型 | ✅ 明确：配置读响应是**整数**、事件/审计是**不透明字符串**，不可跨端比较 |


| # | 原问题 | 结论 |
|---|---|---|
| 1 | 应用怎么创建 | `POST /api/apps` 新增可选 `moduleId`，填了自动生成 `0.1.0` 草稿（manifest + config，无 runtime），补 runtime 后 activate 即可 |
| 2 | i18n 资源怎么提供 | 契约已纠正为「**平台不托管文案，由应用自行提供**」—— `admin.fields[].label` 直接用中文字面量是对的 |
| 3 | 审计哪些字段必填 | `schema/audit-event.schema.json` 明确 `required` 含 `actor`（`type`+`userId`）与 `traceId`；我方实现已对齐 |
| 4 | 422 是否存在 | `openapi/platform-api.yaml` 已定义 `422: Problem` |
| 5 | `routes` 能否省略 | 官方示例 `examples/go-hello-module/manifest.json` 用 `"routes": []` —— 我方 `Normalize()` 把 nil 归一成 `[]`，正确 |
| 6 | `config.type` 支持哪些 | schema 九种含 `stringList`，我方三个配置项（enum/enum/stringList）全部合法 |

---

## 🟡 剩余 2 项小问题（不阻塞）

### A. openapi 的 revision 类型仍是 string

**契约正文**（v1.md §8.4 / §9.6）明确：

> 审计事件里的 `revision` 是**不透明字符串**……它与 §9.6 配置读响应里的**整数**
> `revision` 不是同一类型。

**但 openapi 仍写着 string**（sha 未变，仍是 `84891d59…`）：

```yaml
# openapi/platform-api.openapi.yaml:231-233
required: [revision, items]
properties:
  revision: { type: string, example: 't:42' }    ← 实际是 integer
```

**实测确认**平台返回整数：`{"revision": 0, "etag": "...", "items": [...]}`。

**影响**：按 openapi 生成客户端代码会得到 `string`，解析时失败
（我方踩过：`cannot unmarshal number into Go struct field .revision of type string`）。
我方已用宽容解析绕过。

**请求**：openapi 里配置读接口的 `revision` 改为 `type: integer`。

### B. 缺契约版本发现端点

平台目前只有 `/contracts/external-module/v1/` 是 JSON 索引。
其他路径（`/v2/`、`/latest/`、`/contracts/external-module/`）全被 SPA catch-all
接管，返回 `index.html` 且 HTTP 200。

**后果**：接入方无法程序化判断"平台当前分发的是哪个版本"，升级只能人工比对。

**请求**：提供 `GET /contracts/external-module/index.json`，返回类似：

```json
{
  "contract": "external-module-integration",
  "stable": "v1",
  "versions": [
    { "version": "v1", "index": "/contracts/external-module/v1/", "releasedAt": "2026-12-08" }
  ]
}
```

这样 `tools/check-contract.sh` 就能自动发现新版本（现在必须人工传 `--version v2`）。

---

## ✅ 最新一轮实现对齐验证（2026-12-08 晚）

你说"改的是实现，参数已加到 body 里"——实测确认：

```json
GET /api/config/apps/aibridge-anchnet?scope=effective&tenantId=aibridge
{
  "etag": "W/\"4dd1f07f039b0d7f\"",     ← 现在在 body 里（契约示例要求的字段）
  "items": [ ... ],
  "revision": 0                          ← 整数
}
```

验证行为：

| 动作 | 结果 |
|---|---|
| 用 body 的 etag 作 `If-None-Match` | `304` ✅ |
| 用错误 etag（`W/"deadbeef"`） | `200` + 完整内容 ✅ |

**revision 是 0** —— 说明平台进程重启过，印证契约「revision 是进程内计数、
重启归零、不可跨重启比较」。我方实现只把它当诊断记录，不做比较 ✅。

**我方无需改代码**：解析已按"优先 body、回退 header"实现，两种形态都兼容。

## （历史）P0 问题，已在契约修订中解决

### 1. `revision` 与 `ETag` 未随配置变更递增 —— 与契约明确矛盾

**契约怎么说**：

> v1.md §9.6：`revision` 按 `(appId, tenantId, userId)` **单调递增**；`If-None-Match` 返回 304
> v1.md §9.6 第 5 条：运行期默认 30s 轮询（`If-None-Match`），304 不做事
> v1.md §9.10：`config.changed` → **立即拉取（带 If-None-Match）**
> v1.md §9.12 P0-4 状态：`ETag/304` ✅ 已实现

**实测**：

```
改配置前: revision=1, etag=W/"1", maxTrustLevel=act     (source=default)
改配置后: revision=1, etag=W/"1", maxTrustLevel=assist  (source=tenant)

GET ?scope=effective&tenantId=aibridge
  If-None-Match: W/"1"  →  304   ← 内容已变，仍返回 304
```

**后果**：严格按契约实现（§9.10「带 If-None-Match 立即拉取」）的客户端
**永远读不到新配置**，且 §9.6「TTL 兜底」也失效（TTL 到期后仍带旧 ETag → 304）。

**我方当前的应对（重要，可能影响其他接入方）**：收到 `config.changed` 时
**无视 TTL 与 ETag 强制全量拉取**。这偏离了 §9.10 的指引，但在当前实现下是唯一可行方案。

**请确认**：

1. 这是 bug 还是预期？若预期，`revision` 到底代表什么维度（manifest 版本？而不是配置版本？）
2. 若修复，我会改回按 §9.10 带 `If-None-Match`（更省流量）
3. **若确定不修复，请改契约 §9.6/§9.10**：明确「不得依赖 ETag/304 判断配置变更，
   收到 `config.changed` 必须无条件全量拉取」—— 否则其他接入方必然踩坑

---

### 2. `revision` 的 JSON 类型：契约说 string，实现返回 number

**契约怎么说**：

```yaml
# openapi/platform-api.yaml:231-233
required: [revision, items]
properties:
  revision: { type: string, example: 't:42' }
```

**实测**：

```json
GET /api/config/apps/aibridge-anchnet?scope=effective&tenantId=aibridge
{"items":[...],"revision":1}        ← number，不是 "t:42"
```

而**事件**里的 `revision` 确实是字符串：

```json
{"id":"...","type":"config.changed","revision":"13"}   ← string
```

**影响**：按 openapi 声明 `revision string` 的客户端会在配置接口直接解码失败
（我方实测：`cannot unmarshal number into Go struct field .revision of type string`）。
同一概念在两个端点用两种类型，客户端必须写宽容解析。

**请确认**：统一为 `string`（按 openapi）还是 `number`？还是保持现状并在契约里标注差异？

---

### 3. 权限点的 `module` 段不等于 appId —— 与契约和官方示例矛盾

**契约怎么说**（§6）：

> 编码 `module:resource:action`；**应用 id 作为 module 段**

**官方示例**（`examples/go-hello-module/manifest.json`）：

```json
"id": "hello",
"permissions": ["hello:config:read", "hello:config:write"]   ← module 段 = appId
```

**我们的平台实例**：

```
appId    = aibridge-anchnet
权限点   = aibridge:config:read        ← module 段是 aibridge，不是 appId
菜单 perm = aibridge:config:read
```

**请确认**：

- 平台实例上这个应用的权限点是否建错了（应为 `aibridge-anchnet:config:read`）？
- 若是，修正后我方需同步改 `PLATFORM_PERMISSION_PREFIX`（当前跟随平台现状设为 `aibridge`）
- **修正会让我方已声明的 `aibridge:...` 权限点失效**，请协同上线（或说明可接受的过渡方式）
- 若平台有意允许 module 段 ≠ appId，请改契约 §6 措辞并说明何时发生

---

## 🟡 P1：语义待明确

### 4. 422 的可重试语义

`openapi` 已定义 422，但没说明**接入方应该怎么处理**。

我方当前按「4xx（除 429）→ 不可重试，立即进死信」处理。
但对「字段缺失」这类 422，补上字段后重试是能成功的 —— 直接丢弃等于浪费。

**请确认**：422 属于哪一类？

- 不可重试（内容永久错误）→ 我们维持现状
- 可重试（修好客户端后会成功）→ 我们改为退避重试

建议在契约 §5 里给 422 加一句处理指引。

### 5. `If-None-Match` 的弱验证器支持

我方回传平台给的 `ETag` 原值（实测是 `W/"1"` 弱验证器），平台正确处理（304）。

**请确认这是正式约定**（我方没问题，只是希望写入契约，便于其他接入方对齐）。

### 6. `outbound-only` 下 `baseUrl` 的用途

我方声明：

```json
"runtime": {
  "kind": "remote",
  "baseUrl": "http://172.25.100.189:8090",   // 填的是平台自己的地址
  "reachability": "outbound-only",
  "eventDelivery": "long-poll",
  "routes": []
}
```

因为 AI-Bridge 侧没有平台可达的地址，`baseUrl` 只能填占位值。

**请确认**：

- 平台是否会**后台探测** `baseUrl`（健康检查 / 告警 / 降级）？已验证 activate 成功，但想确认无后续任务
- `outbound-only` 时 `baseUrl` 是否可以不填或填任意占位值？schema 里 `kind=remote` 要求合法 URL

---

## 🟢 P2：信息类

### 7. 多副本的事件配额与游标淘汰

- `events` 配额 `1200/分钟/应用` —— 是按**应用**还是按**副本**计？
  （我方每副本独立轮询 `wait=25`，10 副本约 24 次/分钟，不会超，但想确认口径）
- `since` 游标被淘汰时「返回最旧的一条」（§6）→ 意味着**可能漏事件**。
  若同时 `ETag` 也不可靠（P0-1），漏事件就等于丢配置更新。
  **这两条叠加是当前最大的可靠性风险**，请一并评估。

### 8. 配置变更的审计由谁产生

契约 §8.4 说配置写入进审计主链，且是「**平台侧完成**」（不依赖 `audit.management`）。
我方确认理解正确：**我们不需要上报配置变更事件**，只需上报自己的管理操作
（如 `upstream.resync`）。请确认。

### 9. 能力缺依赖的处理差异

CHANGELOG「仍存在的差异」表里写：

> 能力缺依赖：契约「禁用能力、不阻断」；实现报 Error → 版本 `rejected`

我方声明的 5 个能力依赖都满足（`admin-ui`/`events` 依赖 `config`，已声明），
不受影响。仅确认这条差异对我们是无害的。

---

## 附：本次联调已验证正常的项（无需回复）

| 项 | 证据 |
|---|---|
| 契约分发端点 | `GET /contracts/external-module/v1/` 返回 JSON 索引（含 sha256/size），可据此校验完整性 |
| manifest 推送 / 激活 / 查询 | `publish` → `activate`（`previous` 正确） |
| 配置读取（服务令牌 + tenantId） | `x-base-config-ttl: 120`、`ETag: W/"1"`、`Cache-Control: private` |
| 缺 tenantId | `400 CONFIG_TARGET_INVALID` |
| 服务令牌写配置 | `403 INSUFFICIENT_PERMISSION`（service tokens cannot write） |
| 事件长轮询 | `wait=5` → 5.15s → `204`；改配置后收到 `config.changed` |
| 审计投递 + 幂等 | `accepted`；重发进 `duplicates` |
| 错误体 | 标准 ProblemDetails，含 `code` + `trace_id` |
| 鉴权前置 | 先鉴权再校验参数 |

---

## 建议回复优先级

**只需 P0 三条**即可让当前接入稳定：

1. **ETag/revision 不递增** —— 决定我们能否按契约实现（现在被迫偏离 §9.10）
2. **revision 的 JSON 类型** —— 决定客户端能否按 openapi 写
3. **权限点 module 段** —— 决定我们的权限点是否要重命名（涉及平台侧数据修正）

P1/P2 不阻塞当前运行，可在下一轮对齐。
