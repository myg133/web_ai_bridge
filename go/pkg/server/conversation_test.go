package server

import (
	"context"
	"testing"
	"time"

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
