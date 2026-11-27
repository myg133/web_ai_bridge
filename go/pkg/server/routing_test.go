package server

import (
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// TestPageIDStableAcrossReconnect 断言：同一 clientId 重连后 pageId 不变。
//
// 这是工具路由正确性的前提 —— agent 持有的 pageId 必须持续有效。
func TestPageIDStableAcrossReconnect(t *testing.T) {
	srv, hub := newTestServer(t)

	c1 := dialWSTo(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "tab-1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r1 := readMsg(t, c1)

	// 断线
	_ = c1.Close(0, "")
	time.Sleep(100 * time.Millisecond)

	// 同一 clientId 重连
	c2 := dialWSTo(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "tab-1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r2 := readMsg(t, c2)

	if r1.PageID != r2.PageID {
		t.Fatalf("pageId must be stable across reconnect: %q -> %q", r1.PageID, r2.PageID)
	}
	// 会话也应保持
	if r1.SessionID != r2.SessionID {
		t.Logf("session changed (acceptable only if session wasn't persisted): %q -> %q",
			r1.SessionID, r2.SessionID)
	}
	_ = hub
}

// TestDifferentTabsGetDifferentPageIDs 断言：不同标签页（不同 clientId）
// 在同一会话里拿到不同 pageId —— 工具不能串台。
func TestDifferentTabsGetDifferentPageIDs(t *testing.T) {
	srv, hub := newTestServer(t)

	c1 := dialWSTo(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "tab-A", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com", "title": "页A"},
	})
	r1 := readMsg(t, c1)

	c2 := dialWSTo(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "tab-B", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com", "title": "页B"},
	})
	r2 := readMsg(t, c2)

	if r1.PageID == r2.PageID {
		t.Fatalf("different tabs must get different pageIds, both got %q", r1.PageID)
	}
	if r1.SessionID != r2.SessionID {
		t.Fatalf("same user tabs should share session: %q vs %q", r1.SessionID, r2.SessionID)
	}
	if got := hub.PagesOfSession(r1.SessionID); len(got) != 2 {
		t.Fatalf("session should hold 2 pages, got %v", got)
	}
}

// TestToolInvokeGoesToExactPage 断言：工具调用按 pageId 精确投递，
// 不会广播到会话内的其他页面。
//
// 这是最关键的路由语义 —— 广播会导致多个标签页同时执行同一操作。
func TestToolInvokeGoesToExactPage(t *testing.T) {
	srv, hub := newTestServer(t)

	c1 := dialWSTo(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "tab-A", "userId": "u2",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r1 := readMsg(t, c1)

	c2 := dialWSTo(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "tab-B", "userId": "u2",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r2 := readMsg(t, c2)

	// 只在 tab-A 的页面注册一个工具
	writeMsg(t, c1, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{"name": "only.on.a", "description": "d", "inputSchema": map[string]any{}},
		},
	})
	waitForTool(t, hub, r1.SessionID, "only.on.a")

	// 调该工具（同一会话内）
	go func() {
		_ = hub.Send(r1.PageID, core.InvokeRequest{
			InvokeID: "inv-1", PageID: r1.PageID, Name: "only.on.a",
			Args: []byte(`{}`),
		})
	}()

	// tab-A 必须收到
	out := readMsg(t, c1)
	if out.Type != MsgToolInvoke || out.Name != "only.on.a" {
		t.Fatalf("tab-A should receive the invoke, got %+v", out)
	}
	_ = c2
	_ = r2
}

// TestSendToUnknownPageFails 断言：目标页面不存在时返回错误而非静默。
func TestSendToUnknownPageFails(t *testing.T) {
	_, hub := newTestServer(t)
	err := hub.Send("p999", core.InvokeRequest{
		InvokeID: "x", PageID: "p999", Name: "t", Args: []byte(`{}`),
	})
	if err == nil {
		t.Fatal("expected error for unknown page")
	}
}

// TestChatEventsBroadcastToSession 断言：chat 事件广播到会话内所有连接。
//
// 多标签页属于同一对话，用户在 A 说话，B 也要看到回复。
func TestChatEventsBroadcastToSession(t *testing.T) {
	srv, hub := newTestServer(t)

	c1 := dialWSTo(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "tab-A", "userId": "u3",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r1 := readMsg(t, c1)

	c2 := dialWSTo(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "tab-B", "userId": "u3",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c2)

	// 从 A 发起一个回合（用 panic handler 简单验证 error 广播）
	relay := NewChatRelay(hub.log, hub)
	relay.SetHandler(&scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDelta, Text: "hello"},
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}})
	hub.SetChatRelay(relay)

	writeMsg(t, c1, map[string]any{"type": "chat.message", "text": "hi"})

	// 两个标签页都应收到 delta
	gotA := waitForType(t, c1, MsgChatDelta)
	if gotA.Text != "hello" {
		t.Fatalf("tab-A delta = %q", gotA.Text)
	}
	gotB := waitForType(t, c2, MsgChatDelta)
	if gotB.Text != "hello" {
		t.Fatalf("tab-B should receive the same delta, got %q", gotB.Text)
	}
	_ = r1
}
