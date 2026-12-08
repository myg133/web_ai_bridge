# AI-Bridge 接入 system_seed：平台侧需求清单

> 接入方：AI-Bridge（Go，独立服务）
> 平台：`http://172.25.100.189:8090`
> 契约：`external-module-integration v1`（以 INTEGRATION-GUIDE 为准）
>
> 我方已完成：manifest 生成与推送、配置读取（服务令牌 + 快照 + TTL + 304）、
> 事件长轮询、租户维度贯穿、信任度策略热替换。审计 outbox 已实现待接线。

---

## 一、必须提供（缺一项即无法接入）

| # | 项 | 规格/示例 | 用途 |
|---|---|---|---|
| 1 | **应用已注册** | `appId = aibridge` | 所有路径与配置键前缀 |
| 2 | **服务令牌** | `sat.aibridge.<tokenId>.<secret>` | 我方**出站**调用鉴权（manifest / config 读 / events / audit） |
| 3 | **租户 ID** | 如 `qingchuan` | 服务令牌读配置时**必填**，缺了平台返回 `400 CONFIG_TARGET_INVALID` |
| 4 | **一个管理员账号** | 拥有 `aibridge:config:write` | 后续在平台 UI 改配置（我方只读，不写） |

### 服务令牌的签发方式（我方按指南理解，请确认）

```http
POST /api/apps/aibridge/tokens
Authorization: Bearer <有 aibridge:config:write 的用户 JWT>
Content-Type: application/json

{"label": "prod-2026-11"}
```

期望响应：`{"token":"sat.aibridge.k3Xq9A.7f2c...","tokenId":"k3Xq9A","appId":"aibridge"}`

---

## 二、需要确认的问题（按影响排序）

### 🔴 阻塞级

**Q1. 应用 `aibridge` 怎么创建？**

我只找到 `GET /api/apps`（401，需用户 JWT），没找到创建应用的端点。
- 是平台 UI 手工创建？
- 还是有 API（`POST /api/apps`）？
- 创建时是否需要我提供 manifest 才能建？

**Q2. i18n 翻译资源怎么提供？**

矛盾点：
- 契约 §9.4 说「翻译资源随应用注册（`i18n` 段）提供，缺失 key 时回退到 key 本身并告警」
- 但 `manifest.schema.json` **没有 `i18n` 字段**，且 `additionalProperties: false`

我方 manifest 现状：

```json
"config": {
  "app.aibridge.maxTrustLevel": {
    "labelKey": "aibridge.config.maxTrustLevel.label",
    ...
  }
}
```

后果：管理页很可能显示 `aibridge.config.maxTrustLevel.label` 这样的原始 key，
而不是「最高信任度」。

选项（请指示）：
- (a) 平台支持 manifest 里加 `i18n` 段（需放宽 schema）
- (b) 翻译走平台侧单独上传
- (c) 直接用中文字面量填 `labelKey`（不推荐，但最简单）
- (d) 接受显示原始 key（不阻塞接入）

**Q3. 权限点对账在什么时候？**

我方 manifest 声明两个权限点：
```
aibridge:config:read    (menu)
aibridge:config:write   (button)
```

契约 §6 说「manifest 声明；启动对账；不一致即失败」。
请确认：
- 对账发生在 `manifest activate` 时，还是平台启动时？
- 若平台侧已预先创建了同名权限点但 `type` 不同（menu vs button），会失败吗？

### 🟡 影响正确性

**Q4. `contentHash` 平台是否独立校验？**

我方算法：manifest 规范化 JSON（键排序、无空白、UTF-8）的 SHA-256，
格式 `sha256:<hex>`。

契约说「平台不校验 hash 是否算对」，只用它做幂等键。但若平台**也**计算一遍
用于去重，算法不同会导致「内容相同却重复建版本」。

请确认平台的 hash 算法（键排序规则、是否含 `contentHash` 字段自身、空白处理）。

**Q5. 配置返回值的编码**

我方解析逻辑（容错实现）：
- enum：接受字符串 `"act"`（也接受数字 `3`）
- stringList：接受数组 `["https://a.com"]`（也接受单个字符串）

请确认平台实际返回形态，尤其是空列表：`[]` 还是 `null`？

**Q6. `ETag` 格式**

我方用 `If-None-Match: <ETag 原值>` 回传。契约示例是 `W/"42"`。
请确认：
- 弱验证器（`W/`）是否会被平台接受？
- `revision` 变化但内容相同时，ETag 会变吗？

**Q7. `x-base-config-ttl` 的取值范围**

指南说 10–300 秒，默认 120。我方会把越界值收敛到该范围。
请确认这是平台保证，还是可能返回更大值（我方收敛后会导致回源频率高于平台预期）。

### 🟢 能力确认

**Q8. `runtime.reachability = "outbound-only"` 是否被接受？**

我方**不暴露任何入站端点**（平台当前没有 HMAC 签名头，
`INTEGRATION-GUIDE §12` 也未实现），因此：

```json
"runtime": {
  "kind": "remote",
  "baseUrl": "http://172.25.100.189:8090",
  "reachability": "outbound-only",
  "eventDelivery": "long-poll",
  "businessPath": "none",
  "routes": []
}
```

请确认：
- 这个形态能通过校验吗？
- `baseUrl` 填平台自己的地址（因为我方无可达地址）是否可接受？

**Q9. `admin-ui`（PageRenderer）是否就绪？**

我方 manifest 声明了 `admin` 段（一个 `placement: app` 页，两个 `form` 区块，
数据源均为 `config`）。请确认平台侧能渲染。

若 PageRenderer 尚未就绪，我方可以先去掉 `admin-ui` 能力（不阻塞 config）。

**Q10. 事件长轮询的限流影响**

配额：`events` 1200/分钟/应用。

我方每个副本**独立轮询**（契约要求：webhook 不广播，关键数据靠 TTL 收敛），
`wait=25` → 每副本每分钟约 2.4 次。10 副本约 24 次/分钟，远低于配额。

请确认这个用法没问题，以及 `since` 游标被淘汰后的行为
（指南说「返回最旧的一条，避免永久卡住」）。

**Q11. 审计 `eventId` 格式有无要求？**

我方会生成形如 `aibridge-<uuid>` 的唯一 ID。契约只要求「全局唯一」。
请确认：
- 有无格式/长度限制？
- 是否有 TTL（我方 outbox 会重试最多 10 次、退避至 5 分钟）

---

## 三、我方义务（便于你们评估边界）

| 项 | 我方承诺 |
|---|---|
| 网络方向 | **只做出站**。不暴露 `/api/aibridge/*`、不实现 `/internal/events` |
| 配置写入 | **不做**。写入只经平台 UI（服务令牌写配置应返回 403，我方会验证） |
| 配置读取 | 租户级（`?scope=effective&tenantId=`），不读用户级 |
| 审计范围 | 只报**管理事件**（kill run、改上游配置等）。工具调用/对话回合是高频事件，**不入链**（配额 600/分钟会打爆） |
| 会话历史 | **不进平台库**（可能含 PII，设计红线） |
| 身份认证 | 不接平台 IAM 认证业务用户（嵌入第三方站点无法接平台 IAM，产品红线） |
| 能力声明 | `manifest` / `config` / `events` / `audit.management` / `admin-ui`。**不声明** `identity` / `authorization` / `proxy.http` / `audit.business` / `observability` |
| 失败语义 | 平台不可达 + 有本地快照 → 用快照启动（配置冻结）；**无快照 → 启动失败**（不静默用默认值） |

---

## 四、我方交付物（接入时提交）

| 物 | 内容 |
|---|---|
| manifest | 由代码生成（保证 contentHash 稳定），通过 `PUT /api/apps/aibridge/manifest` 推送 |
| 版本 | 首次 `1.0.0`，`contract: "1.0"` |
| 配置项 | `app.aibridge.maxTrustLevel` / `defaultTrustLevel` / `allowedOrigins`（全部 `scopes: [platform, tenant]`、`userEditable: false`） |
| errorCodes | `AIBRIDGE_ORIGIN_NOT_ALLOWED`(403) / `AIBRIDGE_TRUST_INSUFFICIENT`(403) / `AIBRIDGE_SESSION_NOT_FOUND`(404) |
| 健康检查 | `/healthz`（不查依赖）、`/readyz`（依赖就绪，失败 503） |

> 注：`/healthz` 与 `/readyz` 我方目前只有 `/healthz`，`/readyz` 待补
> （不阻塞配置托管，但清单里要求；如需要我优先补上）。

---

## 五、我方还需内部完成的事（不需要你们配合）

1. **审计投递接线** —— outbox 与投递器已实现，需接入主进程（DB 初始化 + migration + 后台循环）
2. **`/readyz` 端点** —— 当前只有 `/healthz`
3. **运行期门禁热替换已验证**，`allowedOrigins` 热替换不做（需重建 WS handler，重启即可）

---

## 六、联调顺序建议

```
1. 平台创建应用 aibridge + 签发服务令牌 + 给出租户 ID   ← 阻塞点
2. 我方推送 manifest（先 --dry-run 看 contentHash）      ← 需 Q1/Q3 确认
3. 激活版本                                              ← 需 Q3 确认
4. 验证配置读取：GET /api/config/apps/aibridge?tenantId=<tid>
5. 验证事件：改一条租户配置 → 观察长轮询是否收到 config.changed
6. 验证审计：接线后跑 ingest
7. 12 项自检清单逐条过
```

**最关键的两个前置**：Q1（应用怎么创建）、Q2（i18n 怎么落地）。
这两项定了，其余可以边联调边解决。
