package server

import (
	"context"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

func TestNewConversationSwitchesAllPages(t *testing.T) {
	srv, hub := newTestServer(t)

	// 两个页面，同一用户
	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com", "title": "页面A"},
	})
	r1 := readMsg(t, c1)

	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "c2", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com", "title": "页面B"},
	})
	r2 := readMsg(t, c2)

	if r1.SessionID != r2.SessionID {
		t.Fatalf("pages must share session: %q vs %q", r1.SessionID, r2.SessionID)
	}
	oldSession := r1.SessionID

	// 页面 1 新建对话
	writeMsg(t, c1, map[string]any{"type": "conversation.new"})

	// 两个页面都应收到 conversation.switched
	switched1 := waitForType(t, c1, MsgConversationSwitched)
	switched2 := waitForType(t, c2, MsgConversationSwitched)

	if switched1.SessionID == "" || switched1.SessionID == oldSession {
		t.Fatalf("page1 must switch to a new session, got %q", switched1.SessionID)
	}
	if switched1.SessionID != switched2.SessionID {
		t.Fatalf("both pages must switch to the same session: %q vs %q", switched1.SessionID, switched2.SessionID)
	}

	// 旧会话应保留历史（此处为空，但不应崩溃）
	if _, ok := hub.Session(oldSession); !ok {
		t.Fatal("old session must be preserved")
	}
}

func TestNewConversationOnlyAffectsSameUser(t *testing.T) {
	srv, _ := newTestServer(t)

	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r1 := readMsg(t, c1)
	_ = r1

	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "c2", "userToken": "u2",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r2 := readMsg(t, c2)

	writeMsg(t, c1, map[string]any{"type": "conversation.new"})
	waitForType(t, c1, MsgConversationSwitched)

	// u2 的页面不应收到切换通知。
	// readMsg 遇到读超时会直接 t.Fatal，所以这里用可取消的异步读 +
	// 超时窗口：窗口内只要没收到 conversation.switched 就算通过。
	type readResult struct {
		out Outbound
		err error
	}
	reads := make(chan readResult, 8)
	readCtx, readCancel := context.WithCancel(context.Background())
	defer readCancel()
	go func() {
		for {
			out, err := readMsgAsync(readCtx, c2)
			select {
			case reads <- readResult{out: out, err: err}:
			case <-readCtx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	deadline := time.After(300 * time.Millisecond)
	for {
		select {
		case <-deadline:
			_ = r2
			return
		case r := <-reads:
			if r.err != nil {
				return
			}
			if r.out.Type == MsgConversationSwitched {
				t.Fatal("other user's page must not switch")
			}
		}
	}
}

// waitForType 读取消息直到出现指定类型。
func waitForType(t *testing.T, c *websocket.Conn, typ string) Outbound {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		out := readMsg(t, c)
		if out.Type == typ {
			return out
		}
	}
	t.Fatalf("never received message of type %q", typ)
	return Outbound{}
}

// TestReapSessionsDropsEmptyKeepsHistory 断言：空会话被回收，有历史的保留，
// 且 active 映射不会指向已回收的会话。
func TestReapSessionsDropsEmptyKeepsHistory(t *testing.T) {
	_, hub := newTestServer(t)

	// 空会话（无页面、无历史）
	empty := &core.ConversationSession{ID: "empty", SiteID: "acme.com", UserID: "u-empty"}
	hub.putSessionForTest(empty)

	// 有历史、无页面的会话
	withHistory := &core.ConversationSession{ID: "hist", SiteID: "acme.com", UserID: "u-hist"}
	withHistory.AppendHistory("user", "hello")
	hub.putSessionForTest(withHistory)

	if got := hub.SessionCount(); got != 2 {
		t.Fatalf("expected 2 sessions, got %d", got)
	}

	reaped := hub.ReapSessions()
	if reaped != 1 {
		t.Fatalf("expected to reap 1 empty session, got %d", reaped)
	}
	if _, ok := hub.Session("empty"); ok {
		t.Fatal("empty session must be reaped")
	}
	if _, ok := hub.Session("hist"); !ok {
		t.Fatal("session with history must be kept")
	}
	// active 不应再指向被回收的会话
	if hub.ActiveCount() != 1 {
		t.Fatalf("active map must only keep the surviving session, got %d", hub.ActiveCount())
	}
}

// TestDetachPageClearsActiveWhenNoPagesLeft 断言最后一个页面断开后
// active 映射被清理，不会长期指向无页面的会话。
func TestDetachPageClearsActiveWhenNoPagesLeft(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	hub.mu.RLock()
	before := hub.active["acme.com|u1"]
	hub.mu.RUnlock()
	if before == "" {
		t.Fatal("active mapping must exist while page is connected")
	}

	_ = c.Close(websocket.StatusNormalClosure, "")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		hub.mu.RLock()
		cur := hub.active["acme.com|u1"]
		pages := hub.PagesOfSession(ready.SessionID)
		hub.mu.RUnlock()
		if cur == "" && len(pages) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	hub.mu.RLock()
	cur := hub.active["acme.com|u1"]
	hub.mu.RUnlock()
	t.Fatalf("active mapping not cleared after last page left: %q", cur)
}

// TestNewConversationInheritsCredentials 断言：切换对话后用户凭证不丢失。
// 不继承会导致后续工具调用静默降权。
func TestNewConversationInheritsCredentials(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "tok-123",
		"credentialType": "bearer",
		"page":           map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	oldSess, _ := hub.Session(ready.SessionID)
	if oldSess.Credentials == nil || oldSess.Credentials.Value != "tok-123" {
		t.Fatalf("credentials not registered: %+v", oldSess.Credentials)
	}

	writeMsg(t, c, map[string]any{"type": "conversation.new"})
	switched := waitForType(t, c, MsgConversationSwitched)

	newSess, ok := hub.Session(switched.SessionID)
	if !ok {
		t.Fatal("new session not found")
	}
	if newSess.Credentials == nil {
		t.Fatal("credentials must be inherited by the new conversation")
	}
	if newSess.Credentials.Value != "tok-123" || newSess.Credentials.Type != "bearer" {
		t.Fatalf("unexpected inherited credentials: %+v", newSess.Credentials)
	}
}
