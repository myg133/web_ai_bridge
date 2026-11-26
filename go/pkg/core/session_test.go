package core

import (
	"testing"
	"time"
)

func TestAppendHistory(t *testing.T) {
	s := &ConversationSession{ID: "s1"}
	before := time.Now()
	s.AppendHistory("user", "hello")
	if len(s.History) != 1 || s.History[0].Role != "user" || s.History[0].Content != "hello" {
		t.Fatalf("unexpected history: %+v", s.History)
	}
	if s.History[0].At.Before(before) {
		t.Fatal("timestamp not set")
	}
	if s.UpdatedAt.Before(before) {
		t.Fatalf("UpdatedAt not refreshed: %v", s.UpdatedAt)
	}
}
