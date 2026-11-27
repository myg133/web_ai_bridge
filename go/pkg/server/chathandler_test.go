package server

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

func TestChatMessageStreamsToPage(t *testing.T) {
	srv, hub := newTestServer(t)
	relay := NewChatRelay(hub.log, hub)
	hub.SetChatRelay(relay)
	relay.SetHandler(&scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDelta, Text: "你"},
		{Type: core.ChatEventDelta, Text: "好"},
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}})

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "帮我下单"})

	var deltas []string
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("did not receive chat.done; deltas=%v", deltas)
		default:
		}
		out := readMsg(t, c)
		switch out.Type {
		case MsgChatDelta:
			deltas = append(deltas, out.Text)
		case MsgChatDone:
			if len(deltas) != 2 || deltas[0] != "你" {
				t.Fatalf("unexpected deltas: %v", deltas)
			}
			return
		case MsgPing:
			continue
		}
	}
}

func TestChatCancelStopsTurn(t *testing.T) {
	srv, hub := newTestServer(t)
	relay := NewChatRelay(hub.log, hub)
	hub.SetChatRelay(relay)
	relay.SetHandler(&scriptedHandler{
		delay: 100 * time.Millisecond,
		events: []core.ChatEvent{
			{Type: core.ChatEventDelta, Text: "a"},
			{Type: core.ChatEventDelta, Text: "b"},
			{Type: core.ChatEventDelta, Text: "c"},
			{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
		},
	})

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "x"})

	// 等到第一个 delta，拿到 turnId
	var turnID string
	for turnID == "" {
		out := readMsg(t, c)
		if out.Type == MsgChatDelta {
			turnID = out.TurnID
		}
	}

	writeMsg(t, c, map[string]any{"type": "chat.cancel", "turnId": turnID})

	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("turn never ended after cancel")
		default:
		}
		out := readMsg(t, c)
		if out.Type == MsgChatDone && out.StopReason == string(core.StopCancelled) {
			return
		}
	}
}

func TestChatWithoutRelayIsIgnored(t *testing.T) {
	srv, hub := newTestServer(t)
	// 不安装 relay
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	// 发消息后连接应保持存活（能收到 ping 或后续消息）
	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "x"})
	writeMsg(t, c, map[string]any{"type": "ping", "ts": 1})

	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("connection should stay alive")
		default:
		}
		out := readMsg(t, c)
		if out.Type == MsgPing {
			_ = hub
			return
		}
	}
}

var _ = context.Background

// TestChatWithoutHandlerReportsError 断言：没配 ChatHandler 时，
// 浏览器必须收到 chat.error 而不是被静默丢弃（否则前端一直转圈）。
func TestChatWithoutHandlerReportsError(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{}) // 不配 ChatHandler / RemoteChatURL
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	c := dialWS(t, ts)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "hello"})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		out := readMsg(t, c)
		if out.Type == MsgChatError {
			if !strings.Contains(out.Message, "not configured") {
				t.Fatalf("unexpected error message: %q", out.Message)
			}
			return
		}
	}
	t.Fatal("expected chat.error when no handler is configured")
}

// TestServerWiresConfiguredHandler 断言 NewServer 会接上 Config 里的 handler。
func TestServerWiresConfiguredHandler(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDelta, Text: "ok"},
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}}
	srv := NewServer(log, Config{ChatHandler: h})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	if srv.ChatRelay() == nil || srv.ChatRelay().Handler() == nil {
		t.Fatal("NewServer must wire Config.ChatHandler into the relay")
	}

	c := dialWS(t, ts)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "hi"})

	var got string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		out := readMsg(t, c)
		if out.Type == MsgChatDelta {
			got += out.Text
		}
		if out.Type == MsgChatDone {
			if got != "ok" {
				t.Fatalf("unexpected reply: %q", got)
			}
			return
		}
		if out.Type == MsgChatError {
			t.Fatalf("unexpected chat error: %s", out.Message)
		}
	}
	t.Fatal("never received chat.done")
}

// panicHandler 在 Handle 里 panic，用于验证框架不会因此崩溃。
type panicHandler struct{}

func (p *panicHandler) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	panic("boom from agent")
}

// TestHandlerPanicDoesNotCrashServer 断言 handler panic 只影响当前回合，
// 不会带崩进程（否则所有用户的连接都会断）。
func TestHandlerPanicDoesNotCrashServer(t *testing.T) {
	srv, hub := newTestServer(t)
	relay := NewChatRelay(hub.log, hub)
	relay.SetHandler(&panicHandler{})
	hub.SetChatRelay(relay)

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "x"})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		msg := readMsg(t, c)
		if msg.Type == MsgChatError {
			if !strings.Contains(msg.Message, "internal error") {
				t.Fatalf("unexpected message: %q", msg.Message)
			}
			return
		}
	}
	t.Fatal("expected chat.error after handler panic")
}

// TestServerStillUsableAfterHandlerPanic 断言 panic 之后服务器仍能处理新回合。
func TestServerStillUsableAfterHandlerPanic(t *testing.T) {
	srv, hub := newTestServer(t)
	relay := NewChatRelay(hub.log, hub)
	relay.SetHandler(&panicHandler{})
	hub.SetChatRelay(relay)

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	// 第一回合 panic
	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "first"})
	waitForChatError(t, c)

	// 换成正常 handler，第二回合应成功
	relay.SetHandler(&scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDelta, Text: "ok"},
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}})
	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "second"})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		msg := readMsg(t, c)
		if msg.Type == MsgChatDone {
			return
		}
	}
	t.Fatal("server not usable after a panicking turn")
}

func waitForChatError(t *testing.T, c *websocket.Conn) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if readMsg(t, c).Type == MsgChatError {
			return
		}
	}
	t.Fatal("expected chat.error")
}
