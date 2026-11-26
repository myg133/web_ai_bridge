# AI-Bridge 设计文档

> 通用中间层框架：让已有系统的 UI 能力对后端 Agent 可感知、可调用。
> 状态：设计已评审通过，待实现
> 日期：2026-11-26

---

## 1. 背景与目标

### 1.1 问题

把 AI 能力集成进一个**已有系统**，需要解决三件事：

1. 后端 Agent（可能是任何框架/平台）能**发现**并**调用**系统里的能力；
2. 有些能力天然发生在**浏览器里**（填表、点按钮、在列表里筛选），Agent 却运行在服务端；
3. 前端要有入口让用户直接跟 AI 对话，且 AI 的回答要能反过来**驱动 UI 操作**。

现有方案的问题：
- 直接用 MCP，但 MCP Server 在服务端，浏览器里的 UI 操作无法被表达和执行；
- 直接用 OpenAI function calling，工具集写死在服务端，前端能力接不进来；
- 直接把 Agent 塞进前端，失去后端算力、模型密钥管控和多端复用。

### 1.2 目标

**AI-Bridge 是一个中间层框架（库 + 服务），不是产品。** 它的职责是：

- 提供统一的 **Tool** 抽象：同一份工具定义，模型侧看到的是标准 function calling schema，执行侧可以在服务端也可以在浏览器；
- 提供 **MCP Server**：任何支持 MCP 的 Agent/平台可直接接入；
- 提供 **浏览器 SDK**：三种接入形态（新项目声明式、老项目 DOM 挂载、外链嵌入）；
- 提供 **Chat Relay**：把浏览器里的对话回路与后端 Agent 回合对齐；
- 提供 **跨语言协议契约**：核心逻辑实现为 Go，浏览器端实现为 TypeScript，第三方语言可照协议自行接入。

### 1.3 非目标

- 不做模型路由、不做 LLM 调用、不内置 Agent loop（后端 Agent 保持完全自主）；
- 不做 RBAC / 权限系统（授权沿用宿主系统登录态，见 §8）；
- 不做向量检索 / 记忆 / RAG；
- 不托管模型密钥。

### 1.4 关键设计取舍（已评审确认）

| 决策点 | 选择 | 理由 |
|---|---|---|
| 工具执行位置 | 混合：服务端 + 浏览器，同构 | 后端工具走业务 API，UI 工具走浏览器 |
| 与 Agent 的边界 | 框架做 MCP Server，Agent 在外部 | 复用 MCP 生态，Agent 形态不受限 |
| 框架是否含 LLM | **不含** | 保持通用；Agent 应用自持 loop |
| 前端连接方式 | WebSocket 长连接 | 双向：下发工具调用 + 承载流式回复 |
| 路由粒度 | Session（1 session = 1 浏览器页面） | 鉴权隔离清晰 |
| 工具可见性 | 按在线 session 动态裁剪 | 模型只看到真能执行的工具 |
| 页面感知 | 结构化文本快照为主，截图可选兜底 | 精确、省 token、可 diff |
| 老项目工具粒度 | 原子原语 + element handle；命名元素额外提升为语义工具 | 工具表恒定小 + 语义精确并存 |
| 形态 C 默认实现 | script 注入 + 框架托管浮层 | 同页上下文，DOM 能力自动可用 |
| 认证 | 登录即授权，凭证透传 | AI 能做的 = 用户本来就能做的 |
| 后端语言 | Go | 客户后端栈 |
| MCP 实现 | 协议层自研（Streamable HTTP + JSON-RPC 2.0） | 工具表需按 session 动态变化 |
| 会话粒度 | **一次对话 = 一个 ConversationSession**，跨页面/跨标签共享 | 用户视角的"一个对话"才是一个会话 |
| 会话历史 | **由框架持有**，每回合作为 `History` 传入 Agent | 框架是会话的事实来源，Agent 无状态化 |
| 凭证类型 | Bearer / Cookie / 自定义 header 三类均支持，**仅透传不管理** | 框架不引入凭证生命周期负担 |
| 站点隔离 | 按宿主的 **host/origin** 划分 Site，Site 为工具命名空间 | 一个框架服务可托管多客户站点 |

---

## 2. 术语

| 术语 | 含义 |
|---|---|
| **Tool** | 一项 AI 可调用的能力的统一描述与执行入口 |
| **Site** | 一个租户站点，由宿主的 host/origin 唯一确定，是工具命名空间与隔离边界 |
| **ConversationSession** | 一次对话会话，含身份、会话历史与参与的页面集合；跨页面、跨浏览器标签共享 |
| **PageConnection** | 一个物理浏览器页面（标签页 / iframe）与框架的连接态，承载该页面注册的工具 |
| **pageId** | 会话内页面的短标识（`p1`、`p2`…），用于把工具调用定位到目标页面 |
| **ScopePage 工具** | 属于某个 PageConnection、在浏览器内执行的工具（对模型同构于服务端工具） |
| **Executor** | 唯一的工具执行入口，负责路由、超时、结果归一 |
| **Binding** | session 上的一个工具绑定，含 toolSpec 与执行通道 |
| **Bridge（宿主桥接）** | 嵌入形态下，宿主页面暴露 DOM 能力的通道 |
| **Handle** | 老项目页面元素的不透明标识，模型用它引用元素 |
| **Snapshot** | 页面的结构化文本描述，含元素列表与 handle |
| **Chat Relay** | 浏览器消息 ↔ Agent 回合的中继 |

---

## 3. 系统总览

```
┌──────────────────┐  ② ③        ┌────────────────────────────────────────────┐
│  浏览器页面 A     │◄────────────►│      AI-Bridge Server (Go)                 │
│  (tab / iframe)  │   WebSocket  │                                            │
│  · ToolHost      │              │  ┌──────────────────────────────────────┐  │
│  · DomMounter    │              │  │ ConversationSession                 │  │
└──────────────────┘              │  │  sessionId / userId / siteId         │  │
                                  │  │  history[] / pageIds[]              │  │
┌──────────────────┐  ② ③        │  ├──────────────────────────────────────┤  │
│  浏览器页面 B     │◄────────────►│  │ SessionHub (PageConnection 表)      │  │
│  (另一个 tab)     │   WebSocket  │  │  clientId → pageId → sessionId      │  │
└──────────────────┘              │  ├──────────────────────────────────────┤  │
                                  │  │ ToolRegistry                        │  │
                                  │  │  server 工具 + page 工具             │  │
┌──────────────────┐              │  ├──────────────────────────────────────┤  │
│  后端 Agent 应用  │  ⑥ MCP      │  │ ToolExecutor  路由+目标页+超时      │  │
│  AgentBridge     │◄────────────►│  ├──────────────────────────────────────┤  │
│  ChatHandler     │  Streamable  │  │ ChatRelay  框架持有会话历史        │  │
└──────────────────┘   HTTP       │  ├──────────────────────────────────────┤  │
                                  │  │ McpBridge  /mcp/{sessionId}        │  │
                                  │  │  动态工具集 + list_pages           │  │
                                  │  └──────────────────────────────────────┘  │
                                  └────────────────────────────────────────────┘
```

**会话与页面的关系**：一个 `ConversationSession` 可包含多个 `PageConnection`（多个标签页、甚至多个浏览器）。同一用户的多个页面默认加入**当前活动对话**；用户显式新建对话时，旧对话保留但页面切换到新会话。

### 3.1 两条主链路

**工具链路（Agent → UI）**

```
Agent → MCP tools/call("order.submit", args)
      → ToolExecutor：scope=page → 解析目标页 → 定位 PageConnection
      → WS 下发 tool.invoke（带 pageId）
      → 浏览器 ToolHost 执行 → WS 回传 tool.result
      → ToolExecutor 归一为 ToolResult → 返回给 Agent
```

Agent 全程不感知浏览器存在，感知上等价于调用了一个本地函数。

**对话链路（浏览器 ↔ Agent）**

```
用户输入 → WS chat.message
        → ChatRelay → 框架追加到 ConversationSession.History
        → Agent 应用 ChatHandler（收到 Turn，内含 History 与工具表）
        → Agent 调 LLM → 返回 tool_call → Agent 经 MCP 调框架工具
        → 命中页面工具时走上面工具链路
        → Agent 流式吐字 → ChatRelay → WS chat.delta → 前端渲染
```

**多页面下的对话发起方**：任何页面都能发起对话；它们共享同一个 `ConversationSession` 的历史。因此模型上下文不会因切换标签页而丢失。

### 3.2 部署形态

| 形态 | 说明 |
|---|---|
| **同进程（库）** | Agent 应用 `import` Go 包嵌入 Server；ChatHandler 为函数直调；工具执行零网络往返 |
| **独立进程** | `ai-bridge` 独立部署；Agent 应用通过 HTTP 回调接入，ChatHandler 走 HTTP + SSE |

两种形态**同一套协议**，仅传输方式不同。框架对 Agent 应用暴露统一接口：

```go
// 同进程
srv := aibridge.NewServer(cfg)
srv.RegisterChatHandler(myHandler)   // func(ctx, Turn) (<-chan Event, error)

// 独立进程：Agent 应用实现 HTTP 端点，框架按注册地址回调
srv.RegisterChatHandlerHTTP(myHandlerURL)
```

**会话历史的唯一权威在框架**。Agent 应用在 `Turn.History` 中拿到完整历史，自己**不应**另外维护历史；框架在每回合结束后追加本回合的 user/assistant 消息。

---

## 4. 核心抽象（Go: `pkg/core`）

`pkg/core` 纯逻辑、零 IO、零外部依赖、可完整单测。

### 4.1 Tool

```go
type Scope string
const (
    ScopeServer Scope = "server"  // 在服务端（Agent 应用进程内）执行
    ScopePage   Scope = "page"    // 在某个浏览器页面的 PageConnection 内执行
)

type ToolSpec struct {
    Name        string          // 全局唯一，"domain.action"
    Title       string
    Description string          // 给模型看：何时该用、副作用是什么
    Scope       Scope
    InputSchema map[string]any  // JSON Schema
    Annotations *Annotations
    Handler     Handler         // 仅 ScopeServer 需要
}

type Annotations struct {
    ReadOnlyHint    bool
    DestructiveHint bool
    IdempotentHint  bool
}

type Handler func(ctx context.Context, args json.RawMessage, tc *ToolCtx) (ToolResult, error)

type ToolCtx struct {
    SessionID  string
    UserID     string
    Credentials *Credentials  // 透传给前端，见 §8
    Signal     context.Context // 取消信号
}
```

**关键不变式**：`ScopeServer` 与 `ScopePage` 的工具对模型完全同构——同样的 name / description / inputSchema。模型无法、也不需要区分两类工具。

`ScopePage` 的工具没有 `Handler`：执行由浏览器完成，且额外携带一个**目标页标识**（见 §4.5）。

### 4.2 ToolResult

```go
type ToolResult struct {
    OK    bool            `json:"ok"`
    Data  any             `json:"data,omitempty"`   // 给模型
    Error *ToolError      `json:"error,omitempty"`  // 给模型
    UI    *UIPayload      `json:"ui,omitempty"`     // 给前端（可选，框架可渲染）
}

type ToolError struct {
    Code      string `json:"code"`       // TIMEOUT / PAGE_GONE / INVALID_HANDLE / USER_CANCELLED / TOOL_ERROR
    Message   string `json:"message"`
    Retriable bool   `json:"retriable"`
}

type UIPayload struct {
    Kind    string `json:"kind"`   // form | confirm | table | text
    Payload any    `json:"payload"`
}
```

### 4.3 Site / ConversationSession / PageConnection

```go
// Site：一个租户站点，由宿主的 host/origin 唯一确定。
// 是工具命名空间与数据隔离边界。同名工具在不同 Site 下互不冲突。
type Site struct {
    ID       string  // 归一化后的 host，如 "acme.com"
    Origin   string  // 原始 origin
    TenantID string
}

// ConversationSession：一次对话会话。跨页面、跨标签、跨浏览器共享。
// 会话历史由框架持有，是唯一权威。
type ConversationSession struct {
    ID          string
    SiteID      string
    UserID      string
    Credentials *Credentials
    History     []Message      // 框架持有的完整对话历史
    PageIDs     []string       // 参与本会话的页面
    ActivePage  string         // 最近活跃的 pageId，供模型参考
    CreatedAt   time.Time
    UpdatedAt   time.Time
}

// PageConnection：一个物理浏览器页面的连接态。
type PageConnection struct {
    ID           string  // pageId，会话内短标识，如 "p1"
    ClientID     string  // 浏览器客户端实例 ID，用于断线重连后恢复
    SessionID    string  // 所属对话会话
    SiteID       string
    Page         PageInfo
    ConnectedAt  time.Time
    Capabilities []string    // 前端声明的能力标签
    Bindings     map[string]*Binding  // 该页面注册的工具
}

// Binding：页面上一个工具的绑定
type Binding struct {
    Spec      *ToolSpec
    PageID    string
    ExpiresAt time.Time
}

type PageInfo struct {
    Route  string
    Title  string
    URL    string
    Origin string
}

// Credentials 宿主透传给框架的用户凭证。
// 框架不解析、不持久化、不记录日志，仅在 session 内存态中持有并透传给工具执行侧。
type Credentials struct {
    Type    string   // "bearer" | "cookie" | "header"
    Value   string   // token 值或 cookie 串
    Headers map[string]string // Type=="header" 时的自定义头
}
```

### 4.4 Executor

`ToolExecutor` 是唯一的执行入口，**不认识 MCP、不认识 WS、不认识 DOM**：

```go
func (e *Executor) Invoke(ctx, name string, args json.RawMessage, opt InvokeOptions) (ToolResult, error)

type InvokeOptions struct {
    SessionID string  // 必填：目标对话会话
    PageID    string  // ScopePage 时可选，指定目标页；缺省走 §4.5 解析
}
```

执行流程：

1. 从 `ToolRegistry` 取 `ToolSpec`；不存在 → `INVALID_TOOL`。
2. `ScopeServer` → 直接 `await handler(args, ctx)`。
3. `ScopePage` →
   a. 解析目标页（§4.5）；解析不出或页面已断连 → `PAGE_GONE`，并从注册表摘除该绑定。
   b. 通过 `Transport`（接口，WS 是其实现）下发 `tool.invoke`，携带 `invokeId` 与 `pageId`。
   c. 等待 `tool.result` 回调；默认超时 **30s**（server 工具可按工具覆盖）→ `TIMEOUT`（retriable）。
   d. 收到结果后归一化为 `ToolResult`。
4. 所有路径统一返回 `ToolResult`，错误也用 `ToolResult{OK:false, Error:...}` 表达，便于映射为 MCP 的 `isError` 响应。

**`Transport` 接口**（便于测试与替换传输）：

```go
type Transport interface {
    Send(pageID string, msg OutboundMessage) error
}
```

### 4.5 目标页解析（多页面下的工具定位）

一个会话可能同时挂着多个页面（多个标签页），同一个工具名可能在多个页面存在。模型看到的工具表必须能无歧义地定位。

**暴露给模型的形态**（确定性算法，见 `core.Expose`）：

| 情形 | MCP tool name | description 附加信息 |
|---|---|---|
| 服务端工具 | `order.submit` | 无 |
| 页面工具，会话内仅此一处注册 | `order.submit` | `【执行页面：订单详情 (p1)】` |
| 页面工具，多页面同名 | `order.submit@p2` | `【执行页面：订单详情 (p2)】` |
| 页面工具与同名服务端工具冲突 | `order.submit@p1` | `【执行页面：订单详情 (p1)】` |
| 同名组中为当前活跃页 | `order.submit@p1` | `【执行页面：订单详情 (p1，当前页面)】` |

规则：按**基础名**分组页面工具；组内仅一个且不与服务端工具重名 → 用基础名；否则该组全部使用 `基础名@pageId`。服务端工具名保持原样。

**内置工具**：

| 工具 | 作用域 | 用途 |
|---|---|---|
| `list_pages()` | 会话级（框架提供） | 返回会话中所有页面及其工具集，让模型发现可操作对象 |
| `read_page()` | 页面级（每页各注册一份） | 拉取**该页面**的结构化快照 |

```go
// list_pages 返回
[{ pageId, label, route, active, toolNames[] }]
```

**解析规则**（`opt.PageID` 为空时）：

1. 若工具名带 `@pageId` 后缀 → 直接定位该页；
2. 若该名称在会话内唯一注册 → 定位该页；
3. 若注册在 `ActivePage` 上 → 定位活跃页；
4. 否则 → `PAGE_GONE`（retriable），错误信息提示模型先调 `list_pages()`。

> 活跃页定义：最近一次收到该页面 `snapshot.update` 或 `tool.result` 的页面。

---

## 5. 接入形态

### 5.1 形态 A：新项目 —— 声明式 SDK

业务代码显式绑定，工具语义 = 业务动作。

```tsx
import { AiTool } from '@ai-bridge/react';

<AiTool
  name="order.submit"
  description="提交订单。仅当 SKU 和数量均已填写、且用户明确要求下单时调用。"
  params={{
    type: 'object',
    properties: { sku: { type: 'string' }, qty: { type: 'number' } },
    required: ['sku', 'qty'],
  }}
  onInvoke={async ({ sku, qty }) => {
    const r = await api.createOrder({ sku, qty });
    return { ok: true, data: { orderId: r.id } };
  }}
/>
```

同时支持纯函数工具（与 UI 解耦）：

```ts
ai.defineTool({
  name: 'order.query',
  description: '按订单号查询订单详情。',
  params: { type: 'object', properties: { id: { type: 'string' } }, required: ['id'] },
  execute: async ({ id }) => ({ ok: true, data: await api.getOrder(id) }),
});
```

要点：`onInvoke` 是真实业务代码，**不模拟 DOM 点击**，可靠、可测、可复用。

### 5.2 形态 B：老项目 —— DOM 挂载 SDK

零业务改动，引入 SDK 即可。

```ts
import { mountAi } from '@ai-bridge/client';
const ai = mountAi({ root: document.body });
```

可选：业务方为关键元素命名（加速器，非必需）：

```ts
ai.declare({
  selector: '#btn-submit-order',
  name: 'order.submit',
  description: '向当前客户提交订单',
  params: { type: 'object', properties: {}, required: [] },
});
```

**未命名元素走原子原语**。SDK 扫描可交互元素并分配 handle：

| 原语 | 说明 |
|---|---|
| `read_page()` | 拉取**当前页面**的结构化快照（每页一个，同名时按 §4.5 消歧） |
| `click(handle)` | 点击元素 |
| `fill(handle, value)` | 填写 input / textarea / select |
| `select(handle, value)` | 下拉选择 |
| `read(handle)` | 读取元素文本 / value / 状态 |
| `scroll(handle)` | 滚动到元素 |

> `read_page()` 等原语是**页面级工具**（scope=page），每个页面各自注册一份；同名时框架按 §4.5 消歧（如 `read_page@p2`），description 标注执行页面。

### 5.3 形态 C：外链嵌入

**Site 的确定**：框架根据浏览器请求的 `Origin` / `Host` 头归一化为 `SiteID`（如 `acme.com`）。同一框架服务可同时托管多个客户站点，彼此的会话、工具、历史完全隔离，工具名仅在 Site 内要求唯一。

**默认实现：script 注入 + 框架托管浮层**（同页上下文，DOM 能力自动可用）。

```html
<script src="https://ai-bridge.example.com/embed.js" data-site="acme"></script>
```

- `embed.js` 注入 AI 按钮与聊天浮层；浮层 UI 由框架托管，版本随框架发布更新。
- 宿主 DOM 能力通过同页直接访问获得（形态 B 的能力自动获得）。
- 身份传递：优先 `data-token` / `window.AiBridge.connect({ token })`；未提供时回退同源 cookie。

**降级实现：iframe**（宿主不允许注入脚本时）

```html
<iframe src="https://ai-bridge.example.com/widget?site=acme&origin=https://acme.com"></iframe>
```

- 聊天 UI 在 iframe 内，跨域隔离。
- iframe 无法访问宿主 DOM → 依赖宿主页面中的 bridge 脚本（§5.3.1）与 iframe 通信。

#### 5.3.1 宿主 Bridge 协议（跨域场景）

宿主页面需暴露一段桥接代码，向 iframe/框架提供页面能力：

```html
<script src="https://ai-bridge.example.com/host-bridge.js"></script>
<script>
  AiBridgeHost.connect({ token: '<user-token>', origin: 'https://ai-bridge.example.com' });
</script>
```

宿主 Bridge 负责：提供页面快照、执行原子原语（click/fill/...）、回传结果。通信通道：同页 → 直接调用；跨域 → `postMessage`（带 origin 白名单校验）。

> 形态 C 的 script 注入模式下，`host-bridge.js` 与 `embed.js` 是同一个包，能力自动具备；iframe 模式才需要显式引入。

---

## 6. 页面快照与 Handle

### 6.1 快照格式

```json
{
  "route": "/orders/1024",
  "title": "订单详情",
  "rev": 42,
  "elements": [
    { "handle": "h1", "tag": "input", "role": "textbox",
      "label": "SKU", "value": "A-102", "enabled": true, "visible": true },
    { "handle": "h2", "tag": "button", "role": "button",
      "text": "提交订单", "enabled": true, "visible": true },
    { "handle": "h3", "tag": "select", "role": "combobox",
      "label": "配送方式", "options": ["标准", "加急"], "value": "标准" }
  ]
}
```

`rev` 单调递增。工具执行后若页面发生变化，前端返回新的 `rev`，框架据此判断快照是否新鲜。

### 6.2 Handle 生命周期

- Handle 在单次快照内有效，映射表保存在浏览器侧（框架不存 DOM 细节）。
- 快照更新后 handle **可能失效**。调用失效 handle → 返回 `INVALID_HANDLE`（retriable=true），提示模型先 `read_page()`。
- 前端在执行原语前做二次定位校验（handle → 元素引用），失败则同样返回 `INVALID_HANDLE`。

### 6.3 元素定位兜底

按优先级：handle 直接引用 → 稳定 DOM 路径 → label/role/文本匹配 → 视觉兜底（截图 + 坐标，需启用截图能力）。视觉兜底为可选项，第一版不实现。

---

## 7. 协议

### 7.1 WebSocket 协议（浏览器 ↔ 框架）

**上行（浏览器 → 框架）**

| type | payload | 说明 |
|---|---|---|
| `page.hello` | `{ clientId, sessionId?, userToken?, capabilities[], page }` | 建连后首帧。`sessionId` 为空则新建对话会话 |
| `conversation.new` | `{}` | 用户显式新建一个对话会话；全用户页面跟随切换 |
| `tool.register` | `{ tools: ToolSpec[] }` | 注册本页面提供的工具（形态 A / B 命名元素） |
| `tool.unregister` | `{ names: string[] }` | 移除工具 |
| `tool.result` | `{ invokeId, result: ToolResult, snapshotRev? }` | 工具执行结果 |
| `snapshot.update` | `{ snapshot }` | 页面结构变化时上报 |
| `chat.message` | `{ text, attachments? }` | 用户输入 |
| `chat.cancel` | `{ turnId }` | 取消当前回合 |
| `ping` | `{ ts }` | 心跳 |

**下行（框架 → 浏览器）**

| type | payload | 说明 |
|---|---|---|
| `page.ready` | `{ clientId, pageId, sessionId, userId, features }` | 建连确认；`sessionId` 为本次对话会话 |
| `tool.invoke` | `{ invokeId, pageId, name, args, credentials?, timeoutMs? }` | 下发工具调用 |
| `tool.revoke` | `{ names }` | 框架侧摘除工具 |
| `snapshot.request` | `{ reason }` | 请求前端重新推送快照 |
| `conversation.switched` | `{ sessionId, reason }` | 告知页面会话已切换（任一标签页新建对话时） |
| `chat.delta` | `{ turnId, text }` | 流式文本增量 |
| `chat.done` | `{ turnId, stopReason }` | 回合结束 |
| `chat.error` | `{ turnId, message }` | 回合异常 |
| `ping` | `{ ts }` | 心跳 |

**心跳与重连**：服务端 30s 未收到 `ping` 判定断连；客户端指数退避重连（1s→30s 上限），重连后重发 `page.hello`（带原 `clientId`）+ `tool.register`，服务端按 `clientId` 恢复 `PageConnection`（保留 `pageId` 与 `sessionId`，重置绑定，重发当前工具集）。

**会话绑定规则（跟随语义）**：

- 每个 `(Site, User)` 同时**只有一个活动对话会话**；
- 页面首次连接 → 自动加入该用户的活动会话（无则新建）；
- 同一用户的所有页面 / 标签页 / 浏览器**默认跟随**该活动会话；
- 任一页面发 `conversation.new` → 框架归档旧会话、新建新会话，并向该用户的**所有页面**广播 `conversation.switched`，全部切换到新会话；
- 页面在 `page.hello` 中**显式携带** `sessionId` → 固定加入该指定会话（用于恢复历史对话），此时不跟随后续新建；
- 归档的会话保留完整历史，可由宿主 UI 提供"恢复对话"入口（框架提供 API，不提供 UI）。

### 7.2 MCP 桥接（Agent ↔ 框架）

- **传输**：Streamable HTTP（HTTP POST + SSE 响应），端点 `/mcp/{sessionId}`，其中 `sessionId` 是 **ConversationSession ID**（而非页面 ID）。
- **协议**：JSON-RPC 2.0，实现 `initialize`、`tools/list`、`tools/call`、`notifications/tools/list_changed`。
- **鉴权**：`sessionId` 必须有效且未过期；sessionId 由浏览器侧持有，Agent 应用在建立 session 后获得。跨进程场景下 Agent 应用需由服务端接口换取（见 §7.3）。
- **工具表动态性**：`tools/list` 返回 **server tools + 该 session 下所有页面的工具**（按 §4.5 做同名消歧）+ 内置 `list_pages`。`read_page` 等页面原语由各页面自行注册。工具集变化时，框架向该 session 的 MCP 连接推送 `notifications/tools/list_changed`，客户端重新拉取。
- **工具映射**：
  - `ToolSpec.name` → MCP `name`（同名时带 `@pageId` 后缀）
  - `ToolSpec.description` → MCP `description`（追加 `【执行页面：…】`）
  - `ToolSpec.inputSchema` → MCP `inputSchema`
  - `ToolSpec.annotations` → MCP `annotations`（`readOnlyHint` / `destructiveHint` / `idempotentHint`）
- **结果映射**：
  - `ToolResult.OK == true` → MCP `content: [{type:"text", text: JSON(data)}]`，`isError: false`
  - `ToolResult.OK == false` → `isError: true`，content 携带 `{code, message, retriable}`
  - `ToolResult.UI` → 作为额外 content 块（`type:"text"` 的 JSON 封装），供支持 UI 渲染的客户端使用；不支持的客户端忽略

**MCP 实现策略**：协议层自研，不依赖第三方 Go 库。理由：工具表需按 session 动态变化，第三方库的静态注册模型不匹配。Agent 侧可自由选择 `mark3labs/mcp-go` 或其他实现。

### 7.3 Chat Relay 协议

**同进程**：框架直接调用注册的 `ChatHandler` 函数。

```go
type ChatHandler interface {
    Handle(ctx context.Context, turn Turn) (<-chan ChatEvent, error)
}

type Turn struct {
    SessionID string        // ConversationSession ID
    SiteID    string
    UserID    string
    Text      string
    History   []Message     // 框架持有的完整会话历史（权威副本）
    Tools     []ToolSpec    // 当前可用工具表（含页面消歧后的 name）
    Pages     []PageBrief   // [{PageID, Label, Route, Active}]
}

type ChatEvent struct {
    Type    string  // "delta" | "tool_call" | "done" | "error"
    Text    string
    ToolCall *ToolCall
    StopReason string
}
```

Agent 应用在 `Handle` 中持有自己的 LLM loop；需要调用工具时，通过 `AgentBridge` 拿到 MCP client，调用 `tools/call`，再继续 loop。

**跨进程**：Agent 应用实现 `POST /chat/turn`（返回 SSE），框架按注册地址回调，事件流逐条转发为 WS `chat.delta`。

### 7.4 跨语言契约

`protocol/` 目录维护：

- `tool.schema.json` —— ToolSpec / ToolResult / Session / Snapshot 的 JSON Schema
- `ws-messages.md` —— WS 消息表（上行/下行）
- `mcp-mapping.md` —— 工具与结果的映射规则
- `snapshot.md` —— 快照格式与 handle 语义

Go 与 TS 两侧的类型定义**从同一份 JSON Schema 生成**，避免双写漂移。第三方语言接入方照文档实现 client 即可。

---

## 8. 认证与授权

**原则：登录即授权。工具集本身即用户能力的表达，框架不额外维护 RBAC。**

1. **会话携带身份**：`ConversationSession.userId` + `Credentials`（宿主传入的用户凭证）。
2. **凭证透传**：Executor 下发 `tool.invoke` 时附带 `credentials`。浏览器 SDK 用该凭证调用业务 API —— **AI 能执行的操作 = 用户本来就能执行的操作**，天然无越权。
3. **服务端工具**：在 Agent 应用内执行，其鉴权沿用 Agent 应用自身的用户上下文（Agent 应用从 `Turn` 取 `userId`/`credentials` 自行校验）。
4. **MCP 端点**：`/mcp/{sessionId}` 校验 session 有效性；session 失效即拒绝调用。
5. **凭证保管**：框架**不落库、不写日志**。`Credentials` 仅存在于 session 内存态，随 session 销毁即消失。日志中一律脱敏。

### 8.1 凭证类型

框架支持三类凭证，**仅做透传，不做生命周期管理**：

| Type | 载体 | 浏览器 SDK 应用方式 |
|---|---|---|
| `bearer` | `Authorization: Bearer <token>` | 设置请求头 |
| `cookie` | `Cookie: <k>=<v>; ...` | 设置请求头（同源场景浏览器会自动带上；跨域需 `credentials: 'include'` + 正确的 CORS 头） |
| `header` | 自定义头（如 `X-Tenant-Id`） | 按 `Headers` map 设置 |

**框架的职责边界**：

- ✅ 透传：把凭证原样放进 `tool.invoke` / `Turn`
- ✅ 通用：把凭证落到 HTTP 请求上（`bearer` / `header` 直接映射；`cookie` 需宿主配合 CORS）
- ❌ 不做：token 刷新、过期检测、持久化、多凭证选择

> 若后续需要「token 过期自动刷新」，再引入 `CredentialProvider` 钩子（框架回调宿主获取新凭证）。**第一版不做**。

---

## 9. 错误处理

| 场景 | 错误码 | retriable | 处理 |
|---|---|---|---|
| 工具不存在 | `INVALID_TOOL` | false | 返回模型 |
| 参数校验失败 | `INVALID_ARGS` | false | 返回模型并附 schema |
| 浏览器断连 | `PAGE_GONE` | true | 摘除该页面的工具绑定；工具从工具表移除 |
| 执行超时 | `TIMEOUT` | true | 默认 30s，可按工具覆盖 |
| 用户取消 | `USER_CANCELLED` | false | 返回模型 |
| handle 失效 | `INVALID_HANDLE` | true | 提示模型先 `read_page()` |
| 宿主页面报错 | `TOOL_ERROR` | 视情况 | 原样返回错误信息 |
| Agent 回合异常 | — | — | WS `chat.error`，会话保留 |

**兜底原则**：工具执行失败**永远不让 Agent 回合崩溃**，一律转为 `ToolResult{OK:false}` 返回给模型，由模型决定下一步。

---

## 10. 仓库结构

```
ai-bridge/
├── go/
│   ├── go.mod                        module github.com/<org>/ai-bridge/go
│   ├── pkg/core/                     纯逻辑：ToolSpec / ToolResult / Site /
│   │                                #   ConversationSession / PageConnection / Executor
│   │   └── *_test.go                 核心逻辑必须 100% 覆盖
│   ├── pkg/server/                   HTTP + WS + MCP Bridge + ChatRelay + SessionHub
│   ├── pkg/agent/                    Agent 侧 SDK：MCP client 封装 + ChatHandler 辅助
│   ├── pkg/embed/                    embed.js / host-bridge.js / 浮层 UI 的静态资源与构建
│   └── cmd/ai-bridge/                独立进程入口
├── js/
│   ├── package.json                  pnpm workspace
│   ├── packages/core/                协议类型（由 protocol/ 生成）+ WS client + ToolHost
│   ├── packages/dom/                 DOM 扫描 + handle 映射 + 原子原语执行
│   ├── packages/react/               <AiTool/> <AiChatPanel/> <AiButton/>
│   └── packages/embed/               embed.js 构建产物 + 浮层 UI
├── protocol/
│   ├── tool.schema.json
│   ├── ws-messages.md
│   ├── mcp-mapping.md
│   └── snapshot.md
├── examples/
│   ├── go-agent-openai/              Go + OpenAI SDK loop 的最小示例
│   └── react-newproject/             形态 A 示例
└── docs/
```

---

## 11. 测试策略

| 层 | 方式 | 重点 |
|---|---|---|
| `pkg/core` | Go 单测 | Executor 路由、超时、断连摘除、结果归一；纯函数、无 mock 成本 |
| `pkg/server` | 集成测试（httptest + 假 WS 客户端） | WS 消息编解码、MCP JSON-RPC 握手与 tools/list_changed、ChatRelay 转发 |
| `js/packages/core` | Vitest | ToolHost 执行、WS 重连与状态恢复 |
| `js/packages/dom` | Vitest + jsdom | 快照生成、handle 解析、原子原语的 DOM 效果 |
| 端到端 | Playwright | 形态 A/B/C 三条链路：Agent 调工具 → 浏览器执行 → 结果回流 → 模型续写 |

**Mock 策略**：Agent 侧不真调 LLM。测试用一个脚本化 FakeAgent，按预置剧本返回 tool_call 序列，断言浏览器实际产生的 DOM 副作用。

---

## 12. 里程碑

### M1 — 内核（可跑通最小闭环）
- `pkg/core`：ToolSpec / ToolResult / Site / ConversationSession / PageConnection / Executor
- `pkg/server`：SessionHub（WS）+ ToolRegistry + ToolExecutor
- `js/packages/core`：WS client + ToolHost
- MCP Bridge：`initialize` / `tools/list` / `tools/call`
- 端到端：一个 server 工具 + 一个页面工具，Agent 经 MCP 调用前端工具

### M2 — 老项目接入（形态 B）
- `js/packages/dom`：DOM 扫描、快照、handle 映射、原子原语
- `read_page()` 与快照增量更新
- `INVALID_HANDLE` 处理与自动重读

### M3 — 对话回路 + 多页面会话
- Chat Relay：同进程 ChatHandler + 跨进程 HTTP/SSE
- 框架持有会话历史，每回合传入 `Turn.History`
- 多页面/多浏览器共享同一 `ConversationSession`；`conversation.new` / `conversation.switched`
- 目标页解析（§4.5）+ `list_pages` 内置工具
- 取消、超时、前端流式渲染

### M4 — 外链嵌入（形态 C）
- `embed.js`：script 注入、浮层 UI、身份传递（token 优先 / cookie 回退）
- `host-bridge.js` + `postMessage` 跨域桥接
- iframe 降级形态
- **凭证与跨域配置指南**（含 Cookie 类型的 CORS / SameSite 推荐配置）

### M5 — 生态与打磨
- 形态 A 的 React 组件 + 声明式工具
- 形态 A / B 接入指南
- 凭证脱敏、审计日志、指标
- 跨语言协议文档定稿 + 参考实现（Python）

---

## 13. 未来方向（不在首版范围）

- **截图/视觉兜底**：handle 定位失败时降级为视觉定位；
- **多 session 协同**：Agent 同时操作多个用户页面（如运营场景）；
- **工具权限提示词**：在 `description` 中自动注入用户能力边界；
- **MCP Client 模式**：框架同时作为 MCP Client 接入外部工具服务；
- **审计与回放**：工具调用全链路录制，用于回溯与评测。

---

## 14. 已确认的设计决议（2026-11-26）

| # | 问题 | 决议 |
|---|---|---|
| 1 | 会话历史归属 | **框架持有**，每回合以 `Turn.History` 传入；Agent 应用不自行维护历史 |
| 2 | 会话粒度 | **一次对话 = 一个 ConversationSession**；多页面、多标签、多浏览器默认共享同一会话；用户显式新建对话时才开新会话 |
| 3 | 凭证类型 | **Bearer / Cookie / 自定义 header 三类均支持，框架仅透传**，不做刷新与持久化；后续可扩展 `CredentialProvider` |
| 4 | 多站点隔离 | **按宿主 host/origin 划分 Site**，Site 为工具命名空间与数据隔离边界；工具名仅在 Site 内唯一 |
| 5 | 页面跟随会话 | **跟随**。每个 (Site, User) 同时只有一个活动会话；任一页面新建对话，该用户所有页面广播切换 |
| 6 | `read_page()` 粒度 | **每页一个**（页面级工具），同名时按 §4.5 消歧 |
| 7 | Cookie 凭证的跨域限制 | **由接入方文档解决**，框架不做特殊处理 |

## 15. 交付文档清单（框架的一部分交付物）

| 文档 | 内容 | 里程碑 |
|---|---|---|
| **接入指南（形态 A）** | React 声明式工具接入、参数 schema 写法、工具描述最佳实践 | M5 |
| **接入指南（形态 B）** | `mountAi` 接入、`ai.declare` 命名元素、原子原语能力边界、快照语义 | M2 |
| **接入指南（形态 C）** | `embed.js` 脚本引入、iframe 嵌入与降级、host-bridge 跨域通信 | M4 |
| **凭证与跨域配置指南** | Bearer / Cookie / 自定义 header 三类的落地方式；**跨域 iframe 场景下宿主需配合的 CORS 与 `SameSite` 推荐配置**；反例（不应设置的 `Access-Control-Allow-Origin: *` + `credentials: include` 组合） | M4 |
| **协议契约文档** | `protocol/` 下的 WS 消息表、MCP 映射、快照格式（面向第三方语言接入方） | M1 |
| **Agent 侧开发指南** | 如何用 `AgentBridge` 把 MCP 工具接入自研 loop / LangChain / Dify 等 | M1 |
