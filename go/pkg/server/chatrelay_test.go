package server

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

type scriptedHandler struct {
	events  []core.ChatEvent
	delay   time.Duration
	gotTurn core.Turn
}

func (s *scriptedHandler) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	s.gotTurn = turn
	ch := make(chan core.ChatEvent, len(s.events))
	go func() {
		defer close(ch)
		for _, ev := range s.events {
			if s.delay > 0 {
				select {
				case <-time.After(s.delay):
				case <-ctx.Done():
					return
				}
			}
			select {
			case ch <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

func newTestRelay(t *testing.T) (*Hub, *ChatRelay) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	relay := NewChatRelay(log, hub)
	return hub, relay
}

func TestChatRelayStreamsDeltas(t *testing.T) {
	hub, relay := newTestRelay(t)
	sess := &core.ConversationSession{ID: "s1", SiteID: "acme.com", UserID: "u1"}
	hub.putSessionForTest(sess)

	h := &scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDelta, Text: "你"},
		{Type: core.ChatEventDelta, Text: "好"},
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}}
	relay.SetHandler(h)

	events, err := relay.Run(context.Background(), "s1", "帮我下单", nil)
	if err != nil {
		t.Fatal(err)
	}

	var texts []string
	var done bool
	for ev := range events {
		if ev.Type == core.ChatEventDelta {
			texts = append(texts, ev.Text)
		}
		if ev.Type == core.ChatEventDone {
			done = true
		}
	}
	if !done {
		t.Fatal("expected done")
	}
	if len(texts) != 2 {
		t.Fatalf("unexpected deltas: %v", texts)
	}
	if h.gotTurn.Text != "帮我下单" || h.gotTurn.SessionID != "s1" {
		t.Fatalf("handler got wrong turn: %+v", h.gotTurn)
	}
}

func TestChatRelayAppendsHistory(t *testing.T) {
	hub, relay := newTestRelay(t)
	sess := &core.ConversationSession{ID: "s1", SiteID: "acme.com", UserID: "u1"}
	hub.putSessionForTest(sess)

	h := &scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDelta, Text: "好的"},
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}}
	relay.SetHandler(h)

	events, err := relay.Run(context.Background(), "s1", "下单", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}

	got, _ := hub.Session("s1")
	if len(got.History) != 2 {
		t.Fatalf("expected user+assistant history, got %+v", got.History)
	}
	if got.History[0].Role != "user" || got.History[0].Content != "下单" {
		t.Fatalf("unexpected user message: %+v", got.History[0])
	}
	if got.History[1].Role != "assistant" || got.History[1].Content != "好的" {
		t.Fatalf("unexpected assistant message: %+v", got.History[1])
	}
}

func TestChatRelayPassesHistoryToHandler(t *testing.T) {
	hub, relay := newTestRelay(t)
	sess := &core.ConversationSession{ID: "s1"}
	sess.AppendHistory("user", "第一轮")
	sess.AppendHistory("assistant", "第一轮回复")
	hub.putSessionForTest(sess)

	h := &scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}}
	relay.SetHandler(h)

	events, _ := relay.Run(context.Background(), "s1", "第二轮", nil)
	for range events {
	}

	// Turn.History 应包含历史 + 本轮用户消息
	if len(h.gotTurn.History) != 3 {
		t.Fatalf("expected 3 messages in turn history, got %d: %+v", len(h.gotTurn.History), h.gotTurn.History)
	}
	if h.gotTurn.History[2].Content != "第二轮" {
		t.Fatalf("current message must be last: %+v", h.gotTurn.History)
	}
}

func TestChatRelayCancel(t *testing.T) {
	hub, relay := newTestRelay(t)
	sess := &core.ConversationSession{ID: "s1"}
	hub.putSessionForTest(sess)

	h := &scriptedHandler{
		delay: 50 * time.Millisecond,
		events: []core.ChatEvent{
			{Type: core.ChatEventDelta, Text: "a"},
			{Type: core.ChatEventDelta, Text: "b"},
			{Type: core.ChatEventDelta, Text: "c"},
			{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
		},
	}
	relay.SetHandler(h)

	ctx, cancel := context.WithCancel(context.Background())
	events, err := relay.Run(ctx, "s1", "x", nil)
	if err != nil {
		t.Fatal(err)
	}

	// 收到第一个增量后取消
	<-events
	cancel()

	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return // 通道被关闭，取消生效
			}
			if ev.Type == core.ChatEventDone && ev.StopReason == core.StopCancelled {
				return
			}
		case <-deadline:
			t.Fatal("relay did not stop after cancel")
		}
	}
}

func TestChatRelayUnknownSession(t *testing.T) {
	_, relay := newTestRelay(t)
	relay.SetHandler(&scriptedHandler{})
	if _, err := relay.Run(context.Background(), "missing", "x", nil); err == nil {
		t.Fatal("expected error for unknown session")
	}
}

func TestChatRelayNoHandler(t *testing.T) {
	hub, relay := newTestRelay(t)
	hub.putSessionForTest(&core.ConversationSession{ID: "s1"})
	if _, err := relay.Run(context.Background(), "s1", "x", nil); err == nil {
		t.Fatal("expected error when no handler registered")
	}
}

func TestChatRelayCancelDoesNotWriteHistory(t *testing.T) {
	hub, relay := newTestRelay(t)
	sess := &core.ConversationSession{ID: "s1"}
	hub.putSessionForTest(sess)

	relay.SetHandler(&scriptedHandler{
		delay: 50 * time.Millisecond,
		events: []core.ChatEvent{
			{Type: core.ChatEventDelta, Text: "半截"},
			{Type: core.ChatEventDelta, Text: "回复"},
			{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	events, err := relay.Run(ctx, "s1", "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	<-events
	cancel()
	for range events {
	}

	got, _ := hub.Session("s1")
	if len(got.History) != 0 {
		t.Fatalf("cancelled turn must not pollute history, got %+v", got.History)
	}
}
