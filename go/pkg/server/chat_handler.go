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
	if c.sessionID == "" {
		h.log.Debug("chat ignored: page not registered")
		return
	}

	turnID := core.NewID()
	ctx, cancel := context.WithCancel(context.Background())

	if !h.hub.turns.begin(turnID, c.sessionID, c.pageID, cancel) {
		cancel()
		h.replyChatError(c, turnID, "another turn is in progress for this conversation")
		return
	}

	events, err := relay.Run(ctx, c.sessionID, in.Text, in.Attachments)
	if err != nil {
		cancel()
		h.hub.turns.end(turnID, c.sessionID)
		h.replyChatError(c, turnID, err.Error())
		return
	}

	go func() {
		defer cancel()
		defer h.hub.turns.end(turnID, c.sessionID)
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
	h.enqueueChat(c, raw)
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
func (h *WSHandler) replyChatError(c *conn, turnID, message string) {
	raw, err := EncodeOutbound(Outbound{Type: MsgChatError, TurnID: turnID, Message: message})
	if err != nil {
		return
	}
	h.enqueueChat(c, raw)
}
