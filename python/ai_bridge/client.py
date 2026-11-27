"""MCP 客户端：通过 Streamable HTTP（JSON-RPC 2.0）与框架通信。

对应 Go 的 ``pkg/agent`` 包。仅依赖标准库。

端点约定：``POST {base_url}/mcp/{session_id}``，请求体是 JSON-RPC，
响应体是 JSON（本实现不消费 SSE 通知流，只做请求/响应）。
"""

from __future__ import annotations

import json
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from typing import Any, Dict, List, Optional

from .errors import RpcError
from .types import ToolSpec


@dataclass
class Tool:
    """MCP 侧看到的工具（tools/list 的一项）。"""

    name: str
    description: str
    input_schema: Dict[str, Any] = field(default_factory=dict)
    title: Optional[str] = None

    @classmethod
    def from_dict(cls, data: Dict[str, Any]) -> "Tool":
        return cls(
            name=data["name"],
            description=data.get("description", ""),
            input_schema=data.get("inputSchema", {}),
            title=data.get("title"),
        )


@dataclass
class Content:
    """tools/call 返回的一个内容块。"""

    type: str
    text: str


@dataclass
class CallResult:
    """tools/call 的结果。"""

    content: List[Content] = field(default_factory=list)
    is_error: bool = False

    @property
    def text(self) -> str:
        """把内容块拼接为单个字符串。"""
        return "\n".join(c.text for c in self.content)

    def json(self) -> Any:
        """把第一个内容块解析为 JSON。若不是合法 JSON 返回 None。"""
        if not self.content:
            return None
        try:
            return json.loads(self.content[0].text)
        except (json.JSONDecodeError, TypeError):
            return None

    @classmethod
    def from_dict(cls, data: Dict[str, Any]) -> "CallResult":
        return cls(
            content=[Content(type=c.get("type", "text"), text=c.get("text", ""))
                     for c in data.get("content", [])],
            is_error=bool(data.get("isError", False)),
        )


class McpClient:
    """最小 MCP 客户端。

    用法::

        client = McpClient("https://ai-bridge.example.com", "session-id")
        client.initialize()
        tools = client.list_tools()
        result = client.call_tool("order.submit", {"sku": "A-1"})
    """

    PROTOCOL_VERSION = "2025-06-18"
    CLIENT_NAME = "ai-bridge-python"
    CLIENT_VERSION = "0.1.0"

    def __init__(
        self,
        base_url: str,
        session_id: str,
        *,
        timeout: float = 60.0,
        headers: Optional[Dict[str, str]] = None,
    ) -> None:
        self.base_url = base_url.rstrip("/")
        self.session_id = session_id
        self.timeout = timeout
        self.headers = dict(headers or {})
        self._next_id = 0

    # --- 内部 ---

    def _call(self, method: str, params: Optional[Dict[str, Any]] = None) -> Any:
        self._next_id += 1
        payload = {
            "jsonrpc": "2.0",
            "id": self._next_id,
            "method": method,
        }
        if params is not None:
            payload["params"] = params

        url = f"{self.base_url}/mcp/{self.session_id}"
        body = json.dumps(payload).encode("utf-8")
        req = urllib.request.Request(url, data=body, method="POST")
        req.add_header("Content-Type", "application/json")
        req.add_header("Accept", "application/json, text/event-stream")
        for k, v in self.headers.items():
            req.add_header(k, v)

        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                raw = resp.read()
        except urllib.error.HTTPError as e:
            detail = e.read().decode("utf-8", "replace")
            raise RpcError(e.code, detail) from e
        except urllib.error.URLError as e:
            raise RpcError(-32000, f"transport error: {e.reason}") from e

        try:
            parsed = json.loads(raw)
        except json.JSONDecodeError as e:
            raise RpcError(-32700, f"invalid JSON response: {e}") from e

        if "error" in parsed and parsed["error"]:
            err = parsed["error"]
            raise RpcError(err.get("code", -32603), err.get("message", "unknown error"))

        return parsed.get("result")

    # --- 公开 API ---

    def initialize(self) -> Dict[str, Any]:
        """完成 MCP 握手。"""
        result = self._call("initialize", {
            "protocolVersion": self.PROTOCOL_VERSION,
            "capabilities": {},
            "clientInfo": {"name": self.CLIENT_NAME, "version": self.CLIENT_VERSION},
        })
        return result or {}

    def list_tools(self) -> List[Tool]:
        """返回当前会话可见的全部工具。"""
        result = self._call("tools/list")
        tools = (result or {}).get("tools", [])
        return [Tool.from_dict(t) for t in tools]

    def list_tool_specs(self) -> List[ToolSpec]:
        """与 list_tools 相同，但返回带 scope/annotations 的完整描述。"""
        result = self._call("tools/list")
        tools = (result or {}).get("tools", [])
        return [ToolSpec.from_dict(t) for t in tools]

    def call_tool(self, name: str, arguments: Optional[Dict[str, Any]] = None) -> CallResult:
        """调用一个工具。

        注意：工具执行业务失败时**不抛异常**，而是返回
        ``is_error=True`` 的结果 —— 与 MCP 语义一致，便于把错误喂回模型。
        仅传输/协议错误才抛 :class:`RpcError`。
        """
        result = self._call("tools/call", {"name": name, "arguments": arguments or {}})
        return CallResult.from_dict(result or {})

    def list_pages(self) -> List[Dict[str, Any]]:
        """框架内置工具：列出会话内可被操作的页面。"""
        data = self.call_tool("list_pages").json()
        return data if isinstance(data, list) else []
