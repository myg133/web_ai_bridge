package core

import (
	"encoding/json"
	"errors"
)

// 错误码。retriable 表示模型重试同一调用有可能成功。
const (
	ErrInvalidTool   = "INVALID_TOOL"
	ErrInvalidArgs   = "INVALID_ARGS"
	ErrPageGone      = "PAGE_GONE"
	ErrTimeout       = "TIMEOUT"
	ErrUserCancelled = "USER_CANCELLED"
	ErrInvalidHandle = "INVALID_HANDLE"
	ErrToolError     = "TOOL_ERROR"
	ErrNoTargetPage  = "NO_TARGET_PAGE"
)

// Go 侧的哨兵错误（用于返回 error，而非作为 ToolError.Code 字符串）。
var (
	// ErrDuplicateTool 表示重复注册同名服务端工具。
	ErrDuplicateTool = errors.New("tool already registered")
	// ErrInvalidToolSpec 表示工具定义不合法。
	ErrInvalidToolSpec = errors.New("invalid tool spec")
)

// ToolError 是工具失败的归一化描述。
type ToolError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retriable bool   `json:"retriable"`
}

// UIPayload 是可选的、面向前端而非模型的载荷。
type UIPayload struct {
	Kind    string `json:"kind"`
	Payload any    `json:"payload,omitempty"`
}

// ToolResult 是所有工具执行路径的统一返回类型。
// 工具失败永远表达为 OK=false 的 ToolResult，而不是 error，
// 以便直接映射为 MCP 的 isError 响应而不中断 Agent 回合。
type ToolResult struct {
	OK    bool       `json:"ok"`
	Data  any        `json:"data,omitempty"`
	Error *ToolError `json:"error,omitempty"`
	UI    *UIPayload `json:"ui,omitempty"`
}

// OKResult 构造一个成功结果。
func OKResult(data any) ToolResult {
	return ToolResult{OK: true, Data: data}
}

// Fail 构造一个失败结果。
func Fail(code, message string, retriable bool) ToolResult {
	return ToolResult{OK: false, Error: &ToolError{Code: code, Message: message, Retriable: retriable}}
}

// WithUI 返回附带 UI 载荷的副本。
func (r ToolResult) WithUI(kind string, payload any) ToolResult {
	r.UI = &UIPayload{Kind: kind, Payload: payload}
	return r
}

// MarshalJSON 保证 data 中出现的 json.RawMessage 被原样内联，
// 而不是被再次编码成 base64 字符串。
func (r ToolResult) MarshalJSON() ([]byte, error) {
	type alias struct {
		OK    bool       `json:"ok"`
		Data  any        `json:"data,omitempty"`
		Error *ToolError `json:"error,omitempty"`
		UI    *UIPayload `json:"ui,omitempty"`
	}
	aux := alias{OK: r.OK, Error: r.Error, UI: r.UI}
	if raw, ok := r.Data.(json.RawMessage); ok {
		aux.Data = raw
	} else {
		aux.Data = r.Data
	}
	return json.Marshal(aux)
}
