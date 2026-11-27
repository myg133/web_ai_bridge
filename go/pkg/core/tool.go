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
	// MinTrust 是执行该工具所需的最低信任度。
	//
	// 由工具自身声明，不是框架猜的 —— 这样 order.submit 永远是 TrustAct，
	// 不因站点把默认信任度调宽松而被误放行。0 表示未指定，由
	// EffectiveMinTrust() 按 scope 与 annotations 推断。
	MinTrust TrustLevel `json:"minTrust,omitempty"`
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

// EffectiveMinTrust 返回该工具实际要求的最低信任度。
//
// 推断规则（MinTrust 未显式指定时）：
//   - ReadOnlyHint        → TrustGuide
//   - DestructiveHint     → TrustAct
//   - 服务端工具           → TrustAct（可能产生任意副作用，无法自动判定）
//   - 其余页面工具         → TrustAssist（可能修改页面状态但未必提交）
func (s *ToolSpec) EffectiveMinTrust() TrustLevel {
	if s.MinTrust != 0 {
		return s.MinTrust.Clamp()
	}
	if s.Annotations != nil {
		if s.Annotations.DestructiveHint {
			return TrustAct
		}
		if s.Annotations.ReadOnlyHint {
			return TrustGuide
		}
	}
	if s.Scope == ScopeServer {
		return TrustAct
	}
	return TrustAssist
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
