package core

import (
	"context"
	"time"
)

// ChatEventType 是对话回合中事件流的类型。
type ChatEventType string

const (
	// ChatEventDelta 是流式文本增量。
	ChatEventDelta ChatEventType = "delta"
	// ChatEventDone 表示回合正常结束。
	ChatEventDone ChatEventType = "done"
	// ChatEventError 表示回合异常结束。
	ChatEventError ChatEventType = "error"
	// ChatEventTool 表示 agent 的一次工具调用（用于展示执行步骤）。
	// 它不是文本增量，前端应把它渲染成步骤而不是消息气泡。
	ChatEventTool ChatEventType = "tool"
)

// StopReason 描述回合结束的原因。
type StopReason string

const (
	// StopEndTurn 表示模型正常说完了。
	StopEndTurn StopReason = "end_turn"
	// StopMaxTokens 表示因长度上限截断。
	StopMaxTokens StopReason = "max_tokens"
	// StopCancelled 表示被用户取消。
	StopCancelled StopReason = "cancelled"
	// StopError 表示发生错误。
	StopError StopReason = "error"
)

// Attachment 是用户消息中的一个附件。
type Attachment struct {
	Kind string `json:"kind"` // image | file
	Name string `json:"name,omitempty"`
	URL  string `json:"url,omitempty"`
}

// PageBrief 是传给 Agent 的页面摘要。
type PageBrief struct {
	PageID string `json:"pageId"`
	Label  string `json:"label"`
	Route  string `json:"route,omitempty"`
	Active bool   `json:"active"`
}

// Turn 是一次对话回合的输入。
//
// History 是框架持有的完整会话历史（权威副本），Agent 应用不应自行维护历史。
// Tools 是当前会话可见的工具表（已按同名消歧规则渲染），仅供 Agent 参考；
// 实际调用走 MCP 的 tools/call。
type Turn struct {
	SessionID string
	SiteID    string
	UserID    string
	Text      string
	History   []Message
	Tools     []ToolSpec
	Pages     []PageBrief
	// Attachments 是本轮用户消息携带的附件。
	Attachments []Attachment
	// AgentBinding 是上回合 sidecar 回传的绑定；为空表示首次调用。
	AgentBinding *AgentBinding
	// TrustLevel 是本次会话允许的信任度，供 agent 参考
	//（真正的强制校验在 Executor 里，这里是让 agent 少做无用尝试）。
	TrustLevel TrustLevel
}

// ChatEvent 是回合事件流中的一项。
type ChatEvent struct {
	Type       ChatEventType `json:"type"`
	Text       string        `json:"text,omitempty"`
	StopReason StopReason    `json:"stopReason,omitempty"`
	Message    string        `json:"message,omitempty"`
	// Tool 非空时表示一次工具调用步骤（Type == ChatEventTool）。
	Tool *ToolStep `json:"tool,omitempty"`
	// Binding 非空时表示外部 agent 的会话绑定（M6.2 起使用）。
	//
	// 该事件只由框架消费（写入 ConversationSession），**不转发给浏览器** ——
	// agent 的内部会话 id 不应暴露到前端。
	Binding *AgentBinding `json:"binding,omitempty"`
}

// ToolStep 描述 agent 的一次工具调用，供 UI 展示「执行步骤」。
type ToolStep struct {
	// Phase 是 "start" 或 "end"。
	Phase string `json:"phase"`
	// Name 是工具名（已去掉 mcp__server__ 前缀）。
	Name string `json:"name"`
	// Args 是调用参数（可能被截断，仅供展示）。
	Args string `json:"args,omitempty"`
	// OK 仅在 phase=="end" 时有意义。
	OK bool `json:"ok,omitempty"`
	// Summary 是结果摘要（截断后，仅供展示）。
	Summary string `json:"summary,omitempty"`
	// DurationMs 仅在 phase=="end" 时有意义。
	DurationMs int64 `json:"durationMs,omitempty"`
}

// AgentBinding 记录会话绑定的外部 agent 上下文。
//
// 由 sidecar 在回合中回传，框架持久化并随每次 Turn 下发，
// 使 sidecar 可以无状态（映射的真相在框架侧）。
type AgentBinding struct {
	// Engine 是 agent 类型（如 "pi" / "codex"）。
	Engine string `json:"engine"`
	// AgentSession 是 agent 自己的会话 id（用于 resume）。
	AgentSession string `json:"agentSession"`
	// BoundAt 是绑定建立时间。
	BoundAt time.Time `json:"boundAt"`
}

// ChatHandler 由 Agent 应用实现，负责跑自己的 LLM loop。
type ChatHandler interface {
	// Handle 处理一个回合。返回的事件通道会在回合结束时关闭。
	// 实现方应在 ctx 被取消时尽快停止并关闭通道。
	Handle(ctx context.Context, turn Turn) (<-chan ChatEvent, error)
}
