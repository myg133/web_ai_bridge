package server

// 本文件提供审计日志与指标：让宿主能观测 AI 的行为，而不是黑盒。
//
// 设计约束：
//   - **审计日志绝不包含凭证**：只记录 userId / sessionId / 工具名 / 参数大小，
//     不记录 token、不记录完整参数值（可能含 PII）。
//   - 指标用简单的原子计数器，不引入第三方依赖；宿主可定期抓取或接 Prometheus。
//   - 两者都可关闭（审计日志写 slog，指标恒开但开销极小）。

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// Metrics 是运行期指标。全部为累加计数，读取不加锁。
type Metrics struct {
	// 连接
	PagesConnected    atomic.Int64
	PagesDisconnected atomic.Int64

	// 工具调用
	ToolCalls    atomic.Int64
	ToolErrors   atomic.Int64
	ToolTimeouts atomic.Int64

	// 对话
	TurnsStarted atomic.Int64
	TurnsDone    atomic.Int64
	TurnsCancel  atomic.Int64
	TurnErrors   atomic.Int64

	// 快照
	SnapshotsAccepted atomic.Int64
	SnapshotsDropped  atomic.Int64

	// 下行消息
	MessagesDropped atomic.Int64
}

// MetricsSnapshot 是指标的可序列化快照。
type MetricsSnapshot struct {
	PagesConnected    int64 `json:"pagesConnected"`
	PagesDisconnected int64 `json:"pagesDisconnected"`
	ToolCalls         int64 `json:"toolCalls"`
	ToolErrors        int64 `json:"toolErrors"`
	ToolTimeouts      int64 `json:"toolTimeouts"`
	TurnsStarted      int64 `json:"turnsStarted"`
	TurnsDone         int64 `json:"turnsDone"`
	TurnsCancel       int64 `json:"turnsCancel"`
	TurnErrors        int64 `json:"turnErrors"`
	SnapshotsAccepted int64 `json:"snapshotsAccepted"`
	SnapshotsDropped  int64 `json:"snapshotsDropped"`
	MessagesDropped   int64 `json:"messagesDropped"`
}

// Snapshot 返回当前指标值。
func (m *Metrics) Snapshot() MetricsSnapshot {
	if m == nil {
		return MetricsSnapshot{}
	}
	return MetricsSnapshot{
		PagesConnected:    m.PagesConnected.Load(),
		PagesDisconnected: m.PagesDisconnected.Load(),
		ToolCalls:         m.ToolCalls.Load(),
		ToolErrors:        m.ToolErrors.Load(),
		ToolTimeouts:      m.ToolTimeouts.Load(),
		TurnsStarted:      m.TurnsStarted.Load(),
		TurnsDone:         m.TurnsDone.Load(),
		TurnsCancel:       m.TurnsCancel.Load(),
		TurnErrors:        m.TurnErrors.Load(),
		SnapshotsAccepted: m.SnapshotsAccepted.Load(),
		SnapshotsDropped:  m.SnapshotsDropped.Load(),
		MessagesDropped:   m.MessagesDropped.Load(),
	}
}

// Auditor 输出审计日志。默认实现写 slog；宿主可替换为写文件 / 发消息队列。
type Auditor interface {
	// ToolInvoked 记录一次工具调用完成。
	ToolInvoked(ev ToolAuditEvent)
	// TurnFinished 记录一次对话回合结束。
	TurnFinished(ev TurnAuditEvent)
}

// ToolAuditEvent 是一次工具调用的审计记录。
//
// 注意：**不含凭证，也不含参数值** —— 只含参数个数与大小，
// 避免把 PII（如身份证号）写进日志。
type ToolAuditEvent struct {
	Time      time.Time
	SessionID string
	SiteID    string
	UserID    string
	PageID    string
	ToolName  string
	OK        bool
	ErrorCode string
	Duration  time.Duration
	// ArgsBytes 是参数字节数（不记录内容）
	ArgsBytes int
}

// TurnAuditEvent 是一次对话回合的审计记录。
type TurnAuditEvent struct {
	Time       time.Time
	SessionID  string
	SiteID     string
	UserID     string
	StopReason core.StopReason
	// ReplyBytes 是助手回复的字节数（不记录内容）
	ReplyBytes int
	Duration   time.Duration
}

// slogAuditor 是基于 slog 的默认审计实现。
type slogAuditor struct {
	log *slog.Logger
}

// NewSlogAuditor 创建默认审计器。
func NewSlogAuditor(log *slog.Logger) Auditor {
	return &slogAuditor{log: log}
}

func (a *slogAuditor) ToolInvoked(ev ToolAuditEvent) {
	a.log.Info("tool.invoked",
		"session", ev.SessionID,
		"site", ev.SiteID,
		"user", ev.UserID,
		"page", ev.PageID,
		"tool", ev.ToolName,
		"ok", ev.OK,
		"errorCode", ev.ErrorCode,
		"durationMs", ev.Duration.Milliseconds(),
		"argsBytes", ev.ArgsBytes,
	)
}

func (a *slogAuditor) TurnFinished(ev TurnAuditEvent) {
	a.log.Info("turn.finished",
		"session", ev.SessionID,
		"site", ev.SiteID,
		"user", ev.UserID,
		"stopReason", string(ev.StopReason),
		"replyBytes", ev.ReplyBytes,
		"durationMs", ev.Duration.Milliseconds(),
	)
}

// noopAuditor 在未配置审计时使用，避免 nil 判断散落各处。
type noopAuditor struct{}

func (noopAuditor) ToolInvoked(ToolAuditEvent)  {}
func (noopAuditor) TurnFinished(TurnAuditEvent) {}

// redactCredentials 返回一个脱敏后的凭证描述，仅用于调试日志。
//
// 绝不要直接把 Credentials 打进日志 —— 它含原始 token。
func redactCredentials(c *core.Credentials) string {
	if c == nil {
		return "none"
	}
	switch c.Type {
	case "header":
		return "header(" + smallIntToStr(len(c.Headers)) + ")"
	case "cookie":
		return "cookie"
	default:
		return c.Type
	}
}

func smallIntToStr(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
