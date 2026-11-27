package engine

import (
	"bufio"
	"os"
	"strings"
	"testing"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

func parseFile(t *testing.T, path string, parser Parser) ([]core.ChatEvent, string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var events []core.ChatEvent
	var sessionID string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Bytes()
		if sid := parser.SessionID(line); sid != "" {
			sessionID = sid
		}
		evs, err := parser.Parse(line)
		if err != nil {
			t.Fatalf("parse error on %q: %v", sc.Text(), err)
		}
		events = append(events, evs...)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return events, sessionID
}

func countDones(events []core.ChatEvent) int {
	n := 0
	for _, e := range events {
		if e.Type == core.ChatEventDone {
			n++
		}
	}
	return n
}

func TestPiParser(t *testing.T) {
	events, sessionID := parseFile(t, "testdata/pi_sample.jsonl", piParser{})

	if sessionID != "sess-pi-001" {
		t.Fatalf("session id = %q", sessionID)
	}

	var text strings.Builder
	var done bool
	for _, ev := range events {
		switch ev.Type {
		case core.ChatEventDelta:
			text.WriteString(ev.Text)
		case core.ChatEventDone:
			done = true
			if ev.StopReason != core.StopEndTurn {
				t.Fatalf("stop reason = %q", ev.StopReason)
			}
		}
	}
	if text.String() != "你好" {
		t.Fatalf("text = %q, want 你好", text.String())
	}
	if !done {
		t.Fatal("expected done")
	}
	if n := countDones(events); n != 1 {
		t.Fatalf("done count = %d, want exactly 1", n)
	}
}

func TestPiParserDeltaIsPerToken(t *testing.T) {
	// pi 有 token 级增量：两行应产生两个独立 delta
	evs1, _ := piParser{}.Parse([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"你"}}`))
	evs2, _ := piParser{}.Parse([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"好"}}`))
	if len(evs1) != 1 || len(evs2) != 1 {
		t.Fatalf("expected one delta each: %v / %v", evs1, evs2)
	}
	if evs1[0].Text != "你" || evs2[0].Text != "好" {
		t.Fatalf("unexpected: %v %v", evs1, evs2)
	}
}

func TestPiParserAbortedYieldsCancelled(t *testing.T) {
	evs, err := piParser{}.Parse([]byte(`{"type":"agent_settled","aborted":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].StopReason != core.StopCancelled {
		t.Fatalf("unexpected: %+v", evs)
	}
}

func TestCodexParser(t *testing.T) {
	events, sessionID := parseFile(t, "testdata/codex_sample.jsonl", codexParser{})

	if sessionID != "sess-codex-001" {
		t.Fatalf("session id = %q", sessionID)
	}

	var text strings.Builder
	for _, ev := range events {
		if ev.Type == core.ChatEventDelta {
			text.WriteString(ev.Text)
		}
	}
	if text.String() != "你好" {
		t.Fatalf("text = %q, want 你好", text.String())
	}
	if strings.Contains(text.String(), "思考中") {
		t.Fatal("reasoning must not be surfaced as delta")
	}
	if n := countDones(events); n != 1 {
		t.Fatalf("done count = %d, want exactly 1", n)
	}
}

func TestCodexParserIgnoresToolCalls(t *testing.T) {
	line := []byte(`{"type":"item.completed","item":{"id":"i","type":"mcp_tool_call","server":"t","tool":"x","status":"completed"}}`)
	evs, err := codexParser{}.Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 0 {
		t.Fatalf("tool call must not become delta: %+v", evs)
	}
}

func TestCodexParserError(t *testing.T) {
	evs, err := codexParser{}.Parse([]byte(`{"type":"error","message":"boom"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Type != core.ChatEventError || evs[0].Message != "boom" {
		t.Fatalf("unexpected: %+v", evs)
	}
}

func TestCodexParserNestedErrorMessage(t *testing.T) {
	evs, err := codexParser{}.Parse([]byte(`{"type":"error","error":{"message":"nested boom"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Message != "nested boom" {
		t.Fatalf("unexpected: %+v", evs)
	}
}

func TestRawTextParser(t *testing.T) {
	evs, err := rawTextParser{}.Parse([]byte("  纯文本  "))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Text != "纯文本" {
		t.Fatalf("unexpected: %+v", evs)
	}

	evs, _ = rawTextParser{}.Parse([]byte("   "))
	if len(evs) != 0 {
		t.Fatalf("blank line must yield no events: %+v", evs)
	}
}

func TestParsersTolerateGarbage(t *testing.T) {
	if _, err := (piParser{}).Parse([]byte("not json")); err == nil {
		t.Fatal("pi: expected error")
	}
	if _, err := (codexParser{}).Parse([]byte("not json")); err == nil {
		t.Fatal("codex: expected error")
	}
	if sid := (piParser{}).SessionID([]byte("not json")); sid != "" {
		t.Fatalf("pi sid = %q", sid)
	}
	if sid := (codexParser{}).SessionID([]byte("not json")); sid != "" {
		t.Fatalf("codex sid = %q", sid)
	}
}

func TestParserFactoryMatchesConfigKnownParsers(t *testing.T) {
	// 保持「配置校验通过 ⇒ 能构造」这一不变式
	for _, name := range []string{"pi", "codex", "raw_text"} {
		if _, ok := parserFactory(name); !ok {
			t.Fatalf("parserFactory missing %q", name)
		}
	}
	if _, ok := parserFactory("nonexistent"); ok {
		t.Fatal("parserFactory should reject unknown names")
	}
}

func TestPiParserEmitsToolSteps(t *testing.T) {
	// tool_execution_start
	start := []byte(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"mcp__aibridge__read_page","args":{}}`)
	evs, err := piParser{}.Parse(start)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Type != core.ChatEventTool {
		t.Fatalf("expected tool event, got %+v", evs)
	}
	if evs[0].Tool.Phase != "start" || evs[0].Tool.Name != "read_page" {
		t.Fatalf("unexpected step: %+v", evs[0].Tool)
	}

	// tool_execution_end
	end := []byte(`{"type":"tool_execution_end","toolCallId":"c1","toolName":"mcp__aibridge__read_page","result":{"content":[{"type":"text","text":"{\"elements\":[]}"}]}}`)
	evs, err = piParser{}.Parse(end)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Tool.Phase != "end" {
		t.Fatalf("unexpected: %+v", evs)
	}
	if !evs[0].Tool.OK || evs[0].Tool.Summary == "" {
		t.Fatalf("end step should carry result: %+v", evs[0].Tool)
	}
}

func TestCleanToolName(t *testing.T) {
	cases := map[string]string{
		"mcp__aibridge__read_page":    "read_page",
		"mcp__aibridge__order.submit": "order.submit",
		"read_page":                   "read_page",
		"":                            "",
	}
	for in, want := range cases {
		if got := cleanToolName(in); got != want {
			t.Errorf("cleanToolName(%q) = %q, want %q", in, got, want)
		}
	}
}
