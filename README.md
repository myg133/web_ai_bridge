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
  packages/core/
protocol/      跨语言契约（JSON Schema + WS 消息表）
docs/          设计文档与实现计划
```

## 当前进度

**M1 内核已完成**：工具抽象、页面工具注册、MCP 调用下发与结果回流、端到端跑通。

尚未实现：
- **M2** DOM 挂载（老项目接入）、页面快照与原子原语
- **M3** 对话回路（Chat Relay）、多页面会话跟随
- **M4** 外链嵌入（`embed.js` / iframe）
- **M5** React 声明式组件、接入文档、跨语言参考实现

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

## 文档

- [设计文档](docs/superpowers/specs/2026-11-26-ai-bridge-design.md)
- [M1 实现计划](docs/superpowers/plans/2026-11-26-ai-bridge-m1-core.md)
- [协议契约](protocol/)
