package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

func TestRemoteChatHandlerStreamsSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)

		events := []core.ChatEvent{
			{Type: core.ChatEventDelta, Text: "你"},
			{Type: core.ChatEventDelta, Text: "好"},
			{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
		}
		for _, ev := range events {
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
			fl.Flush()
		}
	}))
	defer srv.Close()

	h := NewRemoteChatHandler(srv.URL)
	events, err := h.Handle(context.Background(), core.Turn{SessionID: "s1", Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}

	var texts []string
	var done bool
	for ev := range events {
		switch ev.Type {
		case core.ChatEventDelta:
			texts = append(texts, ev.Text)
		case core.ChatEventDone:
			done = true
		}
	}
	if !done {
		t.Fatal("expected done")
	}
	if len(texts) != 2 || texts[0] != "你" || texts[1] != "好" {
		t.Fatalf("unexpected deltas: %v", texts)
	}
}

func TestRemoteChatHandlerForwardsTurn(t *testing.T) {
	var got core.Turn
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		b, _ := json.Marshal(core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndTurn})
		fmt.Fprintf(w, "data: %s\n\n", b)
		w.(http.Flusher).Flush()
	}))
	defer srv.Close()

	h := NewRemoteChatHandler(srv.URL)
	turn := core.Turn{
		SessionID: "s1",
		SiteID:    "acme.com",
		UserID:    "u1",
		Text:      "帮我下单",
		History:   []core.Message{{Role: "user", Content: "hi"}},
	}
	events, err := h.Handle(context.Background(), turn)
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}

	if got.SessionID != "s1" || got.Text != "帮我下单" || got.UserID != "u1" {
		t.Fatalf("remote handler got wrong turn: %+v", got)
	}
	if len(got.History) != 1 {
		t.Fatalf("history not forwarded: %+v", got.History)
	}
}

func TestRemoteChatHandlerNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, "boom")
	}))
	defer srv.Close()

	h := NewRemoteChatHandler(srv.URL)
	if _, err := h.Handle(context.Background(), core.Turn{SessionID: "s1"}); err == nil {
		t.Fatal("expected error for non-200")
	}
}

func TestRemoteChatHandlerCancel(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		b, _ := json.Marshal(core.ChatEvent{Type: core.ChatEventDelta, Text: "a"})
		fmt.Fprintf(w, "data: %s\n\n", b)
		fl.Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	h := NewRemoteChatHandler(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	events, err := h.Handle(ctx, core.Turn{SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}

	<-events // 第一个增量
	cancel()

	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-events:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("channel not closed after cancel")
		}
	}
}
