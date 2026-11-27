"""AI-Bridge 的 Python 参考实现。

按 ``protocol/`` 下的契约（JSON Schema + WS 消息表）实现的最小客户端，
用于跨语言接入。仅依赖 Python 标准库。

主要入口：

- :class:`McpClient` —— Agent 侧：发现并调用工具
- :class:`ChatHandler` —— Agent 侧：实现对话回合
- :func:`sse_response` —— 把 ChatHandler 包装成 HTTP SSE 端点
"""

from .client import McpClient, Tool, CallResult
from .chat import ChatHandler, ChatEvent, Turn, Message, PageBrief, sse_response
from .errors import BridgeError, RpcError, ToolError
from .types import Attachment, Credentials, StopReason

__version__ = "0.1.0"

__all__ = [
    "McpClient",
    "Tool",
    "CallResult",
    "ChatHandler",
    "ChatEvent",
    "Turn",
    "Message",
    "PageBrief",
    "sse_response",
    "BridgeError",
    "RpcError",
    "ToolError",
    "Attachment",
    "Credentials",
    "StopReason",
    "__version__",
]
