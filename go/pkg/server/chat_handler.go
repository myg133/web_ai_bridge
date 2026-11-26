package server

import (
	"context"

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
	if relay == nil {
		h.log.Debug("chat ignored: no relay configured")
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
	_ = c.enqueue(raw)
}
