"""ChatHandler / Turn / SSE 端点的测试。"""

import json
import sys
import pathlib
import threading
import urllib.request

import pytest

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[1]))

from ai_bridge import ChatEvent, ChatHandler, Turn, sse_response
from ai_bridge.chat import Message, PageBrief


class EchoAgent(ChatHandler):
    def handle(self, turn):
        yield ChatEvent.delta("收到：")
        yield ChatEvent.delta(turn.text)
        yield ChatEvent.done()


class CrashingAgent(ChatHandler):
    def handle(self, turn):
        yield ChatEvent.delta("开始")
        raise RuntimeError("boom")


def test_turn_from_go_json():
    """框架用 Go 的字段名（SessionID/Text/History）下发，必须能解析。"""
    payload = {
        "SessionID": "s1",
        "SiteID": "acme.com",
        "UserID": "u1",
        "Text": "帮我下单",
        "History": [
            {"role": "user", "content": "第一轮"},
            {"role": "assistant", "content": "第一轮回复"},
            {"role": "user", "content": "帮我下单"},
        ],
        "Pages": [{"pageId": "p1", "label": "订单", "route": "/orders/1", "active": True}],
    }
    turn = Turn.from_dict(payload)

    assert turn.session_id == "s1"
    assert turn.user_id == "u1"
    assert turn.text == "帮我下单"
    assert len(turn.history) == 3
    assert turn.history[0].role == "user"
    assert turn.pages[0].page_id == "p1"
    assert turn.pages[0].active is True
    assert turn.last_user_message() == "帮我下单"


def test_turn_accepts_camelcase_too():
    """也接受 camelCase，便于与其他语言实现互通。"""
    turn = Turn.from_dict({"sessionId": "s2", "userId": "u2", "text": "hi"})
    assert turn.session_id == "s2"
    assert turn.text == "hi"


def test_event_serialization():
    assert ChatEvent.delta("x").to_dict() == {"type": "delta", "text": "x"}
    assert ChatEvent.done().to_dict() == {"type": "done", "stopReason": "end_turn"}
    assert ChatEvent.error("boom").to_dict() == {"type": "error", "message": "boom"}


def _serve(handler_cls):
    server = __import__("http.server", fromlist=["HTTPServer"]).HTTPServer(
        ("127.0.0.1", 0), handler_cls
    )
    port = server.server_address[1]
    t = threading.Thread(target=server.serve_forever, daemon=True)
    t.start()
    return server, port


def _post_sse(url, payload):
    req = urllib.request.Request(
        url, data=json.dumps(payload).encode(), method="POST",
        headers={"Content-Type": "application/json"},
    )
    events = []
    with urllib.request.urlopen(req, timeout=5) as resp:
        assert resp.headers.get("Content-Type", "").startswith("text/event-stream")
        for raw in resp:
            line = raw.decode().strip()
            if line.startswith("data:"):
                events.append(json.loads(line[len("data:"):].strip()))
    return events


def test_sse_endpoint_streams_events():
    server, port = _serve(sse_response(EchoAgent()))
    try:
        events = _post_sse(f"http://127.0.0.1:{port}/chat/turn", {"Text": "下单"})
    finally:
        server.shutdown()

    assert events[0] == {"type": "delta", "text": "收到："}
    assert events[1] == {"type": "delta", "text": "下单"}
    assert events[-1]["type"] == "done"


def test_sse_endpoint_reports_handler_crash():
    server, port = _serve(sse_response(CrashingAgent()))
    try:
        events = _post_sse(f"http://127.0.0.1:{port}/chat/turn", {"Text": "x"})
    finally:
        server.shutdown()

    assert events[0]["type"] == "delta"
    assert events[-1]["type"] == "error"
    assert "boom" in events[-1]["message"]


def test_sse_endpoint_404_on_other_path():
    server, port = _serve(sse_response(EchoAgent()))
    try:
        req = urllib.request.Request(
            f"http://127.0.0.1:{port}/wrong", data=b"{}", method="POST"
        )
        # HTTP/1.0 下服务端 send_error 后立刻关闭连接，
        # 客户端可能拿到 HTTPError(404) 也可能遇到连接重置 —— 两者都算「拒绝」。
        try:
            with urllib.request.urlopen(req, timeout=5) as resp:
                assert resp.status != 200, "wrong path must not be served"
        except urllib.error.HTTPError as e:
            assert e.code == 404
        except (ConnectionError, urllib.error.URLError):
            pass  # 连接被拒同样正确
    finally:
        server.shutdown()
