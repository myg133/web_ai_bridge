# 后端 MCP 工具接入

> 场景：系统前端的工具不足以支持某些业务操作（下单、查库存、改工单），
> 后端有自己的 MCP 端点。怎么让 AI 用上它们，且**仍受信任度门禁约束**？

---

## 一、两种场景的区别

| 场景 | 工具在哪执行 | 适合 | 信任度 |
|---|---|---|---|
| **前端原生工具** | 浏览器（业务函数） | 页面内的语义化动作 | ✅ 完整 |
| **后端 MCP 工具** | 你的后端服务 | 跨系统操作、纯服务端逻辑 | ✅ 完整（本文重点） |

两者对 agent 是**同一份工具表** —— agent 侧只配置一个 MCP 端点。

---

## 二、前端原生工具（形态 A / 声明式）

系统开发时就声明好，不需要 AI 猜 DOM：

```svelte
<AiTool
  ai={ai}
  name="order.submit"
  description="提交订单。仅当 SKU、数量都已填好且用户明确要求提交时调用。"
  inputSchema={{
    type: 'object',
    properties: {
      sku: { type: 'string', description: '商品编码，如 A-106' },
      qty: { type: 'number', description: '数量' },
    },
    required: ['sku', 'qty'],
  }}
  minTrust={3}
  onInvoke={async ({ sku, qty }) => {
    const r = await api.createOrder({ sku, qty });   // 直接走业务函数
    return { ok: true, data: { orderId: r.id } };
  }}
/>
```

**为什么比"让 AI 猜 DOM"高效得多**：

| 方式 | AI 看到的 | 成本 |
|---|---|---|
| 原子原语 | `click(h5)` `fill(h3, "10")` | 先 `read_page` 找 handle，再组合 5 步，每步都可能错 |
| **声明式工具** | `order.submit({sku, qty})` | **一步到位**，参数有 schema 约束 |

### minTrust 怎么定

| 值 | 含义 | 例 |
|---|---|---|
| `1` guide | 只读，无副作用 | 查询、统计 |
| `2` assist | 改本地状态，不发请求 | 填表、切 tab |
| `3` act | 产生外部副作用 | 下单、删除、支付 |

服务端取 `max(你声明的, 按 annotations 推断的)` —— **前端不能降低要求**。

---

## 三、后端 MCP 工具

### 架构：sidecar 收口，不直连

```
agent (pi/codex)
  │  stdio MCP：唯一端点 "aibridge"
  ▼
sidecar mcp-proxy（纯转发，不做工具表合并）
  ▼
框架 /mcp/{session}
  ├─ 页面工具   ← 浏览器 WS
  └─ erp.* 工具 ← 后端 MCP（框架聚合后加前缀）
```

**工具表只有一个来源：框架。**

这是踩过坑后的设计。最初让 sidecar 自己拉各上游 `tools/list` 再合并，
结果 **guide 档能调 act 级的后端工具** —— 因为 sidecar 不知道会话信任度，
拉的是上游全量表。信任度门禁只存在于框架，所以工具表必须由框架唯一出，
sidecar 只做纯转发。

**为什么不直接给 agent 配第二个 MCP server**：

```json
// ❌ 这样会让后端工具绕过信任度门禁
{ "mcpServers": {
    "aibridge": { ... },
    "erp": { "command": "erp-mcp-server" }   // order.create 不经授权就能调
}}
```

收到 sidecar 一个端点后，所有调用都经框架校验。

### 配置（三步）

**1. 启动框架时声明上游**

```bash
AI_BRIDGE_UPSTREAM_MCP='[
  {"name":"erp","url":"http://erp.internal/mcp","prefix":"erp",
   "trustCap":3,"defaultMinTrust":3,"timeout":"30s"}
]' ./ai-bridge
```

框架启动时拉取 `tools/list`，按前缀注册成服务端工具：

```
level=INFO msg="upstream mcp configured" count=1 names=[erp]
level=INFO msg="upstream mcp synced" upstream=erp tools=2 prefix=erp
```

**2. sidecar 侧声明路由**（每会话的 `mcp.json` 由 sidecar 生成，无需手写）

```yaml
# sidecar.yaml
server:
  framework_mcp_base: "http://localhost:8080"
  upstream_routes:
    - name: erp
      url: "http://erp.internal/mcp"
      prefix: "erp"
```

生成的 `mcp.json` 里 sidecar 会自动追加 `--route`：

```
sidecar mcp-proxy --session <id> \
  --upstream http://localhost:8080/mcp/<id> \
  --route name=erp,url=http://erp.internal/mcp,prefix=erp
```

**3. 后端在工具描述里声明信任度**

```json
{
  "name": "create_order",
  "description": "在 ERP 创建订单",
  "inputSchema": { ... },
  "_meta": { "aiBridge/minTrust": "act" }
}
```

用 `_meta` 而非顶层字段：MCP 规范把 `_meta` 留给实现私有元数据。

---

## 四、信任度解析优先级

```
1. 上游 _meta["aiBridge/minTrust"]      ← 最准确，后端自知副作用
2. 配置的 defaultMinTrust                ← 运维兜底
3. TrustAct（服务端工具默认）            ← 安全优先
        ↓
   与 trustCap 取「下限抬升」
```

**`trustCap` 的语义是下限抬升，不是上限压制**：

> 上游声称 `list_orders` 只需 guide，但这个后端整体只被授权在
> assist 以上使用 → 该工具在 guide 档不可见。
>
> 反过来**不降低**：cap=act 不会让 guide 级工具变成 act 级。

---

## 五、三道防线（后端工具同样受约束）

```
站点门禁 (Config.MaxTrustLevel)
      ↓
会话信任度 (page.hello / trust.set，用户主动授权)
      ↓
工具 MinTrust (取 max(声明, 推断))
      ↓
Executor 强制校验 + Catalog 过滤
```

**Catalog 过滤**是这次补上的关键一环。此前只过滤页面工具，服务端工具
不过滤 —— 结果 guide 档能看到并调用 act 级的后端写操作。修复后的实测：

```
trust = guide
可见工具: erp.list_orders, list_pages     ← create_order(act) 已隐藏
强行调用: INVALID_TOOL                    ← 拒绝
后端收到调用次数: 1                        ← 仅 act 档那次
```

---

## 六、验证与运维

### 工具表刷新

后端发布新工具后，不需要重启框架：

```bash
curl -X POST http://localhost:8080/admin/upstream/resync
# {"synced":{"erp":3}}
```

会先移除该前缀下的旧工具再重新拉取 —— 上游删掉的工具不会留在模型手里。

### 排障

| 现象 | 查什么 |
|---|---|
| 后端工具完全不出现 | 框架日志 `upstream mcp sync failed`（URL / 401 / 超时） |
| 出现了但调不动 | 信任度：`[TRUST] tools/list` 看 `count` 与 `tools` |
| 调用返回 500 | `upstream erp call failed`，查后端日志 |
| 工具名冲突 | 两个上游用了同一 prefix；注册时 `duplicate tool` 警告 |

### 降级行为

**单个后端挂掉不会隐藏页面工具** —— 这是刻意设计：

```
upstream erp tools/list failed: connection refused
tools = [read_page, click, fill, list_pages]   ← 框架工具仍在
```

后端不可用只意味着那部分工具不存在，agent 仍能操作页面。

---

## 七、实现位置

| 文件 | 职责 |
|---|---|
| `go/pkg/upstream/client.go` | 拉取上游 `tools/list`、注册为服务端工具、`Handler` 转发 |
| `go/pkg/core/sse.go` | 共享 SSE 解析（框架回调与上游聚合共用） |
| `go/pkg/core/catalog.go` | **服务端工具的信任度过滤**（本次修复） |
| `go/pkg/core/session.go` | `RemoveServerToolsWithPrefix`（重同步用） |
| `sidecar/internal/mcpproxy/router.go` | 多上游路由：`tools/list` 合并、`tools/call` 按前缀分流 |
| `sidecar/internal/agentcfg/agentcfg.go` | 生成 `mcp.json` 时写入 `--route` |

### 路由匹配顺序（易错点）

```go
// 先找带前缀的（更具体），再回退框架
// 否则后端有个叫 click 的工具时，框架的 click 会被抢走
for _, rt := range routes {
    if rt.isFramework() { continue }
    if stripped, ok := rt.splitToolName(name); ok { return rt, stripped, true }
}
return frameworkRoute.splitToolName(name)   // 兜底
```

测试 `TestCallOnFrameworkToolNotRoutedToBackend` 锁定了这条。
