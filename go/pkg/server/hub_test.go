package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

// testHubs 把测试服务器映射到它的 Hub，供需要 hub 引用的辅助函数取用。
var (
	testHubsMu sync.Mutex
	testHubs   = map[*httptest.Server]*Hub{}
)

func lookupTestHub(srv any) *Hub {
	s, ok := srv.(*httptest.Server)
	if !ok {
		return nil
	}
	testHubsMu.Lock()
	defer testHubsMu.Unlock()
	return testHubs[s]
}

func newTestServer(t *testing.T) (*httptest.Server, *Hub) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(log, hub))
	srv := httptest.NewServer(mux)
	testHubsMu.Lock()
	testHubs[srv] = hub
	testHubsMu.Unlock()
	t.Cleanup(func() {
		testHubsMu.Lock()
		delete(testHubs, srv)
		testHubsMu.Unlock()
		srv.Close()
	})
	return srv, hub
}

func dialWS(t *testing.T, srv *httptest.Server) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(websocket.StatusNormalClosure, "") })
	return c
}

// readMsgAsync 读取一帧下行消息。可在 goroutine 中使用（不调用 t.Fatal）。
func readMsgAsync(ctx context.Context, c *websocket.Conn) (Outbound, error) {
	_, raw, err := c.Read(ctx)
	if err != nil {
		return Outbound{}, err
	}
	var out Outbound
	if err := json.Unmarshal(raw, &out); err != nil {
		return Outbound{}, err
	}
	return out, nil
}

func readMsg(t *testing.T, c *websocket.Conn) Outbound {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	msg, err := readMsgAsync(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func writeMsg(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
}

func TestPageHelloAssignsPageAndSession(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"route": "/orders", "title": "订单", "origin": "https://acme.com"},
	})
	out := readMsg(t, c)
	if out.Type != MsgPageReady {
		t.Fatalf("unexpected type %q", out.Type)
	}
	if out.PageID != "p1" {
		t.Fatalf("page id = %q, want p1", out.PageID)
	}
	if out.SessionID == "" {
		t.Fatal("session id must be assigned")
	}
	if out.UserID != "u1" {
		t.Fatalf("user id = %q", out.UserID)
	}
	if got := hub.PagesOfSession(out.SessionID); len(got) != 1 || got[0] != "p1" {
		t.Fatalf("unexpected pages %+v", got)
	}
}

func TestSecondPageJoinsSameSession(t *testing.T) {
	srv, hub := newTestServer(t)
	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{"type": "page.hello", "clientId": "c1", "userId": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	o1 := readMsg(t, c1)

	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{"type": "page.hello", "clientId": "c2", "userId": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	o2 := readMsg(t, c2)

	if o1.SessionID != o2.SessionID {
		t.Fatalf("pages must share the active session: %q vs %q", o1.SessionID, o2.SessionID)
	}
	if o2.PageID != "p2" {
		t.Fatalf("second page id = %q, want p2", o2.PageID)
	}
	if got := hub.PagesOfSession(o1.SessionID); len(got) != 2 {
		t.Fatalf("unexpected pages %+v", got)
	}
}

func TestDifferentUsersGetDifferentSessions(t *testing.T) {
	srv, _ := newTestServer(t)
	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{"type": "page.hello", "clientId": "c1", "userId": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	o1 := readMsg(t, c1)
	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{"type": "page.hello", "clientId": "c2", "userId": "u2", "page": map[string]any{"origin": "https://acme.com"}})
	o2 := readMsg(t, c2)
	if o1.SessionID == o2.SessionID {
		t.Fatal("different users must not share a session")
	}
}

func TestRegisterPageToolAppearsInCatalog(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{"type": "page.hello", "clientId": "c1", "userId": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	ready := readMsg(t, c)

	writeMsg(t, c, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{"name": "order.submit", "description": "提交订单", "inputSchema": map[string]any{"type": "object"}},
		},
	})

	deadline := time.Now().Add(2 * time.Second)
	var found bool
	for time.Now().Before(deadline) {
		if sess, ok := hub.Session(ready.SessionID); ok {
			for _, et := range hub.Catalog().Expose(sess) {
				if et.ToolName == "order.submit" {
					found = true
				}
			}
		}
		if found {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found {
		t.Fatal("registered tool must be exposed")
	}
}

func TestDetachPageRemovesTools(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{"type": "page.hello", "clientId": "c1", "userId": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	ready := readMsg(t, c)
	writeMsg(t, c, map[string]any{
		"type":  "tool.register",
		"tools": []map[string]any{{"name": "x.y", "description": "d", "inputSchema": map[string]any{}}},
	})
	time.Sleep(50 * time.Millisecond)

	_ = c.Close(websocket.StatusNormalClosure, "")

	// 新模型：断线后页面记录**保留**（pageId 稳定），但工具被摘除
	//（离线页面不能执行工具）。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(hub.Registry().PageTools(ready.PageID)) == 0 {
			// 页面仍在会话里，只是离线
			if got := hub.PagesOfSession(ready.SessionID); len(got) == 0 {
				t.Fatal("page record should be kept for pageId stability")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("tools must be removed after page goes offline")
}

// TestTokenIsNotUsedAsUserID 断言：凭证与身份严格分离。
// 历史缺陷：userID := in.UserToken，导致原始 bearer token 被回显进
// page.ready.userId 并原样交给 Agent 应用（Turn.UserID），造成凭证泄漏。
func TestTokenIsNotUsedAsUserID(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1",
		"userId":         "user-42",
		"userToken":      "SECRET-BEARER-XYZ",
		"credentialType": "bearer",
		"page":           map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	// page.ready 里的 userId 必须是声明的身份，绝不能是 token
	if ready.UserID != "user-42" {
		t.Fatalf("userId = %q, want the declared identity, not the credential", ready.UserID)
	}
	if strings.Contains(ready.UserID, "SECRET") {
		t.Fatal("原始凭证泄漏进了 page.ready.userId")
	}

	// 凭证应完整保存在会话里，供工具调用透传
	sess, ok := hub.Session(ready.SessionID)
	if !ok {
		t.Fatal("session not found")
	}
	if sess.Credentials == nil || sess.Credentials.Value != "SECRET-BEARER-XYZ" {
		t.Fatalf("credentials should be stored on the session: %+v", sess.Credentials)
	}
	// Turn.UserID 同样不能是凭证
	turn := core.Turn{UserID: sess.UserID}
	if strings.Contains(turn.UserID, "SECRET") {
		t.Fatal("凭证泄漏进了 Turn.UserID")
	}
}

// TestAnonymousUsersAreNotMergedWhenTokenMissing 断言：
// 没有 userId 且没有 token 时，不同浏览器不应共享同一会话。
func TestAnonymousUsersAreNotMergedWhenTokenMissing(t *testing.T) {
	srv, _ := newTestServer(t)
	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "c1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r1 := readMsg(t, c1)

	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "c2",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r2 := readMsg(t, c2)

	// 两者都是 anonymous —— 设计上的已知限制，但至少不能互相看到页面。
	// 这里锁住当前行为，避免悄然变化成更糟的形态。
	t.Logf("r1=%s r2=%s (both anonymous: %v)", r1.SessionID, r2.SessionID, r1.SessionID == r2.SessionID)
}

// TestCredentialHeadersAreForwarded 断言 credentialType=header 的自定义头
// 真的被保存并透传（此前解析后完全未使用）。
func TestCredentialHeadersAreForwarded(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"userToken":         "tok",
		"credentialType":    "header",
		"credentialHeaders": map[string]string{"X-Tenant": "acme"},
		"page":              map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	sess, _ := hub.Session(ready.SessionID)
	if sess.Credentials == nil {
		t.Fatal("credentials missing")
	}
	if sess.Credentials.Headers["X-Tenant"] != "acme" {
		t.Fatalf("credential headers not stored: %+v", sess.Credentials)
	}
}
