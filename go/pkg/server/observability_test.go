package server

import (
	"bytes"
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

// capturingAuditor 记录所有审计事件，便于断言「不含凭证」。
type capturingAuditor struct {
	mu    sync.Mutex
	tools []ToolAuditEvent
	turns []TurnAuditEvent
}

func (c *capturingAuditor) ToolInvoked(ev ToolAuditEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tools = append(c.tools, ev)
}

func (c *capturingAuditor) TurnFinished(ev TurnAuditEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turns = append(c.turns, ev)
}

func TestMetricsEndpointReportsCounters(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	c := dialWS(t, ts)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	resp, err := http.Get(ts.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m MetricsSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.PagesConnected < 1 {
		t.Fatalf("pagesConnected = %d, want >= 1", m.PagesConnected)
	}
}

func TestToolCallIsMeasuredAndAudited(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	auditor := &capturingAuditor{}
	srv := NewServer(log, Config{Auditor: auditor})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:]+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	writeMsg(t, c, map[string]any{
		"type":  "tool.register",
		"tools": []map[string]any{{"name": "x.y", "description": "d", "inputSchema": map[string]any{}}},
	})
	waitForTool(t, srv.Hub(), ready.SessionID, "x.y")

	// 用 MCP 调一次，浏览器侧回结果
	go func() {
		for {
			out, err := readMsgAsync(ctx, c)
			if err != nil {
				return
			}
			if out.Type == MsgToolInvoke {
				writeMsg(t, c, map[string]any{
					"type": "tool.result", "invokeId": out.InvokeID,
					"result": map[string]any{"ok": true, "data": map[string]any{"v": 1}},
				})
				return
			}
		}
	}()

	// 必须经 MCP 调用，指标与审计记在 MCP 层
	if got := rpcCall(t, ts, ready.SessionID, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "x.y", "arguments": map[string]any{"a": "b"}},
	}); got["error"] != nil {
		t.Fatalf("rpc error: %+v", got)
	}

	snap := srv.Hub().Metrics().Snapshot()
	if snap.ToolCalls < 1 {
		t.Fatalf("toolCalls = %d, want >= 1", snap.ToolCalls)
	}
}

// TestAuditLogNeverContainsCredentials 是核心安全断言：
// 审计事件里不得出现 token 值，只允许出现用户标识。
func TestAuditLogNeverContainsCredentials(t *testing.T) {
	const secret = "SECRET-BEARER-XYZ"

	var buf bytes.Buffer
	var mu sync.Mutex
	log := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), nil))
	auditor := NewSlogAuditor(log)

	srv := NewServer(log, Config{Auditor: auditor})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:]+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1",
		"userId":         "user-42",
		"userToken":      secret,
		"credentialType": "bearer",
		"page":           map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	writeMsg(t, c, map[string]any{
		"type":  "tool.register",
		"tools": []map[string]any{{"name": "x.y", "description": "d", "inputSchema": map[string]any{}}},
	})
	waitForTool(t, srv.Hub(), ready.SessionID, "x.y")

	go func() {
		for {
			out, err := readMsgAsync(ctx, c)
			if err != nil {
				return
			}
			if out.Type == MsgToolInvoke {
				writeMsg(t, c, map[string]any{
					"type": "tool.result", "invokeId": out.InvokeID,
					"result": map[string]any{"ok": true},
				})
				return
			}
		}
	}()

	rpcCall(t, ts, ready.SessionID, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "x.y"},
	})

	mu.Lock()
	out := buf.String()
	mu.Unlock()

	if strings.Contains(out, secret) {
		t.Fatalf("凭证泄漏进审计日志:\n%s", out)
	}
	if !strings.Contains(out, "user-42") {
		t.Fatalf("审计日志应包含用户标识以便追溯:\n%s", out)
	}
}

// TestRedactCredentials 断言凭证脱敏函数不返回原始值。
func TestRedactCredentials(t *testing.T) {
	cases := []*core.Credentials{
		nil,
		{Type: "bearer", Value: "SECRET"},
		{Type: "cookie", Value: "session=abc"},
		{Type: "header", Headers: map[string]string{"X-A": "1", "X-B": "2"}},
	}
	for _, c := range cases {
		got := redactCredentials(c)
		if strings.Contains(got, "SECRET") || strings.Contains(got, "abc") || strings.Contains(got, "X-A") {
			t.Fatalf("redactCredentials leaked: %q", got)
		}
	}
}

// TestTurnMetrics 断言回合指标被正确计数。
func TestTurnMetrics(t *testing.T) {
	hub, relay := newTestRelay(t)
	sess := &core.ConversationSession{ID: "s1", SiteID: "acme.com", UserID: "u1"}
	hub.putSessionForTest(sess)
	relay.SetHandler(&scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDelta, Text: "ok"},
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}})

	events, err := relay.Run(context.Background(), "s1", "x", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}

	snap := hub.Metrics().Snapshot()
	if snap.TurnsStarted != 1 || snap.TurnsDone != 1 {
		t.Fatalf("unexpected turn metrics: %+v", snap)
	}
}

// writerFunc 把函数适配为 io.Writer。
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// TestSnapshotMetricsAreCounted 断言快照接受/丢弃被计数（此前恒为 0）。
func TestSnapshotMetricsAreCounted(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	_ = readMsg(t, c)

	// 1 条有效快照
	writeMsg(t, c, map[string]any{
		"type":     "snapshot.update",
		"snapshot": map[string]any{"rev": 5, "elements": []map[string]any{}},
	})
	// 1 条过期快照（rev 更小）
	writeMsg(t, c, map[string]any{
		"type":     "snapshot.update",
		"snapshot": map[string]any{"rev": 1, "elements": []map[string]any{}},
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m := hub.Metrics().Snapshot()
		if m.SnapshotsAccepted >= 1 && m.SnapshotsDropped >= 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("snapshot metrics not counted: %+v", hub.Metrics().Snapshot())
}

// TestListPagesIsCounted 断言内置工具也计入 toolCalls（此前被提前 return 绕过）。
func TestListPagesIsCounted(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	c := dialWS(t, ts)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	before := srv.Hub().Metrics().Snapshot().ToolCalls
	rpcCall(t, ts, ready.SessionID, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "list_pages"},
	})
	after := srv.Hub().Metrics().Snapshot().ToolCalls
	if after != before+1 {
		t.Fatalf("list_pages not counted: before=%d after=%d", before, after)
	}
}

// TestAuditPageIDIsPopulated 断言审计事件能溯源到页面。
func TestAuditPageIDIsPopulated(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	auditor := &capturingAuditor{}
	srv := NewServer(log, Config{Auditor: auditor})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	c, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:]+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	writeMsg(t, c, map[string]any{
		"type":  "tool.register",
		"tools": []map[string]any{{"name": "x.y", "description": "d", "inputSchema": map[string]any{}}},
	})
	waitForTool(t, srv.Hub(), ready.SessionID, "x.y")

	go func() {
		for {
			out, err := readMsgAsync(ctx, c)
			if err != nil {
				return
			}
			if out.Type == MsgToolInvoke {
				writeMsg(t, c, map[string]any{
					"type": "tool.result", "invokeId": out.InvokeID,
					"result": map[string]any{"ok": true},
				})
				return
			}
		}
	}()

	rpcCall(t, ts, ready.SessionID, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "x.y"},
	})

	auditor.mu.Lock()
	defer auditor.mu.Unlock()
	if len(auditor.tools) == 0 {
		t.Fatal("no audit event recorded")
	}
	last := auditor.tools[len(auditor.tools)-1]
	if last.PageID == "" {
		t.Fatalf("audit PageID must not be empty: %+v", last)
	}
}
