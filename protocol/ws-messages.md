# AI-Bridge WebSocket 协议

端点：`GET /ws`（升级为 WebSocket）。所有帧为 JSON 文本。

## 上行（浏览器 → 框架）

| type | payload | 说明 |
|---|---|---|
| `page.hello` | `{ clientId, sessionId?, userToken?, credentialType?, capabilities: string[], page: { route, title, url, origin } }` | 建连后首帧。`sessionId` 为空则新建/加入该用户的活动会话 |
| `tool.register` | `{ tools: ToolSpec[] }` | 注册本页面提供的工具 |
| `tool.unregister` | `{ names: string[] }` | 移除工具 |
| `tool.result` | `{ invokeId, result: ToolResult, snapshotRev?: number }` | 工具执行结果 |
| `snapshot.update` | `{ snapshot: object }` | 页面结构变化上报（M2 使用） |
| `chat.message` | `{ text, attachments? }` | 用户输入（M3） |
| `chat.cancel` | `{ turnId }` | 取消回合（M3） |
| `ping` | `{ ts: number }` | 心跳 |

## 下行（框架 → 浏览器）

| type | payload | 说明 |
|---|---|---|
| `page.ready` | `{ clientId, pageId, sessionId, userId }` | 建连确认 |
| `tool.invoke` | `{ invokeId, pageId, name, args: object, credentials?, timeoutMs? }` | 下发工具调用 |
| `tool.revoke` | `{ names: string[] }` | 框架摘除工具 |
| `conversation.switched` | `{ sessionId, reason }` | 会话切换（M3） |
| `snapshot.request` | `{ reason }` | 请求重推快照（M2） |
| `chat.delta` | `{ turnId, text }` | 流式增量（M3） |
| `chat.done` | `{ turnId, stopReason }` | 回合结束（M3） |
| `chat.error` | `{ turnId, message }` | 回合异常（M3） |
| `ping` | `{ ts: number }` | 心跳 |

## 凭证

`userToken` 与 `credentialType`（`bearer` | `cookie` | `header`）在 `page.hello` 中声明。
`credentials` 在 `tool.invoke` 中回传给浏览器 SDK，由 SDK 落到 HTTP 请求上。

## 心跳与重连

服务端 30s 未收到 `ping` 判定断连。客户端指数退避重连（1s 起，上限 30s），
重连时重发 `page.hello`（携带原 `clientId`）与 `tool.register`。
