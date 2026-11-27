package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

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

// discardLogger 返回一个丢弃输出的 logger（信任度测试用）。
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// newMux 构造一个只含 /ws 的 mux。
func newMux(hub *Hub) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(hub.log, hub))
	return mux
}

// newTestServerWith 用给定的 mux 起测试服务器。
func newTestServerWith(t *testing.T, mux *http.ServeMux) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// dialWSTo 连接任意 http 测试服务器的 /ws。
func dialWSTo(t *testing.T, srv interface{}) *websocket.Conn {
	t.Helper()
	s, ok := srv.(*httptest.Server)
	if !ok {
		t.Fatalf("expected *httptest.Server, got %T", srv)
	}
	return dialWS(t, s)
}
