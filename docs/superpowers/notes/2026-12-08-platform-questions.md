# 需平台方确认的问题清单

> 来源：AI-Bridge 接入真实联调（2026-12-08）
> 平台：`http://172.25.100.189:8090`，appId `aibridge-anchnet`，tenantId `aibridge`
> 契约：`external-module-integration v1`
>
> 每条都附**实测证据**，便于定位。按影响排序。

---

## 🔴 P0：影响我方功能正确性

### 1. ETag 不随配置变更递增

**证据**：

```
改配置前: revision=1, etag=W/"1", maxTrustLevel=act     (source=default)
改配置后: revision=1, etag=W/"1", maxTrustLevel=assist  (source=tenant)

GET /api/config/apps/{appId}?scope=effective&tenantId=aibridge
  If-None-Match: W/"1"  →  304   ← 尽管内容已经变了
```

同一个 `ETag` / `revision` 对应了两份不同内容。

**为什么严重**：契约 §9.6 说「运行期默认 30s 轮询（If-None-Match），304 不做事」，
并说「事件是加速信号，忽略事件也能靠 TTL 收敛」。
但 ETag 不可信时，**304 会让客户端永远读不到新配置**，TTL 兜底完全失效。

**我方的应对**（已实现）：收到 `config.changed` 事件时设置标志，
下一次拉取**无视 TTL 与 ETag 强制全量**。

**需要确认**：

- 这是 bug 还是预期语义？如果是预期，`revision` 到底代表什么（配置版本？还是别的维度）？
- 如果是 bug，能否修复为「内容变更即递增 revision 与 ETag」？
- 如果不能修复，请在契约里明确「**不要依赖 ETag 判断配置是否变更，必须以事件为准**」——
  否则其他接入方会重踩。

---

### 2. 契约 §8.1 未标必填、平台实现必填的字段

**证据**（两次投递被拒）：

```
第一次: 422 Failed to deserialize the JSON body into the target type:
        events[0].actor: missing

补齐 actor 后: 422 Failed to deserialize the JSON body into the target type:
        events[0]: missing field `traceId` at line 1 column 396
```

契约 §8.1 的示例里有 `actor` 与 `traceId`，但正文没写「必填」。

**我方现状**：已在本地校验里拦住，并自动补：
- `actor.userId`：系统调用补成 `system:<module>`
- `traceId`：自动生成 `AIB<随机>`

**需要确认**：

- `actor` 的完整必填字段是哪些？（`type` + `userId` 都必填？）
- 系统调用的 `actor.userId` 有没有规定格式？我用的是 `system:aibridge-anchnet`
- `traceId` 有无格式/长度要求？平台是否与自身的链路 ID 关联？
- 审计 ingest 的**完整必填字段清单**能否给出（契约里散落在示例中）？

---

### 3. 审计 ingest 的 422 响应契约里没有

**证据**：字段缺失时返回 `422`，但契约 §5 的错误码表里没有 422。

**影响**：我方投递器按「4xx（除 429）立即进死信」处理，
所以这类事件会**直接丢弃**，没有重试机会。对「补字段后就能成功」的情况是浪费。

**需要确认**：

- 422 是正式约定还是实现细节？
- 422 应该视为「不可重试」（我的处理）还是「修好后可重试」？
- 能否在契约错误码表里补上 `422 AUDIT_EVENT_INVALID`？

---

## 🟡 P1：契约与实现不一致，建议修契约

### 4. 权限点 `module` 段不等于 appId

**证据**：

```
应用 id  = aibridge-anchnet
权限点   = aibridge:config:read   ← module 段是 aibridge，不是 appId
菜单 perm = aibridge:config:read
```

契约 §6 写的是「`module:resource:action`；应用 id 作为 module 段」，
§13.2 的 admin 示例也用 `<module>:config:read`。

**我方现状**：新增 `PLATFORM_PERMISSION_PREFIX` 配置项跟随平台现状。

**需要确认**：

- 权限点 module 段**是否必须**等于 appId？（契约说必须，实现不是）
- 如果是平台 bug，修复后我方的 `aibridge:...` 权限点会失效 —— 请提前告知
- 如果不是 bug，请在契约里改成「module 段由平台分配，不强制等于 appId」

---

### 5. `runtime.routes` 传 `null` 被拒

**证据**：

```
422 Failed to deserialize the JSON body into the target type:
    manifest.runtime.routes: invalid type: null, expected a sequence
```

契约的 JSON Schema 里 `routes` 未列入 `required`，但平台的 Rust 反序列化要求是 sequence。

**我方现状**：`Manifest.Normalize()` 把所有 nil 切片归一化成 `[]`。

**需要确认**：

- 这是否也适用于 `capabilities` / `permissions` / `menus` / `errorCodes` / `dependencies`？
  （我都归一化了，但想知道是否都是必须）
- 建议在 `manifest.schema.json` 里给这些数组加 `"default": []`，
  或明确写入「所有数组字段必须显式给出，不可省略」

---

### 6. `revision` 在配置与事件里类型不一致

**证据**：

```json
// GET /api/config/apps/{appId}
{"revision": 1, "items": [...]}          ← 数字

// GET /api/apps/{appId}/events
{"revision": "13", "type": "config.changed"}   ← 字符串
```

**影响**：客户端写死任一类型都会在另一处解码失败
（我方实测：`cannot unmarshal number into Go struct field .revision of type string`）。

**需要确认**：能否统一类型？若不能，请在契约里标注各自类型。

---

## 🟢 P2：需要信息 / 待平台侧就绪

### 7. i18n 翻译资源如何提供

**矛盾**：

- 契约 §9.4：「翻译资源随应用注册（`i18n` 段）提供，缺失 key 时回退到 key 本身并告警」
- 但 `manifest.schema.json` **没有 `i18n` 字段**，且 `additionalProperties: false`

**我方现状**：descriptor 用 `labelKey: "aibridge.config.maxTrustLevel.label"`，
`admin.fields[].label` 直接用中文（管理页表单可正常显示中文）。

**需要确认**：

- 管理页上 descriptor 的 `labelKey` 会显示成什么？（原始 key 还是有地方配翻译？）
- 若要提供翻译，走哪条路：放宽 schema 支持 `i18n` 段？平台侧单独上传？
- 或者：接受 `admin` 段里的中文字面量，descriptor 的 `labelKey` 仅作标识？

---

### 8. 权限点对账时机

契约 §6 说「manifest 声明；启动对账；不一致即失败」。

**需要确认**：

- 对账发生在 `manifest activate` 时，还是平台**进程启动**时？
- 若平台侧已存在同名权限点但 `type` 不同（`menu` vs `button`），会失败吗？
- 我方声明了 `config:read`(menu) 与 `config:write`(button)，是否与平台预置的一致？

---

### 9. 平台是否需要 `baseUrl` 可达

我方声明 `reachability: outbound-only`、`eventDelivery: long-poll`、`routes: []`，
`runtime.baseUrl` 填的是平台自己的地址（`http://172.25.100.189:8090`），
因为 AI-Bridge 侧没有平台可达的地址。

**需要确认**：

- 这个形态是否被平台接受（已验证 activate 成功，但想确认不会被后台任务探测）
- 平台是否会因为 `baseUrl` 不可达（或指向自己）而做健康检查、告警、或降级？

---

### 10. 多副本部署下的事件语义

契约 §9.10 说「webhook 不广播，每个副本必须独立轮询」。
我方用长轮询，每个副本各自轮询。

**需要确认**：

- `events` 配额（1200/分钟/应用）是按**应用**计还是按**副本**计？
  若按应用计，10 个副本 × `wait=25` ≈ 24 次/分钟，仍远低于配额，但想知道精确口径
- `since` 游标被淘汰后的行为（契约说「返回最旧的一条，避免永久卡住」）——
  这意味着可能丢事件，我方靠 TTL 兜底，但**如果 ETag 也失效（见 P0-1）**，
  丢事件就等于丢配置更新。**这两条叠加是本轮最大的风险点**。

---

## 附：已验证正常的部分（无需回复）

| 项 | 结果 |
|---|---|
| manifest 推送 / 激活 / 查询 | ✅ `publish` → `activate`（previous 正确） |
| 配置读取（服务令牌 + tenantId） | ✅ 返回 `source=default/tenant`，`x-base-config-ttl: 120` |
| 缺 `tenantId` | ✅ 返回 `400 CONFIG_TARGET_INVALID` |
| 服务令牌写配置 | ✅ `403 INSUFFICIENT_PERMISSION`（service tokens cannot write） |
| 事件长轮询 | ✅ `wait=5` → 5.15s → `204`；改配置后收到 `config.changed` |
| 审计投递 | ✅ `accepted`；重发进 `duplicates`（幂等正确） |
| 错误体格式 | ✅ 标准 ProblemDetails，含 `code` / `trace_id` |
| 鉴权前置 | ✅ 先鉴权再校验参数（假令牌时报 invalid token 而非缺参数） |

---

## 建议的回复优先级

如果时间有限，**只看 P0 的 3 条**：

1. **ETag 不递增**（决定我们能否可靠拿到配置更新）
2. **审计必填字段清单**（避免其他接入方反复试错）
3. **422 的语义**（决定事件该重试还是丢弃）

P1/P2 可以后续确认，不阻塞当前运行。
