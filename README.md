# AI-Bridge

通用中间层框架：让已有系统的 UI 能力对后端 Agent 可感知、可调用。

- 后端 Agent 通过 **MCP**（Streamable HTTP / JSON-RPC 2.0）发现并调用工具
- 浏览器通过 **WebSocket** 连接框架，注册"页面工具"并接收调用
- 服务端工具与页面工具对模型**完全同构**，Agent 无需感知差异
- 页面工具由浏览器执行，凭证随调用透传 —— AI 能做的 = 用户本来就能做的

## 仓库结构

```
go/            Go 服务端与 Agent SDK
  pkg/core/    纯逻辑核心（零依赖、零 IO）
  pkg/server/  WebSocket + MCP + 会话管理
  pkg/agent/   Agent 侧 MCP 客户端
  examples/    可运行示例
js/            浏览器 SDK（TypeScript）
  packages/core/   协议类型 + WS 客户端 + ToolHost + ChatClient

后端（Go）：
  pkg/core/      协议、注册表、信任度、执行器
  pkg/server/    WS / MCP / 会话中心
  pkg/upstream/  外部 MCP 端点聚合（后端工具接入，带前缀）
  pkg/agent/     后端 Agent SDK（MCP 客户端）
  packages/lifecycle/ 框架无关的桥接层（连接/工具/dispose，所有适配包的基础）
  packages/dom/    DOM 扫描与原子原语（形态 B）
  packages/embed/  embed.js / host-bridge.js（形态 C，esbuild 构建）
  packages/react/  <AiTool> / <AiBridgeProvider> / <AiChatPanel>（形态 A）
  packages/svelte/ Svelte 4/5：connect() / createAiStore() / <AiTool>
  packages/vue/    Vue 3：useAiBridge() / useAiTrust() / <AiTool>
  packages/devtools/ 开发期可视化编辑 + 提示词生成（生产自动剔除）
python/        Python 参考实现（McpClient + ChatHandler，零三方依赖）
protocol/      跨语言契约（JSON Schema + WS 消息表）
docs/          设计文档与实现计划
```

## 当前进度

**M1 内核已完成**：工具抽象、页面工具注册、MCP 调用下发与结果回流、端到端跑通。

**M2 已完成**：DOM 扫描、handle 映射、页面快照（含 epoch 支持 SPA 重挂载）、
六个原子原语、`mountAi()` 一键挂载、`declare()` 语义化命名、MutationObserver 自动重扫。

**M3 已完成**：ChatRelay（同进程 / 跨进程 HTTP+SSE）、框架持有会话历史、
回合取消、多页面跟随（`conversation.new` 广播切换）、`ChatClient` 流式接收。

**M4 已完成**：`embed.js`（script 注入 + Shadow DOM 浮层）、`host-bridge.js`
（iframe 跨域桥，origin 白名单强制）、`/widget` iframe 页面、服务端静态资源端点。

**M5 已完成**：React 声明式组件（`<AiTool>` / `<AiBridgeProvider>` / `<AiChatPanel>`）、
Python 参考实现（`McpClient` + `ChatHandler`，零三方依赖）、
形态 A/B 接入指南、可观测性（审计日志 + `/metrics` 指标端点）。

**五个里程碑全部完成。**

### 信任度（渐进授权）

三档递进，按「对界面的影响」划分，而非按技术手段：

| 级别 | 允许 | 对应原语 |
|---|---|---|
| `guide` 指引 | 只读 + 在 UI 上画框标注 | `read_page` / `read` / `scroll` / `highlight` |
| `assist` 提示 | 额外可填输入、写提示（不提交） | `fill` / `select` |
| `act` 提交 | 额外可点击、提交、触发服务端 API | `click` / `declare()` 的语义工具 |

#### 漏斗模型：后端是门禁，前端展示门禁内的选项

```
站点门禁 (后端 Config.MaxTrustLevel)         ← 最后一道闸，不可被前端越过
    ↓ 收敛
会话信任度 (page.hello 声明 / trust.set 调整)  ← 用户主动授权的档位
    ↓ 与工具需求比较
工具 MinTrust (前端声明，服务端取 max)         ← 前端可提高，不可降低
```

**三道防线**：
1. `ToolSpec.MinTrust` —— 工具声明的需求。**取 `max(前端声明, 按 annotations 推断)`**：
   前端可以提高要求，但不能降低（否则被篡改的前端能把提交按钮声明成 `guide`）
2. `Catalog.Expose()` —— 信任度不足的工具**不暴露给模型**（避免它反复重试）
3. `Executor` —— 执行前强制校验，**服务端工具同样受约束**

#### 三层配置在哪

| 层 | 位置 | 谁配 |
|---|---|---|
| **站点门禁** | Go `server.Config.MaxTrustLevel` / `DefaultTrustLevel` | 运维/后端 |
| **会话信任度** | 浏览器 `page.hello` 的 `trustLevel`，或运行时 `trust.set` | 前端/用户 |
| **工具需求** | 前端注册时 `minTrust`（1/2/3） | 组件作者 |

```go
// ① 站点门禁（后端）
server.Config{
    DefaultTrustLevel: core.TrustAssist, // 新会话默认
    MaxTrustLevel:     core.TrustAssist, // 上限：用户不能自己提到 act
}
```

```ts
// ② 会话信任度（前端）
const client = new AiClient({ /* ... */ trustLevel: 2 });
client.trustOptions();      // => [1, 2]（门禁为 assist 时 act 不会出现）
client.setTrust(1);         // 用户主动降到 guide
client.onTrustChanged(({ level, ceiling }) => renderSelector(level, ceiling));
```

```tsx
// ③ 工具需求
<AiTool name="order.submit" minTrust={3} /* ... */ />
```

`page.ready` 与 `trust.changed` 会下发 `trustLevel` + `maxTrustLevel`，
前端据此渲染可选档位 —— **超出门禁的选项不显示**。

`conversation.new` 时新对话沿用当前信任度（避免用户困惑）。
浏览器声明的值总会被服务端 `clampTrust` 再收敛一次。

### 已知取舍

上线前请先看 **[生产部署检查清单](docs/guides/production-checklist.md)**。摘要：

- **`AllowedOrigins` 生产必须配置**：为空时接受任意 Origin（仅适合本地开发）。
- **`userId` 必须传且与 `token` 分开**：否则全部用户落到 `anonymous` 共享会话。
- **`ReapSessions()` 需宿主定期调用**：不回收会让会话表无限增长。
  `go run ./examples/production` 给出了完整装配（含定时回收器）。
- **会话历史仅存内存**：进程重启后丢失。宿主可自行持久化。
- **流式 delta 在高负载下会丢弃**：`chat.delta` 走有损队列（拥塞时丢弃），
  以保证 `chat.done` / `chat.error` 一定送达。丢弃量见 `/metrics` 的 `messagesDropped`。
  会话历史始终完整（从 handler 累积，而非从已投递的 delta），因此重放不会缺内容。
- **框架不做 RBAC / 限流 / 内容审核**：AI 能做的 = 用户能做的，业务规则仍归业务代码。

## 三种接入形态

| 形态 | 适用 | 接入方式 |
|---|---|---|
| **A 声明式** | 新项目 | `<AiTool>` 组件 / `ai.defineTool()`，工具语义 = 业务动作 |
| **B DOM 挂载** | 老项目 | `mountAi()`，零业务改动，AI 直接操作已有界面 |
| **C 外链嵌入** | 不改代码 | `<script src=".../embed.js" data-site="x">` 一行搞定 |

形态 C 的构建与运行：

```bash
cd js/packages/embed && pnpm build   # 产出 dist/embed.js + dist/host-bridge.js

cd go && go run ./examples/embed-demo
# 打开 http://127.0.0.1:8099/host 查看宿主页面 + AI 浮层

# 生产形态装配（Origin 白名单 + 审计 + 会话回收 + 优雅关闭）
AI_BRIDGE_ALLOWED_ORIGINS=https://acme.com AI_BRIDGE_DEMO_CHAT=1   go run ./examples/production
```

iframe（跨域）形态见 [嵌入配置指南](docs/guides/embed-credentials-cors.md)。

## 可观测性

```bash
curl http://localhost:8080/metrics
```

返回工具调用数、错误数、超时数、回合数、快照接受/丢弃数等。
审计日志默认关闭；开启方式：

```go
srv := server.NewServer(log, server.Config{
    Auditor: server.NewSlogAuditor(log),
})
```

**审计日志绝不含凭证**：只记 userId / 工具名 / 参数字节数 / 耗时，
不记 token、不记参数内容（可能含 PII）。

## 文档

- **[生产部署检查清单](docs/guides/production-checklist.md)** ← 上线前必读
- [形态 A 接入指南](docs/guides/guide-a-declarative.md)（声明式工具，新项目）
- [形态 B 接入指南](docs/guides/guide-b-dom.md)（DOM 挂载，老项目）
- [形态 C 与凭证/跨域配置](docs/guides/embed-credentials-cors.md)（外链嵌入）
- [设计文档](docs/superpowers/specs/2026-11-26-ai-bridge-design.md)
- [M1 实现计划](docs/superpowers/plans/2026-11-26-ai-bridge-m1-core.md)

## 快速运行

```bash
cd go && go run ./examples/fake-agent
```

预期输出：

```
[browser] ready: pageId=p1 sessionId=<随机>
[agent] tools: [order.submit list_pages]
[browser] invoked order.submit
[agent] result: {"orderId":"ord-42"}
```

## 运行测试

```bash
# Go 侧（core 覆盖率 ~95%）
cd go && go test ./... -cover

# 浏览器 SDK
cd js && pnpm install && pnpm -r test && pnpm -r typecheck
```

### 数据竞争检测（`-race`）

`-race` 需要 cgo。**Windows 上必须用 MinGW 的 gcc，不能用 MSYS2/Cygwin 的 gcc**
（后者会报 `don't use the cygwin compiler to build native Windows programs`）。

```bash
export PATH="/d/msys64/mingw64/bin:$PATH"
export CC=/d/msys64/mingw64/bin/gcc.exe
cd go && CGO_ENABLED=1 go test ./... -race -count=5
```

验证 gcc 目标正确：

```bash
gcc -dumpmachine   # 期望 x86_64-w64-mingw32（而非 x86_64-pc-cygwin）
```

## 启动服务

```bash
cd go && go build ./cmd/ai-bridge && AI_BRIDGE_ADDR=:8080 ./ai-bridge
```

端点：

| 端点 | 用途 |
|---|---|
| `GET /ws` | 浏览器 WebSocket 接入 |
| `POST /mcp/{sessionId}` | Agent 侧 MCP（JSON-RPC 2.0） |
| `GET /mcp/{sessionId}` | MCP SSE 通知通道（`tools/list_changed`） |
| `GET /healthz` | 健康检查 |

- [协议契约](protocol/)
