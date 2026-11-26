package core

import (
	"context"
	"encoding/json"
)

// Scope 决定工具在哪个执行域内执行。
type Scope string

const (
	// ScopeServer 工具在 Agent 应用所在的服务端进程内执行。
	ScopeServer Scope = "server"
	// ScopePage 工具在某个浏览器页面的 PageConnection 内执行。
	ScopePage Scope = "page"
)

// Annotations 是 MCP 工具注解，向模型提示副作用。
type Annotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint,omitempty"`
	DestructiveHint bool `json:"destructiveHint,omitempty"`
	IdempotentHint  bool `json:"idempotentHint,omitempty"`
}

// ToolSpec 是工具的统一描述。服务端工具与页面工具共用此结构，
// 对模型完全同构；差别仅在于 Handler 是否为 nil。
type ToolSpec struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	Scope       Scope          `json:"scope"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations *Annotations   `json:"annotations,omitempty"`
	// TimeoutMs 覆盖该工具的默认执行超时（毫秒）。0 表示使用框架默认值。
	TimeoutMs int `json:"timeoutMs,omitempty"`

	// Handler 仅 ScopeServer 使用；ScopePage 为 nil，由浏览器执行。
	Handler Handler `json:"-"`
}

// Handler 是服务端工具的执行函数。
type Handler func(ctx context.Context, args json.RawMessage, tc *ToolCtx) ToolResult

// ToolCtx 是服务端工具执行时的上下文。
type ToolCtx struct {
	SessionID   string
	SiteID      string
	UserID      string
	PageID      string
	Credentials *Credentials
}

// Clone 返回一份不共享底层数组的副本，供 Catalog 安全地附加字段。
func (s *ToolSpec) Clone() *ToolSpec {
	if s == nil {
		return nil
	}
	c := *s
	if s.Annotations != nil {
		a := *s.Annotations
		c.Annotations = &a
	}
	return &c
}
