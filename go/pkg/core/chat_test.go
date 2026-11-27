package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type fakeHandler struct {
	got Turn
}

func (f *fakeHandler) Handle(ctx context.Context, turn Turn) (<-chan ChatEvent, error) {
	f.got = turn
	ch := make(chan ChatEvent, 3)
	ch <- ChatEvent{Type: ChatEventDelta, Text: "你"}
	ch <- ChatEvent{Type: ChatEventDelta, Text: "好"}
	ch <- ChatEvent{Type: ChatEventDone, StopReason: StopEndTurn}
	close(ch)
	return ch, nil
}

func TestChatHandlerInterface(t *testing.T) {
	var h ChatHandler = &fakeHandler{}
	turn := Turn{
		SessionID: "s1",
		SiteID:    "acme.com",
		UserID:    "u1",
		Text:      "帮我下单",
		History:   []Message{{Role: "user", Content: "hi"}},
	}
	ch, err := h.Handle(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}

	var texts []string
	var done bool
	for ev := range ch {
		switch ev.Type {
		case ChatEventDelta:
			texts = append(texts, ev.Text)
		case ChatEventDone:
			done = true
			if ev.StopReason != StopEndTurn {
				t.Fatalf("unexpected stop reason %q", ev.StopReason)
			}
		}
	}
	if !done {
		t.Fatal("expected done event")
	}
	if len(texts) != 2 || texts[0] != "你" || texts[1] != "好" {
		t.Fatalf("unexpected deltas: %v", texts)
	}
}

func TestTurnHistoryIsCopyable(t *testing.T) {
	sess := &ConversationSession{ID: "s1"}
	sess.AppendHistory("user", "第一句")
	sess.AppendHistory("assistant", "第二句")

	hist := sess.HistorySnapshot()
	if len(hist) != 2 {
		t.Fatalf("unexpected history len %d", len(hist))
	}
	hist[0].Content = "mutated"
	if sess.History[0].Content != "第一句" {
		t.Fatal("HistorySnapshot must return a copy")
	}
}

func TestMessageTimestamp(t *testing.T) {
	before := time.Now()
	sess := &ConversationSession{ID: "s1"}
	sess.AppendHistory("user", "x")
	if sess.History[0].At.Before(before) {
		t.Fatal("timestamp not set")
	}
}

func TestChatEventBindingSerializes(t *testing.T) {
	ev := ChatEvent{
		Type: ChatEventDone,
		Binding: &AgentBinding{
			Engine:       "codex",
			AgentSession: "sess-1",
			BoundAt:      time.Now(),
		},
	}
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"engine":"codex"`) {
		t.Fatalf("binding not serialized: %s", b)
	}
	if !strings.Contains(string(b), `"agentSession":"sess-1"`) {
		t.Fatalf("agentSession not serialized: %s", b)
	}
}

func TestTurnCarriesAgentBinding(t *testing.T) {
	turn := Turn{
		SessionID:    "s1",
		AgentBinding: &AgentBinding{Engine: "pi", AgentSession: "ps-1"},
	}
	b, err := json.Marshal(turn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"AgentBinding"`) {
		t.Fatalf("Turn should serialize AgentBinding: %s", b)
	}
}
