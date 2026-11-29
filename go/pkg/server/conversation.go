package server

import (
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// newConversation 为一个用户创建新会话，并把其所有页面切换到新会话。
//
// 跟随语义：每个 (Site, User) 同时只有一个活动会话；
// 任一处新建对话，该用户全部页面跟随切换。
func (h *Hub) newConversation(siteID, userID string) *core.ConversationSession {
	h.mu.Lock()

	now := time.Now()
	sess := &core.ConversationSession{
		ID:        core.NewID(),
		SiteID:    siteID,
		UserID:    userID,
		CreatedAt: now,
		UpdatedAt: now,
	}

	// 继承旧会话的凭证：同一用户新旧对话的登录态是同一个，
	// 不继承会导致切换对话后工具调用丢失凭证（静默降权）。
	key := siteID + "|" + userID
	if oldID, ok := h.active[key]; ok {
		if old, ok := h.sessions[oldID]; ok {
			if old.Credentials != nil {
				sess.Credentials = old.Credentials
			}
			// 信任度沿用：用户对新对话的授权预期与当前对话一致，
			// 重置为默认值会让用户困惑（「刚才还能提交，怎么现在不行了」）。
			sess.TrustLevel = old.TrustLevel
		}
	}
	if sess.TrustLevel == 0 {
		// 调用方必须已持有 h.mu（本函数在加锁路径内被调用）——
		// defaultTrust 可被 ApplyTrustPolicy 在运行期修改。
		d := h.defaultTrust
		if d == 0 {
			d = core.TrustAssist
		}
		sess.TrustLevel = d.Clamp()
	}

	h.sessions[sess.ID] = sess

	h.active[key] = sess.ID

	// 收集该用户的所有连接，准备广播
	var targets []*conn
	var updatedPages []string
	var oldSessions []string
	for _, pc := range h.pages {
		if pc.SiteID != siteID || pc.UserID != userID {
			continue
		}
		oldSession := pc.SessionID
		pc.SessionID = sess.ID
		sess.PageIDs = append(sess.PageIDs, pc.ID)
		updatedPages = append(updatedPages, pc.ID)
		if c, ok := h.conns[pc.ClientID]; ok {
			c.setSession(sess.ID)
			targets = append(targets, c)
		}
		// 从旧会话中摘除该页面
		if old, ok := h.sessions[oldSession]; ok && old.ID != sess.ID {
			old.PageIDs = removeString(old.PageIDs, pc.ID)
			if old.ActivePage == pc.ID {
				old.ActivePage = ""
			}
			if !containsString(oldSessions, oldSession) {
				oldSessions = append(oldSessions, oldSession)
			}
		}
	}
	if len(updatedPages) > 0 {
		sess.ActivePage = updatedPages[len(updatedPages)-1]
	}
	h.mu.Unlock()

	// 取消旧会话中可能进行中的回合：页面已经切走，半截回复无处可去。
	for _, id := range oldSessions {
		h.turns.cancelSession(id)
	}

	// 广播切换
	raw, err := EncodeOutbound(Outbound{
		Type:      MsgConversationSwitched,
		SessionID: sess.ID,
		Reason:    "new_conversation",
	})
	if err != nil {
		return sess
	}
	for _, c := range targets {
		_ = c.enqueue(raw)
	}
	return sess
}

// containsString 判断切片中是否已包含某值。
func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
