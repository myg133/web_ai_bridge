package server

// 本文件锁住「回合内调用页面工具不死锁」这条核心能力。
//
// 历史缺陷：startChatTurn 在 WS 读循环里同步调用 relay.Run → handler.Handle。
// 若 handler 内同步调用 agent.Client.CallTool（这正是 Turn.Tools 存在的意义），
// 工具执行结果需要读循环投递 tool.result —— 而读循环正卡在 Handle 里，
// 于是永久死锁，浏览器收不到 chat.done。

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/agent"
	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

// syncToolCallingAgent 在 Handle 内部**同步**调用 MCP 工具。
// 旧实现在这里必然死锁；正确实现必须能跑通。
type syncToolCallingAgent struct {
	mcp *agent.Client
}

func (a *syncToolCallingAgent) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	// 同步调用，不另起 goroutine —— 这是死锁的触发条件
	res, err := a.mcp.CallTool(ctx, "order.submit", map[string]any{"sku": "A-1"})
	if err != nil {
		ch := make(chan core.ChatEvent, 1)
		ch <- core.ChatEvent{Type: core.ChatEventError, Message: err.Error()}
		close(ch)
		return ch, nil
	}
	ch := make(chan core.ChatEvent, 2)
	ch <- core.ChatEvent{Type: core.ChatEventDelta, Text: "done:" + res.Text()}
	ch <- core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndTurn}
	close(ch)
	return ch, nil
}

func TestChatTurnCanCallPageToolWithoutDeadlock(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	browser, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:]+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, browser, map[string]any{
		"type": "page.hello", "clientId": "b1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, browser)
	writeMsg(t, browser, map[string]any{
		"type":  "tool.register",
		"tools": []map[string]any{{"name": "order.submit", "description": "d", "inputSchema": map[string]any{"type": "object"}}},
	})
	waitForTool(t, srv.Hub(), ready.SessionID, "order.submit")

	// 装上同步调工具的 agent
	mcp := agent.NewClient(ts.URL, ready.SessionID)
	if err := mcp.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	srv.ChatRelay().SetHandler(&syncToolCallingAgent{mcp: mcp})

	// 单一读循环：收到 tool.invoke 就地回 tool.result，其余转给主流程
	inbound := make(chan Outbound, 32)
	go func() {
		for {
			out, err := readMsgAsync(ctx, browser)
			if err != nil {
				close(inbound)
				return
			}
			if out.Type == MsgToolInvoke {
				writeMsg(t, browser, map[string]any{
					"type":     "tool.result",
					"invokeId": out.InvokeID,
					"result":   map[string]any{"ok": true, "data": map[string]any{"orderId": "ord-9"}},
				})
				continue
			}
			select {
			case inbound <- out:
			case <-ctx.Done():
				return
			}
		}
	}()

	writeMsg(t, browser, map[string]any{"type": "chat.message", "text": "下单"})

	var got strings.Builder
	deadline := time.After(10 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatalf("deadlock: never received chat.done; deltas=%q", got.String())
		case out, ok := <-inbound:
			if !ok {
				t.Fatal("connection closed before chat.done")
			}
			switch out.Type {
			case MsgChatDelta:
				got.WriteString(out.Text)
			case MsgChatDone:
				if !strings.Contains(got.String(), "ord-9") {
					t.Fatalf("reply must contain tool result, got %q", got.String())
				}
				return
			case MsgChatError:
				t.Fatalf("chat error: %s", out.Message)
			}
		}
	}
}

// TestChatTurnCancelledOnDisconnect 断言：页面断开后回合被取消，
// 而不是让 Agent 继续运行、会话永久 busy。
func TestChatTurnCancelledOnDisconnect(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	browser, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:]+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	writeMsg(t, browser, map[string]any{
		"type": "page.hello", "clientId": "b1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, browser)

	// handler 一直挂起直到 ctx 被取消
	srv.ChatRelay().SetHandler(&burstHandler{n: 1, prefix: "x"})

	writeMsg(t, browser, map[string]any{"type": "chat.message", "text": "go"})
	time.Sleep(100 * time.Millisecond)

	// 关掉页面
	_ = browser.Close(websocket.StatusNormalClosure, "")

	// 会话应在合理时间内不再 busy
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !srv.Hub().Turns().busy(ready.SessionID) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("turn stayed busy after page disconnected: ctx was not tied to connection lifetime")
}
