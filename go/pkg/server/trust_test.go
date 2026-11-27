package server

import (
	"testing"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// helloWithTrust 建立一条 WS 连接并声明信任度，返回会话。
func helloWithTrust(t *testing.T, srv interface{ Close() }, hub *Hub, clientID, trust string) *core.ConversationSession {
	t.Helper()
	c := dialWSTo(t, srv)
	msg := map[string]any{
		"type": "page.hello", "clientId": clientID, "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	}
	if trust != "" {
		msg["trustLevel"] = trust
	}
	writeMsg(t, c, msg)
	ready := readMsg(t, c)

	sess, ok := hub.Session(ready.SessionID)
	if !ok {
		t.Fatal("session not found")
	}
	return sess
}

func TestDefaultTrustIsAssist(t *testing.T) {
	srv, hub := newTestServer(t)
	sess := helloWithTrust(t, srv, hub, "c1", "")
	if sess.TrustLevel != core.TrustAssist {
		t.Fatalf("default trust = %v, want assist", sess.TrustLevel)
	}
}

func TestClientCanRequestLowerTrust(t *testing.T) {
	srv, hub := newTestServer(t)
	sess := helloWithTrust(t, srv, hub, "c1", "guide")
	if sess.TrustLevel != core.TrustGuide {
		t.Fatalf("trust = %v, want guide", sess.TrustLevel)
	}
}

func TestClientCanRequestAct(t *testing.T) {
	srv, hub := newTestServer(t)
	sess := helloWithTrust(t, srv, hub, "c1", "act")
	if sess.TrustLevel != core.TrustAct {
		t.Fatalf("trust = %v, want act", sess.TrustLevel)
	}
}

func TestInvalidTrustFallsBackToDefault(t *testing.T) {
	srv, hub := newTestServer(t)
	// 脏数据不应导致连接被拒
	sess := helloWithTrust(t, srv, hub, "c1", "god-mode")
	if sess.TrustLevel != core.TrustAssist {
		t.Fatalf("trust = %v, want default assist", sess.TrustLevel)
	}
}

// TestMaxTrustClampsClientRequest 断言站点策略上限生效：
// 即使客户端请求 act，超过上限也只得到上限值。
func TestMaxTrustClampsClientRequest(t *testing.T) {
	log := discardLogger()
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	hub.SetTrustPolicy(core.TrustAssist, core.TrustAssist) // 上限 = assist
	mux := newMux(hub)
	srv := newTestServerWith(t, mux)

	sess := helloWithTrust(t, srv, hub, "c1", "act")
	if sess.TrustLevel != core.TrustAssist {
		t.Fatalf("trust = %v, want clamped to assist", sess.TrustLevel)
	}
}

// TestConversationNewKeepsTrust 断言新对话沿用当前信任度。
func TestConversationNewKeepsTrust(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWSTo(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1", "trustLevel": "act",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	writeMsg(t, c, map[string]any{"type": "conversation.new"})
	switched := waitForType(t, c, MsgConversationSwitched)

	old, _ := hub.Session(ready.SessionID)
	fresh, ok := hub.Session(switched.SessionID)
	if !ok {
		t.Fatal("new session not found")
	}
	if old.TrustLevel != core.TrustAct {
		t.Fatalf("old session trust = %v", old.TrustLevel)
	}
	if fresh.TrustLevel != core.TrustAct {
		t.Fatalf("new session should inherit trust act, got %v", fresh.TrustLevel)
	}
}

// TestTrustLimitsVisibleTools 断言低信任度下模型只看到允许的工具。
func TestTrustLimitsVisibleTools(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWSTo(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1", "trustLevel": "guide",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	writeMsg(t, c, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{"name": "read_page", "description": "read", "inputSchema": map[string]any{},
				"annotations": map[string]any{"readOnlyHint": true}},
			{"name": "click", "description": "click", "inputSchema": map[string]any{},
				"annotations": map[string]any{"destructiveHint": true}},
		},
	})
	waitForTool(t, hub, ready.SessionID, "read_page")

	sess, _ := hub.Session(ready.SessionID)
	names := map[string]bool{}
	for _, et := range hub.Catalog().Expose(sess) {
		names[et.ToolName] = true
	}
	if !names["read_page"] {
		t.Error("read_page should be visible at guide")
	}
	if names["click"] {
		t.Error("click must be hidden at guide trust")
	}
}
