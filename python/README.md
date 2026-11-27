# AI-Bridge Python 参考实现

按 `protocol/` 下的契约实现的最小客户端，用于**跨语言接入**：

- `McpClient` —— 通过 Streamable HTTP（JSON-RPC 2.0）与框架的 MCP 端点通信；
- `ChatHandler` —— 实现 `POST /chat/turn`（SSE 流式响应），供框架回调；
- 仅依赖标准库，无第三方运行时依赖。

## 用法

### 1. 作为 Agent 侧（拿工具、调工具）

```python
from ai_bridge import McpClient

client = McpClient("https://ai-bridge.example.com", session_id="<sessionId>")
client.initialize()

for tool in client.list_tools():
    print(tool.name, tool.description)   # Tool 是 dataclass

# 需要完整字段（scope/annotations）时：
for spec in client.list_tool_specs():
    print(spec.name, spec.scope, spec.annotations)

result = client.call_tool("order.submit", {"sku": "A-1"})
print(result.text)
```

### 2. 作为 ChatHandler 服务（框架回调你）

```python
from http.server import ThreadingHTTPServer
from ai_bridge import ChatHandler, ChatEvent, sse_response

class MyAgent(ChatHandler):
    def handle(self, turn):
        # 在这里跑你的 LLM loop；需要时用 McpClient 调工具
        yield ChatEvent.delta("收到：" + turn.text)
        yield ChatEvent.done("end_turn")

# 必须用 ThreadingHTTPServer：单线程 HTTPServer 会让 SSE 流串行化，
# 第二个回合要等第一个回合的流结束才能开始。
server = ThreadingHTTPServer(("0.0.0.0", 9000), sse_response(MyAgent()))
server.serve_forever()
```

然后在框架侧配置：

```bash
AI_BRIDGE_CHAT_URL=http://localhost:9000/chat/turn ./ai-bridge
```

## 协议契约

字段定义以 `protocol/tool.schema.json` 与 `protocol/ws-messages.md` 为准。
本实现与之保持一致；若发现不一致，以协议文件为准并提 issue。
