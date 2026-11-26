package server

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// ChatRelay 编排对话回合：把用户消息交给 ChatHandler，把事件流转成 WS 消息。
//
// 会话历史由 Relay 追加到 ConversationSession.History —— 框架是唯一权威。
//
// M1/M2 阶段 Handler 未注入，Run 会返回错误。M3 实现完整逻辑。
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

// Run 执行一个回合。完整实现见 M3 计划。
func (r *ChatRelay) Run(ctx context.Context, sessionID, text string, attachments []AttachmentWire) (<-chan core.ChatEvent, error) {
	if _, ok := r.hub.Session(sessionID); !ok {
		return nil, errors.New("unknown session: " + sessionID)
	}
	if r.Handler() == nil {
		return nil, errors.New("no chat handler registered")
	}
	// M3 填充：调用 handler、pump 事件流、写历史
	return nil, errors.New("chat relay not implemented yet (M3)")
}
