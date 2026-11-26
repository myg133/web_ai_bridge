package server

// 本文件覆盖「向已关闭连接投递」的崩溃路径。
//
// 回合与广播都可能比页面活得久：用户关闭标签页、WS 断开、或 conversation.new
// 广播时某个连接刚好关闭。若向已关闭的 channel 发送，Go 会 panic 并带倒整个进程。
// 这些测试锁住该行为必须返回 error 而非 panic。

import (
	"testing"

	"github.com/coder/websocket"
)

func TestEnqueueAfterCloseReturnsError(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	// 取服务端侧的 conn
	hub.mu.RLock()
	var target *conn
	for _, cc := range hub.conns {
		target = cc
		break
	}
	hub.mu.RUnlock()
	if target == nil {
		t.Fatal("no server-side conn found")
	}

	target.close()

	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("enqueue after close must not panic, got: %v", rec)
		}
	}()
	if err := target.enqueue([]byte(`{"type":"x"}`)); err == nil {
		t.Fatal("enqueue after close must return an error")
	}
	if err := target.enqueue([]byte(`{"type":"x"}`)); err == nil {
		t.Fatal("second enqueue after close must also return an error")
	}
}

func TestConversationBroadcastSurvivesClosedConn(t *testing.T) {
	srv, hub := newTestServer(t)

	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c1)

	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "c2", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c2)

	// 关掉一个页面，但 hub 仍持有其 conn 引用（模拟广播时的竞争窗口）
	_ = c2.Close(websocket.StatusNormalClosure, "")

	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("conversation broadcast must not panic on closed conn: %v", rec)
		}
	}()

	hub.newConversation("acme.com", "u1")

	out := waitForType(t, c1, MsgConversationSwitched)
	if out.SessionID == "" {
		t.Fatal("live page must receive a new session id")
	}
}
