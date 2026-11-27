package server

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// emitGrace 是终态事件的投递宽限期。
//
// 回合被取消时 ctx 已经关闭，但下游（WS 转发）仍需要收到 chat.done，
// 否则浏览器永远等不到回合结束。这里给一个短暂的兜底窗口，
// 同时避免下游彻底消失时 goroutine 永久阻塞。
const emitGrace = time.Second

// ChatRelay 编排对话回合：把用户消息交给 ChatHandler，把事件流转成 WS 消息。
//
// 会话历史由 Relay 追加到 ConversationSession.History —— 框架是唯一权威。
type ChatRelay struct {
	log *slog.Logger
	hub *Hub

	mu      sync.RWMutex
	handler core.ChatHandler
}

// NewChatRelay 创建 Relay。
func NewChatRelay(log *slog.Logger, hub *Hub) *ChatRelay {
	return &ChatRelay{log: log, hub: hub}
}

// SetHandler 注入 ChatHandler。
func (r *ChatRelay) SetHandler(h core.ChatHandler) {
	r.mu.Lock()
	r.handler = h
	r.mu.Unlock()
}

// Handler 返回当前注入的 ChatHandler（可能为 nil）。
func (r *ChatRelay) Handler() core.ChatHandler {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.handler
}

// currentHandler 是 Handler 的内部别名。
func (r *ChatRelay) currentHandler() core.ChatHandler { return r.Handler() }

// Run 执行一个回合，返回事件流。事件流在回合结束时关闭。
//
// 调用方负责把事件转发给浏览器。返回的 error 仅表示「回合无法开始」，
// 回合开始后的错误以 ChatEventError 形式出现在流里。
func (r *ChatRelay) Run(ctx context.Context, sessionID, text string, attachments []AttachmentWire) (<-chan core.ChatEvent, error) {
	sess, ok := r.hub.Session(sessionID)
	if !ok {
		return nil, errors.New("unknown session: " + sessionID)
	}
	h := r.currentHandler()
	if h == nil {
		return nil, errors.New("no chat handler registered")
	}

	// 构造 Turn：历史 + 本轮用户消息
	history := sess.HistorySnapshot()
	history = append(history, core.Message{Role: "user", Content: text})

	turn := core.Turn{
		SessionID: sessionID,
		SiteID:    sess.SiteID,
		UserID:    sess.UserID,
		Text:      text,
		History:   history,
		Tools:     r.hub.VisibleTools(sessionID),
		Pages:     r.hub.PageBriefs(sessionID),
	}
	for _, a := range attachments {
		turn.Attachments = append(turn.Attachments, core.Attachment{
			Kind: a.Kind,
			Name: a.Name,
			URL:  a.URL,
		})
	}

	inner, err := h.Handle(ctx, turn)
	if err != nil {
		return nil, err
	}

	r.hub.metrics.TurnsStarted.Add(1)
	started := time.Now()
	out := make(chan core.ChatEvent, 256)
	go r.pump(ctx, sess, text, started, inner, out)
	return out, nil
}

// pump 消费 handler 的事件流，累积助手文本并写入会话历史。
//
// 不变式：
//   - 无论因何退出，out 上**恰好**投递一个终态事件（Done 或 Error）；
//   - 只有正常完成的回合（completed == true）才写入会话历史，
//     半截回复写进历史会污染后续上下文；
//   - 取消时终态事件带 StopCancelled，且必须投递成功 —— 否则前端会一直转圈。
func (r *ChatRelay) pump(ctx context.Context, sess *core.ConversationSession, userText string, started time.Time, inner <-chan core.ChatEvent, out chan<- core.ChatEvent) {
	defer close(out)

	var assistantText []byte
	stopReason := core.StopEndTurn
	completed := false
	// terminalSent 确保终态事件只投递一次。
	terminalSent := false

	sendTerminal := func(ev core.ChatEvent) {
		if terminalSent {
			return
		}
		terminalSent = true
		r.emitFinal(out, ev)
	}

	defer func() {
		// 兜底：任何意料之外的退出都应让前端收到终态事件，
		// 而不是让它一直等（前端只能靠 ping 超时才发现）。
		if !terminalSent {
			reason := stopReason
			if !completed && reason == core.StopEndTurn {
				reason = core.StopCancelled
			}
			sendTerminal(core.ChatEvent{Type: core.ChatEventDone, StopReason: reason})
		}
		r.hub.appendTurn(sess.ID, userText, string(assistantText), completed, stopReason)

		// 指标 + 审计（不含内容，只含字节数）
		m := r.hub.metrics
		if completed {
			m.TurnsDone.Add(1)
		} else if stopReason == core.StopCancelled {
			m.TurnsCancel.Add(1)
		}
		if stopReason == core.StopError {
			m.TurnErrors.Add(1)
		}
		r.hub.audit().TurnFinished(TurnAuditEvent{
			Time:       time.Now(),
			SessionID:  sess.ID,
			SiteID:     sess.SiteID,
			UserID:     sess.UserID,
			StopReason: stopReason,
			ReplyBytes: len(assistantText),
			Duration:   time.Since(started),
		})
	}()

	for {
		select {
		case <-ctx.Done():
			// 取消：绝不写历史，且必须让前端收到终态
			stopReason = core.StopCancelled
			sendTerminal(core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopCancelled})
			return
		case ev, ok := <-inner:
			if !ok {
				// handler 关闭了通道。这不一定是「正常完成」：
				// 按 ChatHandler 约定，handler 在 ctx 取消时也会关闭通道。
				// 若此时 ctx 已取消，必须按取消处理 —— 否则取消的回合会被
				// 当成完整回合写进历史（实测 46/400 轮）。
				if ctx.Err() != nil {
					stopReason = core.StopCancelled
					sendTerminal(core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopCancelled})
					return
				}
				completed = true
				sendTerminal(core.ChatEvent{Type: core.ChatEventDone, StopReason: stopReason})
				return
			}
			switch ev.Type {
			case core.ChatEventDelta:
				assistantText = append(assistantText, ev.Text...)
				// delta 是洪水流量：下游跟不上时允许丢弃，但不能因此
				// 卡住 pump 而让终态事件永远发不出去。
				r.emitDelta(ctx, out, ev)
			case core.ChatEventDone:
				completed = true
				stopReason = ev.StopReason
				if stopReason == "" {
					stopReason = core.StopEndTurn
				}
				sendTerminal(ev)
				return
			case core.ChatEventError:
				stopReason = core.StopError
				// 错误回合不写历史
				sendTerminal(ev)
				return
			default:
				if !r.emit(ctx, out, ev) {
					stopReason = core.StopCancelled
					return
				}
			}
		}
	}
}

// emitDelta 尽力投递一个增量事件。
//
// 与 emit 不同，它在下游拥塞时**丢弃**该 delta 而不是阻塞：
// delta 丢失只影响显示流畅度，而阻塞会导致后续的终态事件无法送达。
// 返回 false 仅表示 ctx 已取消。
func (r *ChatRelay) emitDelta(ctx context.Context, out chan<- core.ChatEvent, ev core.ChatEvent) bool {
	select {
	case <-ctx.Done():
		return false
	case out <- ev:
		return true
	default:
		return true // 拥塞：丢弃该 delta，继续推进
	}
}

func (r *ChatRelay) emit(ctx context.Context, out chan<- core.ChatEvent, ev core.ChatEvent) bool {
	select {
	case out <- ev:
		return true
	case <-ctx.Done():
		return false
	}
}

// emitFinal 投递终态事件（done / error）。
//
// 与 emit 不同，它不受 ctx 是否取消影响 —— 回合结束后下游仍需知道回合结束了。
func (r *ChatRelay) emitFinal(out chan<- core.ChatEvent, ev core.ChatEvent) {
	timer := time.NewTimer(emitGrace)
	defer timer.Stop()
	select {
	case out <- ev:
	case <-timer.C:
	}
}
