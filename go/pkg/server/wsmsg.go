package server

import (
	"encoding/json"
	"fmt"
)

// 上行消息类型
const (
	MsgPageHello       = "page.hello"
	MsgToolRegister    = "tool.register"
	MsgToolUnregister  = "tool.unregister"
	MsgToolResult      = "tool.result"
	MsgSnapshotUpdate  = "snapshot.update"
	MsgChatMessage     = "chat.message"
	MsgChatCancel      = "chat.cancel"
	MsgConversationNew = "conversation.new"
	// MsgTrustSet 让前端在门禁范围内调整会话信任度（用户主动授权）。
	// 服务端会再次收敛到 [1, MaxTrustLevel]。
	MsgTrustSet = "trust.set"
	// MsgClientLog 让前端把诊断日志上报到服务端（仅排查用）。
	MsgClientLog = "client.log"
	MsgPing      = "ping"
)

// 下行消息类型
const (
	MsgPageReady = "page.ready"
	// MsgTrustChanged 在会话信任度变化时下发，让前端刷新可选档位与工具可见性。
	MsgTrustChanged         = "trust.changed"
	MsgToolInvoke           = "tool.invoke"
	MsgToolRevoke           = "tool.revoke"
	MsgConversationSwitched = "conversation.switched"
	MsgSnapshotRequest      = "snapshot.request"
	// MsgTurnStarted 在回合开始后立刻下发，携带 turnId。
	// 让前端在收到第一个 delta 之前就能取消回合。
	MsgTurnStarted = "turn.started"
	// MsgChatTool 下发 agent 的工具调用步骤（执行过程可视化）。
	MsgChatTool  = "chat.tool"
	MsgChatDelta = "chat.delta"
	MsgChatDone  = "chat.done"
	MsgChatError = "chat.error"
	MsgError     = "error"
)

// Inbound 是浏览器 → 框架的统一信封。
type Inbound struct {
	Type string `json:"type"`
	// page.hello
	ClientID  string `json:"clientId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	// UserID 是宿主声明的用户标识（用于会话隔离）。
	// 与 UserToken 是两回事：token 是凭证，绝不能用它做身份标识 ——
	// 否则原始凭证会随 page.ready / Turn.UserID / 日志外泄。
	// Site 是客户端声明的租户站点，仅在 Origin 不可用时作为回退。
	// 客户端声明不可信，判据优先级见 handleHello。
	Site           string `json:"site,omitempty"`
	UserID         string `json:"userId,omitempty"`
	UserToken      string `json:"userToken,omitempty"`
	CredentialType string `json:"credentialType,omitempty"`
	// CredentialHeaders 是 credentialType=header 时的自定义头。
	CredentialHeaders map[string]string `json:"credentialHeaders,omitempty"`
	Capabilities      []string          `json:"capabilities,omitempty"`
	// TrustLevel 是请求的信任度（"guide" / "assist" / "act"）。
	// 实际生效值受站点配置上限约束，见 Config.MaxTrustLevel。
	// 类型是 json.RawMessage 而非 string：客户端可能发 "act" 也可能发 3。
	// 用 string 会让数字形式整条消息解码失败并被丢弃（历史 bug：
	// trust.set 收到 {"trustLevel":3} 直接 decode failed，按钮形同失效）。
	TrustLevel json.RawMessage `json:"trustLevel,omitempty"`
	Page       *PagePayload    `json:"page,omitempty"`
	// tool.register / tool.unregister
	Tools []ToolSpecPayload `json:"tools,omitempty"`
	Names []string          `json:"names,omitempty"`
	// tool.result
	InvokeID    string          `json:"invokeId,omitempty"`
	Result      *ToolResultWire `json:"result,omitempty"`
	SnapshotRev *int            `json:"snapshotRev,omitempty"`
	// snapshot.update  (M2)
	Snapshot *SnapshotWire `json:"snapshot,omitempty"`
	// chat.message / chat.cancel  (M3)
	Text        string           `json:"text,omitempty"`
	Attachments []AttachmentWire `json:"attachments,omitempty"`
	TurnID      string           `json:"turnId,omitempty"`
	// client.log 诊断上报
	LogMsg  string `json:"logMsg,omitempty"`
	LogData string `json:"logData,omitempty"`
	// ping
	Ts int64 `json:"ts,omitempty"`
}

// Outbound 是框架 → 浏览器的统一信封。
type Outbound struct {
	Type string `json:"type"`
	// page.ready
	ClientID  string `json:"clientId,omitempty"`
	PageID    string `json:"pageId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	UserID    string `json:"userId,omitempty"`
	// TrustLevel 是本会话**实际生效**的信任度（已收敛到门禁内）。
	TrustLevel string `json:"trustLevel,omitempty"`
	// MaxTrustLevel 是站点门禁允许的最高信任度。
	// 前端据此决定给用户显示哪些可选档位 —— 超出这个范围的选项不该出现。
	MaxTrustLevel string `json:"maxTrustLevel,omitempty"`
	// tool.invoke
	InvokeID    string           `json:"invokeId,omitempty"`
	Name        string           `json:"name,omitempty"`
	Args        json.RawMessage  `json:"args,omitempty"`
	Credentials *CredentialsWire `json:"credentials,omitempty"`
	TimeoutMs   int              `json:"timeoutMs,omitempty"`
	// tool.revoke
	Names []string `json:"names,omitempty"`
	// snapshot.request / conversation.switched
	Reason string `json:"reason,omitempty"`
	// chat.tool
	Tool *ToolStepWire `json:"tool,omitempty"`
	// chat.delta / chat.done / chat.error
	TurnID     string `json:"turnId,omitempty"`
	Text       string `json:"text,omitempty"`
	StopReason string `json:"stopReason,omitempty"`
	Message    string `json:"message,omitempty"`
	// ping
	Ts int64 `json:"ts,omitempty"`
}

// PagePayload 描述页面信息。
type PagePayload struct {
	Route  string `json:"route,omitempty"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	Origin string `json:"origin,omitempty"`
}

// ToolSpecPayload 是浏览器注册的工具描述。
type ToolSpecPayload struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description"`
	InputSchema map[string]any   `json:"inputSchema"`
	Annotations *AnnotationsWire `json:"annotations,omitempty"`
	// MinTrust 是前端声明的信任度需求（1/2/3，0=未声明）。
	//
	// 安全约束：服务端取 max(声明值, 按 annotations 推断的值)。
	// 前端可以提高要求，但不能降低 —— 否则被篡改的前端能把
	// order.submit 声明成 minTrust=1 从而绕过所有限制。
	MinTrust int `json:"minTrust,omitempty"`
}

// ToolResultWire 是浏览器回传的结果。
type ToolResultWire struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error *ToolErrorWire  `json:"error,omitempty"`
	UI    *UIPayloadWire  `json:"ui,omitempty"`
}

// ToolErrorWire 是错误描述。
type ToolErrorWire struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retriable bool   `json:"retriable"`
}

// UIPayloadWire 是面向前端的载荷。
type UIPayloadWire struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// AnnotationsWire 是 MCP 注解。
type AnnotationsWire struct {
	ReadOnlyHint    bool `json:"readOnlyHint,omitempty"`
	DestructiveHint bool `json:"destructiveHint,omitempty"`
	IdempotentHint  bool `json:"idempotentHint,omitempty"`
}

// ToolStepWire 是 agent 的工具调用步骤。
type ToolStepWire struct {
	Phase      string `json:"phase"`
	Name       string `json:"name"`
	Args       string `json:"args,omitempty"`
	OK         bool   `json:"ok,omitempty"`
	Summary    string `json:"summary,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}

// CredentialsWire 是下发给浏览器的凭证。
type CredentialsWire struct {
	Type    string            `json:"type"`
	Value   string            `json:"value,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// DecodeInbound 解析一帧上行消息。
func DecodeInbound(raw []byte) (*Inbound, error) {
	var in Inbound
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("decode inbound: %w", err)
	}
	if in.Type == "" {
		return nil, fmt.Errorf("inbound message missing type")
	}
	return &in, nil
}

// EncodeOutbound 序列化一帧下行消息。
func EncodeOutbound(out Outbound) ([]byte, error) {
	return json.Marshal(out)
}

// --- M2: 页面快照 ---

// SnapshotWire 是页面的结构化文本快照。
//
// Epoch 解决「页面重新挂载后 rev 从 0 重数」的问题：SPA 重新 mountAi 时
// 递增 epoch，服务端按 (epoch, rev) 比较新旧，避免旧 epoch 的高 rev
// 永久压住新快照。
type SnapshotWire struct {
	Route    string                `json:"route,omitempty"`
	Title    string                `json:"title,omitempty"`
	Epoch    int64                 `json:"epoch,omitempty"`
	Rev      int64                 `json:"rev"`
	Elements []SnapshotElementWire `json:"elements"`
}

// SnapshotElementWire 是快照中的一个可交互元素。
type SnapshotElementWire struct {
	Handle  string   `json:"handle"`
	Tag     string   `json:"tag"`
	Role    string   `json:"role,omitempty"`
	Label   string   `json:"label,omitempty"`
	Text    string   `json:"text,omitempty"`
	Value   string   `json:"value,omitempty"`
	Options []string `json:"options,omitempty"`
	Enabled bool     `json:"enabled"`
	Visible bool     `json:"visible"`
}

// --- M3: 对话回路 ---

// AttachmentWire 是用户消息中的一个附件。
type AttachmentWire struct {
	Kind string `json:"kind"` // image | file
	Name string `json:"name,omitempty"`
	URL  string `json:"url,omitempty"`
}
