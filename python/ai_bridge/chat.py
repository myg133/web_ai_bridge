"""对话回合：ChatHandler 抽象与 SSE 端点。

框架通过 ``POST /chat/turn`` 回调 Agent 应用，Agent 用 SSE 流式返回事件。
本模块把 :class:`ChatHandler` 包装成标准库 ``HTTPServer`` 可用的处理器。

与 Go 侧的对应关系：

- ``core.ChatHandler``  ↔ :class:`ChatHandler`
- ``core.Turn``         ↔ :class:`Turn`
- ``core.ChatEvent``    ↔ :class:`ChatEvent`
"""

from __future__ import annotations

import json
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler
from typing import Any, Dict, Iterable, List, Optional

from .types import Attachment, Credentials, StopReason


@dataclass
class Message:
    """会话历史中的一条消息。"""

    role: str
    content: str
    at: Optional[str] = None  # RFC3339 时间戳

    @classmethod
    def from_dict(cls, data: Dict[str, Any]) -> "Message":
        return cls(role=data.get("role", "user"),
                   content=data.get("content", ""),
                   at=data.get("at"))


@dataclass
class PageBrief:
    """页面摘要。"""

    page_id: str
    label: str
    route: Optional[str] = None
    active: bool = False

    @classmethod
    def from_dict(cls, data: Dict[str, Any]) -> "PageBrief":
        return cls(
            page_id=data.get("pageId", ""),
            label=data.get("label", ""),
            route=data.get("route"),
            active=bool(data.get("active", False)),
        )


@dataclass
class Turn:
    """一次对话回合的输入。

    ``history`` 是框架持有的**完整**会话历史（权威副本）。
    Agent 应用不应自行维护历史 —— 每次回合都从 ``history`` 读取。
    """

    session_id: str
    site_id: str
    user_id: str
    text: str
    history: List[Message] = field(default_factory=list)
    tools: List[Dict[str, Any]] = field(default_factory=list)
    pages: List[PageBrief] = field(default_factory=list)
    attachments: List[Attachment] = field(default_factory=list)

    @classmethod
    def from_dict(cls, data: Dict[str, Any]) -> "Turn":
        return cls(
            session_id=data.get("SessionID", data.get("sessionId", "")),
            site_id=data.get("SiteID", data.get("siteId", "")),
            user_id=data.get("UserID", data.get("userId", "")),
            text=data.get("Text", data.get("text", "")),
            history=[Message.from_dict(m) for m in data.get("History", data.get("history", []) or [])],
            tools=data.get("Tools", data.get("tools", []) or []),
            pages=[PageBrief.from_dict(p) for p in data.get("Pages", data.get("pages", []) or [])],
            attachments=[Attachment(**a) for a in (data.get("Attachments", data.get("attachments")) or [])],
        )

    def last_user_message(self) -> Optional[str]:
        """返回历史里最后一条 user 消息（即本轮输入）。"""
        for m in reversed(self.history):
            if m.role == "user":
                return m.content
        return None


@dataclass
class ChatEvent:
    """回合事件流中的一项。"""

    type: str  # delta | done | error
    text: str = ""
    stop_reason: str = ""
    message: str = ""

    @classmethod
    def delta(cls, text: str) -> "ChatEvent":
        return cls(type="delta", text=text)

    @classmethod
    def done(cls, stop_reason: str = StopReason.END_TURN) -> "ChatEvent":
        return cls(type="done", stop_reason=stop_reason)

    @classmethod
    def error(cls, message: str) -> "ChatEvent":
        return cls(type="error", message=message)

    def to_dict(self) -> Dict[str, Any]:
        out: Dict[str, Any] = {"type": self.type}
        if self.text:
            out["text"] = self.text
        if self.stop_reason:
            out["stopReason"] = self.stop_reason
        if self.message:
            out["message"] = self.message
        return out


class ChatHandler:
    """由 Agent 应用实现：跑自己的 LLM loop，逐条产出事件。

    子类应覆盖 :meth:`handle`，返回（或 yield）:class:`ChatEvent` 序列。
    最后一个事件应是 done 或 error。
    """

    def handle(self, turn: Turn) -> Iterable[ChatEvent]:
        raise NotImplementedError


def sse_response(handler: ChatHandler, path: str = "/chat/turn") -> type:
    """把 ChatHandler 包装成一个 ``BaseHTTPRequestHandler`` 子类。

    用法::

        from http.server import ThreadingHTTPServer
        server = ThreadingHTTPServer(("0.0.0.0", 9000), sse_response(MyAgent()))

    只处理 ``POST {path}``，其余请求返回 404。

    **务必配 ThreadingHTTPServer**：单线程 ``HTTPServer`` 会让多个回合的
    SSE 流串行化，第二个请求要等第一个流写完才能开始。
    """

    class Handler(BaseHTTPRequestHandler):
        # 用 HTTP/1.0：SSE 流靠关闭连接结束，无需 chunked 编码。
        protocol_version = "HTTP/1.0"

        def do_POST(self) -> None:  # noqa: N802 (stdlib naming)
            if self.path.split("?")[0] != path:
                self.send_error(404, "not found")
                return

            length = int(self.headers.get("Content-Length", "0"))
            raw = self.rfile.read(length) if length else b"{}"
            try:
                payload = json.loads(raw or b"{}")
            except json.JSONDecodeError:
                self.send_error(400, "invalid JSON")
                return

            turn = Turn.from_dict(payload)

            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Cache-Control", "no-cache")
            # 不声明 Content-Length：用「关闭连接」表示流结束。
            # 这与 HTTP/1.0 语义一致，客户端读到 EOF 即停止。
            self.send_header("Connection", "close")
            self.end_headers()

            try:
                for event in handler.handle(turn):
                    payload = json.dumps(event.to_dict(), ensure_ascii=False)
                    self.wfile.write(f"data: {payload}\n\n".encode("utf-8"))
                    self.wfile.flush()
                    if event.type in ("done", "error"):
                        break
            except BrokenPipeError:
                # 客户端断开（用户取消）；不必报错
                return
            except Exception as exc:  # noqa: BLE001 - 兜底，避免连接悬挂
                err = ChatEvent.error(f"handler crashed: {exc}")
                payload = json.dumps(err.to_dict(), ensure_ascii=False)
                try:
                    self.wfile.write(f"data: {payload}\n\n".encode("utf-8"))
                    self.wfile.flush()
                except BrokenPipeError:
                    pass

        def log_message(self, fmt: str, *args: Any) -> None:
            # 默认实现打到 stderr；改为静默，避免污染宿主日志
            return

    return Handler
