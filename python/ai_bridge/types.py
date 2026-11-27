"""与 protocol/tool.schema.json 对应的数据类型。

这些类型是跨语言契约的 Python 侧表示。字段名与 JSON 一致，
以便直接序列化/反序列化。
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Dict, List, Optional


class StopReason(str):
    """回合结束原因。与 Go 侧的 core.StopReason 对应。"""

    END_TURN = "end_turn"
    MAX_TOKENS = "max_tokens"
    CANCELLED = "cancelled"
    ERROR = "error"


@dataclass
class Attachment:
    """用户消息中的一个附件。"""

    kind: str  # image | file
    name: Optional[str] = None
    url: Optional[str] = None

    def to_dict(self) -> Dict[str, Any]:
        out: Dict[str, Any] = {"kind": self.kind}
        if self.name is not None:
            out["name"] = self.name
        if self.url is not None:
            out["url"] = self.url
        return out


@dataclass
class Credentials:
    """宿主透传的用户凭证。

    框架不解析、不持久化；这里只是承载值以便业务代码使用。
    """

    type: str = "bearer"  # bearer | cookie | header
    value: Optional[str] = None
    headers: Optional[Dict[str, str]] = None

    @classmethod
    def from_dict(cls, data: Optional[Dict[str, Any]]) -> Optional["Credentials"]:
        if not data:
            return None
        return cls(
            type=data.get("type", "bearer"),
            value=data.get("value"),
            headers=data.get("headers"),
        )


@dataclass
class ToolSpec:
    """工具描述。服务端工具与页面工具同构。"""

    name: str
    description: str
    input_schema: Dict[str, Any] = field(default_factory=dict)
    title: Optional[str] = None
    scope: str = "server"
    annotations: Optional[Dict[str, bool]] = None
    timeout_ms: int = 0

    @classmethod
    def from_dict(cls, data: Dict[str, Any]) -> "ToolSpec":
        return cls(
            name=data["name"],
            description=data.get("description", ""),
            input_schema=data.get("inputSchema", {}),
            title=data.get("title"),
            scope=data.get("scope", "server"),
            annotations=data.get("annotations"),
            timeout_ms=data.get("timeoutMs", 0),
        )
