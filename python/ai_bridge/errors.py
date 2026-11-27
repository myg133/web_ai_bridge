"""异常类型。"""


class BridgeError(Exception):
    """AI-Bridge 相关错误的基类。"""


class RpcError(BridgeError):
    """JSON-RPC 层错误（协议、传输或服务端拒绝）。"""

    def __init__(self, code: int, message: str):
        self.code = code
        self.message = message
        super().__init__(f"mcp error {code}: {message}")


class ToolError(BridgeError):
    """工具执行失败（业务错误，工具已正常返回 isError）。"""

    def __init__(self, code: str, message: str, retriable: bool = False):
        self.code = code
        self.message = message
        self.retriable = retriable
        super().__init__(f"{code}: {message}")
