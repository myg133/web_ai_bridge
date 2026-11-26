package server

import (
	"context"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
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
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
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
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "x"})
	first := readMsg(t, c)
	for first.Type != MsgChatDelta {
		first = readMsg(t, c)
	}

	writeMsg(t, c, map[string]any{"type": "chat.cancel", "turnId": first.TurnID})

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
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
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
