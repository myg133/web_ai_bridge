# 接入 system_seed 平台底座

> 平台地址（本次）：`http://172.25.100.189:8090`
> 契约：`external-module-integration v1`（以 INTEGRATION-GUIDE 为准）

## 前置核查（已验证）

| 检查项 | 结果 |
|---|---|
| 平台根 `/` | 200（前端页面） |
| `/health/live` | 200 |
| `/api/apps/app-0e9cfb36-1211-409d-b945-1efefc4c854a/manifest` | 401 `missing service token`（路由存在、鉴权生效） |
| `/api/config/apps/app-0e9cfb36-1211-409d-b945-1efefc4c854a?...` | 401 `missing bearer token` |
| `/api/audit/ingest` | 401 `missing service token` |
| 假服务令牌 | 401 `invalid service token`（格式被正确解析） |
| `/api/apps` | 401（需要用户 JWT） |

**结论**：平台侧 P0-1~P0-8 已就绪，可以接入。

---

## 一、去平台拿三样东西

接入前必须有这三项，都从平台侧获取：

| 项 | 怎么拿 | 用途 |
|---|---|---|
| **应用已注册** | 平台已分配 `app-0e9cfb36-1211-409d-b945-1efefc4c854a` | manifest 的 appId |
| **服务令牌** | `POST /api/apps/app-0e9cfb36-1211-409d-b945-1efefc4c854a/tokens`（用有 `app-0e9cfb36-1211-409d-b945-1efefc4c854a:config:write` 权限的**用户 JWT**） | 所有出站调用的鉴权 |
| **租户 ID** | 平台租户列表 | 读配置时必填（缺了返回 400） |

### 签发服务令牌

```bash
curl -X POST http://172.25.100.189:8090/api/apps/app-0e9cfb36-1211-409d-b945-1efefc4c854a/tokens \
  -H "Authorization: Bearer <你的用户 JWT>" \
  -H "Content-Type: application/json" \
  -d '{"label":"prod-2026-11"}'
```

```json
{"token": "sat.app-0e9cfb36-1211-409d-b945-1efefc4c854a.k3Xq9A.7f2c...", "tokenId": "k3Xq9A", "appId": "app-0e9cfb36-1211-409d-b945-1efefc4c854a"}
```

> ⚠️ `token` **只出现一次**，平台只存摘要。丢了只能吊销重发。

---

## 二、AI-Bridge 侧配置

### 必需（platform 模式）

```bash
# 开关：默认 env，改为 platform 才启用平台托管
AIBRIDGE_CONFIG_SOURCE=platform

# 平台地址
PLATFORM_BASE_URL=http://172.25.100.189:8090

# 服务令牌（sat.…）—— 不是用户 JWT
PLATFORM_SERVICE_TOKEN=sat.app-0e9cfb36-1211-409d-b945-1efefc4c854a.k3Xq9A.7f2c...

# 租户 ID —— 平台不猜，必须显式给
AIBRIDGE_APP_ID=app-0e9cfb36-1211-409d-b945-1efefc4c854a
AIBRIDGE_TENANT_ID=aibridge
```

### 可选

```bash
# 本地快照路径（平台不可用时用上次配置启动）
# 默认 aibridge-config-snapshot.json（当前工作目录）
AIBRIDGE_CONFIG_SNAPSHOT=/var/lib/ai-bridge/config-snapshot.json
```

**为什么必须配快照路径**：不配的话快照落在 CWD，容器里 CWD 可能是临时目录，
重启后快照丢失 → 平台抖一下服务就起不来（fail closed）。

### 部署拓扑（**保留环境变量**，平台不管）

```bash
AI_BRIDGE_ADDR=:8080
AI_BRIDGE_CHAT_URL=http://127.0.0.1:9100/chat/turn
AI_BRIDGE_EMBED_JS=/app/dist/embed.js
AI_BRIDGE_UPSTREAM_MCP='[{"name":"erp","url":"http://erp/mcp","prefix":"erp"}]'
```

**为什么这些不进平台**：它们是「这个进程怎么跑」。进数据库会变成
「改端口要改库」，运维上更糟。

### 平台托管后失效的三个变量

配了 `AIBRIDGE_CONFIG_SOURCE=platform` 之后，以下三项**被平台值覆盖**：

| 变量 | 改由 |
|---|---|
| `AI_BRIDGE_MAX_TRUST` | `app.app-0e9cfb36-1211-409d-b945-1efefc4c854a.maxTrustLevel` |
| `AI_BRIDGE_DEFAULT_TRUST` | `app.app-0e9cfb36-1211-409d-b945-1efefc4c854a.defaultTrustLevel` |
| `AI_BRIDGE_ALLOWED_ORIGINS` | `app.app-0e9cfb36-1211-409d-b945-1efefc4c854a.allowedOrigins` |

留着无害（平台没配该项时仍会用 env 值兜底），但**不要指望它生效** ——
以平台值为准。

---

## 三、推送并激活 manifest

manifest 由代码生成（保证 contentHash 稳定），用 CLI 推送。

```bash
export PLATFORM_BASE_URL=http://172.25.100.189:8090
export PLATFORM_SERVICE_TOKEN='sat.app-0e9cfb36-1211-409d-b945-1efefc4c854a.k3Xq9A.7f2c...'

cd go

# 1. 先本地校验 + 打印 contentHash（不推送）
go run ./cmd/platform-cli manifest push \
  --version 1.0.0 \
  --runtime-url http://172.25.100.189:8090 \
  --dry-run

# 2. 真实推送
go run ./cmd/platform-cli manifest push \
  --version 1.0.0 \
  --runtime-url http://172.25.100.189:8090

# 3. 激活（必须激活，配置键才可读写）
go run ./cmd/platform-cli manifest activate --version 1.0.0

# 4. 确认
go run ./cmd/platform-cli manifest status
```

### 三个必须注意的点

**1. 推送返回 200 也可能失败**

平台对内容错误**不返回 4xx**，而是 `200 + action: "app.manifest.reject"`。
CLI 会检查 `action` 并在失败时退出码 1 —— **看输出，不要只看有没有报错**。

**2. 不激活，配置键不可读写**

激活前写读配置都会返回 `400 CONFIG_KEY_NOT_REGISTERED`。

**3. `--runtime-url` 填什么**

因为我们是 `outbound-only`（平台没有入站签名，不会来调我们），
这个值**平台不会真的去访问**。但 schema 要求 `kind=remote` 必须有合法 URL。
填平台的地址或任意合法 URL 即可。

---

## 四、启动 AI-Bridge

```bash
AIBRIDGE_CONFIG_SOURCE=platform \
PLATFORM_BASE_URL=http://172.25.100.189:8090 \
PLATFORM_SERVICE_TOKEN='sat.app-0e9cfb36-1211-409d-b945-1efefc4c854a.' \
AIBRIDGE_TENANT_ID=qingchuan \
AIBRIDGE_CONFIG_SNAPSHOT=/var/lib/ai-bridge/config-snapshot.json \
AI_BRIDGE_ADDR=:8080 \
AI_BRIDGE_CHAT_URL=http://127.0.0.1:9100/chat/turn \
./ai-bridge
```

启动日志应该看到：

```
level=INFO msg="config loaded" source=platform tenantId=aibridge maxTrust=trust(3)
level=INFO msg="config source: platform" baseURL=http://172.25.100.189:8090 ...
level=INFO msg="upstream mcp configured" ...
level=INFO msg="ai-bridge listening" addr=:8080
```

随后事件长轮询自动启动（`config.changed` 会触发立即刷新）。

### 失败时的行为（fail closed）

| 情况 | 行为 |
|---|---|
| 缺 `PLATFORM_SERVICE_TOKEN` | 启动失败，错误明确 |
| 缺 `AIBRIDGE_TENANT_ID` | 启动失败（服务令牌读配置必须带租户） |
| 平台不可达 + **有**快照 | 用快照启动，日志警告 `config frozen` |
| 平台不可达 + **无**快照 | **启动失败**（不能静默用内置默认值 —— 那会让门禁悄悄放宽） |

---

## 五、当前能力的真实状态

| 能力 | manifest 已声明 | 实际可用 | 说明 |
|---|---|---|---|
| `manifest` | ✅ | ✅ | 推送/激活/查询已验证 |
| `config` | ✅ | ✅ | 读租户级配置 + 快照 + TTL 缓存 + 304 |
| `events` | ✅ | ✅ | 长轮询 `config.changed` |
| `admin-ui` | ✅ | ✅ | 平台渲染（我们零前端代码） |
| **`audit.management`** | ✅ | ❌ **未接线** | outbox 与投递器已实现并有 16 项测试，但**还没接进 main 进程** |
| `proxy.http` / `identity` | ❌ 未声明 | — | 平台无运行时 |

### ⚠️ 审计能力的缺口

`pkg/audit` 已完成（outbox 表 + 投递器 + 重试策略），但 `cmd/ai-bridge/main.go`
里**没有初始化它** —— 缺三样东西：

1. **数据库**（outbox 需要持久化）—— 目前主进程根本没连 DB
2. **migration 执行**（建 outbox 表）
3. **Dispatcher 启动**（后台循环投递）

按契约「声明了却用不好，比不声明更糟」，接入前应二选一：

- **A**：暂时从 manifest 里去掉 `audit.management`（诚实，但管理操作无审计）
- **B**：把审计接线做掉（需要引入 DB 配置 + 启动流程）

---

## 六、验收自检清单（INTEGRATION-GUIDE §10）

逐条跑，每条都要有证据：

- [ ] `PUT /manifest` → `action = app.manifest.publish`，`issues` 无 Error
- [ ] `POST /manifest/activate` 成功
- [ ] `GET /manifest` 的 version 与激活一致
- [ ] 服务令牌 `GET /api/config/apps/app-0e9cfb36-1211-409d-b945-1efefc4c854a?tenantId=<tid>` 能看到 `source=default`
- [ ] 服务令牌 `GET .../users/{userId}?tenantId=<tid>`（可选，我们不读用户级）
- [ ] 服务令牌 `PUT` 配置返回 **403**（确认我们没走错路 —— 写入只经平台 UI）
- [ ] 写一条 `scope=user`（本人）成功（用用户 JWT，验证平台侧）
- [ ] `POST /api/audit/ingest` → `accepted`；重复 → `duplicates`（**审计接线后才可验**）
- [ ] 改租户配置 → `GET /events` 在 `wait` 内收到 `config.changed`
- [ ] `POST /api/rbac/evaluate` 有/无权限分别 true/false
- [ ] 吊销令牌后请求返回 401
- [ ] A 应用令牌打 B 应用路径返回 403

### 手工验证命令

```bash
BASE=http://172.25.100.189:8090
SAT='sat.aibridge....'

# 读配置（服务令牌，必须带 tenantId）
curl -s "$BASE/api/config/apps/app-0e9cfb36-1211-409d-b945-1efefc4c854a?scope=effective&tenantId=aibridge" \
  -H "Authorization: Bearer $SAT" | jq .

# 写配置应被拒（403）
curl -s -o /dev/null -w "%{http_code}\n" -X PUT "$BASE/api/config/apps/app-0e9cfb36-1211-409d-b945-1efefc4c854a" \
  -H "Authorization: Bearer $SAT" -H 'Content-Type: application/json' \
  -d '{"scope":"tenant","entries":[]}'

# 事件长轮询（25s 挂起）
curl -s "$BASE/api/apps/app-0e9cfb36-1211-409d-b945-1efefc4c854a/events?wait=5" -H "Authorization: Bearer $SAT"

# 权限判定
curl -s -X POST "$BASE/api/rbac/evaluate" \
  -H "Authorization: Bearer $SAT" -H 'Content-Type: application/json' \
  -d '{"tenantId":"qingchuan","userId":"u_1","permission":"aibridge:config:read"}'
```

---

## 七、不接平台时的回归验证

平台集成是**可选增强**，任何时候都应能退回独立部署：

```bash
# 不设任何 PLATFORM_* / AIBRIDGE_CONFIG_SOURCE
unset AIBRIDGE_CONFIG_SOURCE PLATFORM_BASE_URL PLATFORM_SERVICE_TOKEN AIBRIDGE_TENANT_ID
./ai-bridge
```

期望日志：`config loaded source=env tenantId=""`，功能完整。

这条由测试守护：`TestServerStartsWithoutPlatform` / `TestStoreIsOptional`。
