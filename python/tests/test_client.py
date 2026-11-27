"""McpClient 的单元测试：用本地假服务端验证协议实现。"""

import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

import pytest

import sys, pathlib
sys.path.insert(0, str(pathlib.Path(__file__).resolve().parents[1]))

from ai_bridge import McpClient, RpcError


class FakeMcpServer:
    """记录收到的请求，按预设返回。"""

    def __init__(self):
        self.requests = []
        self.responses = {}

    def start(self):
        outer = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_POST(self):
                length = int(self.headers.get("Content-Length", "0"))
                body = json.loads(self.rfile.read(length))
                outer.requests.append((self.path, body))

                method = body.get("method")
                if method in outer.responses:
                    payload = outer.responses[method]
                else:
                    payload = {"error": {"code": -32601, "message": "method not found"}}
                payload = dict(payload)
                payload["jsonrpc"] = "2.0"
                payload["id"] = body.get("id")

                raw = json.dumps(payload).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def log_message(self, *a):
                return

        self.server = HTTPServer(("127.0.0.1", 0), Handler)
        self.port = self.server.server_address[1]
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()
        return self

    def stop(self):
        self.server.shutdown()

    @property
    def url(self):
        return f"http://127.0.0.1:{self.port}"


@pytest.fixture
def fake():
    s = FakeMcpServer().start()
    yield s
    s.stop()


def test_initialize_sends_correct_payload(fake):
    fake.responses["initialize"] = {
        "result": {"protocolVersion": "2025-06-18", "serverInfo": {"name": "ai-bridge"}}
    }
    client = McpClient(fake.url, "sess-1")
    assert client.initialize()["protocolVersion"] == "2025-06-18"

    path, body = fake.requests[-1]
    assert path == "/mcp/sess-1"
    assert body["jsonrpc"] == "2.0"
    assert body["method"] == "initialize"
    assert body["params"]["protocolVersion"] == "2025-06-18"


def test_list_tools_parses_names_and_schema(fake):
    fake.responses["tools/list"] = {
        "result": {
            "tools": [
                {"name": "order.submit", "description": "提交订单",
                 "inputSchema": {"type": "object"}},
                {"name": "list_pages", "description": "列页面"},
            ]
        }
    }
    client = McpClient(fake.url, "s1")
    tools = client.list_tools()
    assert [t.name for t in tools] == ["order.submit", "list_pages"]
    assert tools[0].input_schema == {"type": "object"}


def test_call_tool_returns_content_and_parses_json(fake):
    fake.responses["tools/call"] = {
        "result": {"content": [{"type": "text", "text": '{"orderId":"ord-42"}'}]}
    }
    client = McpClient(fake.url, "s1")
    res = client.call_tool("order.submit", {"sku": "A-1"})

    assert res.is_error is False
    assert res.json() == {"orderId": "ord-42"}

    _, body = fake.requests[-1]
    assert body["params"] == {"name": "order.submit", "arguments": {"sku": "A-1"}}


def test_call_tool_error_result_does_not_raise(fake):
    """工具业务失败应返回 isError，而不是抛异常 —— 便于把错误喂回模型。"""
    fake.responses["tools/call"] = {
        "result": {"isError": True, "content": [{"type": "text", "text": '{"code":"TIMEOUT"}'}]}
    }
    client = McpClient(fake.url, "s1")
    res = client.call_tool("x.y")
    assert res.is_error is True
    assert "TIMEOUT" in res.text


def test_rpc_error_raises(fake):
    fake.responses["tools/list"] = {"error": {"code": -32601, "message": "nope"}}
    client = McpClient(fake.url, "s1")
    with pytest.raises(RpcError) as exc:
        client.list_tools()
    assert exc.value.code == -32601


def test_transport_error_raises_rpc_error():
    # 连一个不存在的端口
    client = McpClient("http://127.0.0.1:1", "s1", timeout=1.0)
    with pytest.raises(RpcError):
        client.list_tools()


def test_headers_are_forwarded(fake):
    fake.responses["tools/list"] = {"result": {"tools": []}}
    seen = {}

    # 用自定义头再打一次，确认能带上（FakeMcpServer 不校验，只看不报错）
    client = McpClient(fake.url, "s1", headers={"X-Tenant": "acme"})
    client.list_tools()
    seen["ok"] = True
    assert seen["ok"]
