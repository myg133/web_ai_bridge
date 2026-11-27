package server

import (
	"context"
	"fmt"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// handleChat 处理 chat.message / chat.cancel。
func (h *WSHandler) handleChat(c *conn, in *Inbound) bool {
	switch in.Type {
	case MsgChatMessage:
		h.startChatTurn(c, in)
	case MsgChatCancel:
		h.hub.turns.cancel(in.TurnID)
	}
	return true
}

// startChatTurn 启动一个对话回合，把事件流转成 WS 下行消息。
func (h *WSHandler) startChatTurn(c *conn, in *Inbound) {
	relay := h.hub.ChatRelay()
	if relay == nil || relay.Handler() == nil {
		// 不要静默丢弃：前端会一直转圈，且宿主无从得知没接线。
		h.replyChatError(c, core.NewID(), "chat is not configured: no ChatHandler or RemoteChatURL set on the server")
		return
	}
	// 在开始时刻快照 sessionID / pageID。
	// sessionID 会因 conversation.new 中途改变，退出时再读会导致
	// chatState 里按旧会话登记的条目永远不被清理（该会话此后永久 "in progress"）。
	sessionID, pageID, _, _ := c.meta()
	if sessionID == "" {
		h.log.Debug("chat ignored: page not registered")
		return
	}

	turnID := core.NewID()

	// ctx 必须与「回合被取消」和「连接断开」两者联动：
	// 用户关掉页签后 Agent 应停止烧 token，而不是继续跑。
	ctx, cancel := context.WithCancel(context.Background())
	stopWatch := c.watchClose(cancel)

	if !h.hub.turns.begin(turnID, sessionID, pageID, cancel) {
		cancel()
		stopWatch()
		h.replyChatError(c, turnID, "another turn is in progress for this conversation")
		return
	}

	// 立刻告知前端 turnId：否则用户在第一个 delta 到达前点「停止」
	// 时没有 turnId 可取消，按钮表现为无效。
	if raw, err := EncodeOutbound(Outbound{Type: MsgTurnStarted, TurnID: turnID}); err == nil {
		// 广播：多标签页都要知道回合开始了
		h.broadcastTerminal(sessionID, c, raw, MsgTurnStarted)
	}

	// 必须在 goroutine 里跑 handler：
	// handler 内部很可能同步调用 agent.Client.CallTool，而工具执行结果
	// 需要 WS 读循环投递 tool.result。若在读循环里同步调用，就会死锁。
	go func() {
		// agent 实现可能 panic（LLM 库、JSON 解析、第三方 SDK 等）。
		// 没有 recover 时一个用户的崩溃会导致整个进程退出、所有用户断线。
		defer func() {
			if rec := recover(); rec != nil {
				h.log.Error("chat handler panicked",
					"err", fmt.Sprint(rec), "session", sessionID, "turn", turnID)
				h.replyChatError(c, turnID, "internal error in chat handler")
			}
		}()
		// 注销必须放在回合结束时：若在 startChatTurn 返回时就注销，
		// 回合跑在 goroutine 里，连接关闭将再也无法取消它。
		defer stopWatch()
		defer cancel()
		defer h.hub.turns.end(turnID, sessionID)

		events, err := relay.Run(ctx, sessionID, in.Text, in.Attachments)
		if err != nil {
			h.replyChatError(c, turnID, err.Error())
			return
		}
		for ev := range events {
			h.forwardChatEvent(c, turnID, ev)
		}
	}()
}

// forwardChatEvent 把一个回合事件转成 WS 下行消息。
func (h *WSHandler) forwardChatEvent(c *conn, turnID string, ev core.ChatEvent) {
	var out Outbound
	out.TurnID = turnID
	switch ev.Type {
	case core.ChatEventTool:
		if ev.Tool == nil {
			return
		}
		out.Type = MsgChatTool
		out.Tool = &ToolStepWire{
			Phase:      ev.Tool.Phase,
			Name:       ev.Tool.Name,
			Args:       ev.Tool.Args,
			OK:         ev.Tool.OK,
			Summary:    ev.Tool.Summary,
			DurationMs: ev.Tool.DurationMs,
		}
	case core.ChatEventDelta:
		out.Type = MsgChatDelta
		out.Text = ev.Text
	case core.ChatEventDone:
		out.Type = MsgChatDone
		out.StopReason = string(ev.StopReason)
	case core.ChatEventError:
		out.Type = MsgChatError
		out.Message = ev.Message
	default:
		return
	}
	raw, err := EncodeOutbound(out)
	if err != nil {
		h.log.Warn("encode chat event failed", "err", err)
		return
	}
	// 会话级事件广播给该会话的所有连接（多标签页同步）。
	// turn.started / tool / delta / done / error 都属于会话级。
	//
	// 终态事件（done/error）用终态通道，避免被 delta 洪峰挤掉。
	sessionID, _, _, _ := c.meta()
	if ev.Type == core.ChatEventDone || ev.Type == core.ChatEventError {
		// 终态仍走广播，但用 terminal 通道投递
		h.broadcastTerminal(sessionID, c, raw, out.Type)
		return
	}
	if h.hub.BroadcastToSession(sessionID, out) == 0 {
		h.enqueueChat(c, raw) // 广播失败则退回单连接
	}
}

// enqueueChat 向连接投递下行消息。
//
// 回合可能比页面活得久（用户关页签 / 刷新）：此时连接已被 close，
// 它的 send 通道已关闭，直接投递会 panic 并带倒整个进程。
// 这里把这种必然失败的投递收敛为一次日志。
func (h *WSHandler) enqueueChat(c *conn, raw []byte) {
	defer func() {
		if rec := recover(); rec != nil {
			h.log.Debug("chat event dropped: connection closed", "err", fmt.Sprint(rec))
		}
	}()
	if err := c.enqueue(raw); err != nil {
		h.log.Debug("enqueue chat event failed", "err", err)
	}
}

// replyChatError 直接回一个 chat.error。
// broadcastTerminal 把终态事件广播给会话内所有连接（走 terminal 通道）。
//
// 为什么广播：多标签页属于同一会话，任一标签页的回合结束
// 其他标签页也应看到（否则它们会一直显示"生成中"）。
func (h *WSHandler) broadcastTerminal(sessionID string, origin *conn, raw []byte, typ string) {
	h.hub.mu.RLock()
	var targets []*conn
	for _, c := range h.hub.conns {
		if sid, _, _, _ := c.meta(); sid == sessionID {
			targets = append(targets, c)
		}
	}
	h.hub.mu.RUnlock()

	if len(targets) == 0 {
		_ = origin.enqueueTerminal(raw)
		return
	}
	for _, c := range targets {
		if err := c.enqueueTerminal(raw); err != nil {
			h.log.Warn("terminal event dropped", "type", typ, "client", c.clientID, "err", err)
		}
	}
}

func (h *WSHandler) replyChatError(c *conn, turnID, message string) {
	raw, err := EncodeOutbound(Outbound{Type: MsgChatError, TurnID: turnID, Message: message})
	if err != nil {
		return
	}
	h.enqueueChat(c, raw)
}
