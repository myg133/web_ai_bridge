package server

import "github.com/aibridge/ai-bridge/go/pkg/core"

// putSessionForTest 直接注入一个会话，避免测试里都要走 WS 握手。
func (h *Hub) putSessionForTest(sess *core.ConversationSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions[sess.ID] = sess
	key := sess.SiteID + "|" + sess.UserID
	if key != "|" {
		h.active[key] = sess.ID
	}
}
