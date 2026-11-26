package server

import (
	"context"
	"encoding/json"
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

// toolCallingAgent 模拟一个会调用工具的 Agent：
// 收到回合后先调 order.submit，再把结果拼进回复。
type toolCallingAgent struct {
	mcp *agent.Client
}

func (a *toolCallingAgent) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	ch := make(chan core.ChatEvent, 16)
	go func() {
		defer close(ch)

		res, err := a.mcp.CallTool(ctx, "order.submit", map[string]any{"sku": "A-1"})
		if err != nil {
			ch <- core.ChatEvent{Type: core.ChatEventError, Message: err.Error()}
			return
		}
		if res.IsError {
			ch <- core.ChatEvent{Type: core.ChatEventError, Message: "tool failed: " + res.Text()}
			return
		}

		for _, part := range []string{"下单", "完成：", res.Text()} {
			select {
			case ch <- core.ChatEvent{Type: core.ChatEventDelta, Text: part}:
			case <-ctx.Done():
				return
			}
		}
		select {
		case ch <- core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndTurn}:
		case <-ctx.Done():
		}
	}()
	return ch, nil
}

func TestChatEndToEndWithToolCall(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1) 浏览器连接，注册 order.submit
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	browser, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:]+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, browser, map[string]any{
		"type": "page.hello", "clientId": "b1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com", "title": "订单详情"},
	})
	ready := readMsg(t, browser)
	writeMsg(t, browser, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{"name": "order.submit", "description": "提交订单", "inputSchema": map[string]any{"type": "object"}},
		},
	})
	waitForTool(t, srv.Hub(), ready.SessionID, "order.submit")

	// 2) 装一个会调工具的 Agent
	mcp := agent.NewClient(ts.URL, ready.SessionID)
	if err := mcp.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	relay := NewChatRelay(log, srv.Hub())
	relay.SetHandler(&toolCallingAgent{mcp: mcp})
	srv.Hub().SetChatRelay(relay)

	// 3) 浏览器侧同时扮演 tool host 和消息收取方。
	//
	// 一条 WebSocket 上只能有单个读循环（并发读会破坏帧），所以这里
	// 由一个 goroutine 读全部下行消息：遇到 tool.invoke 就地回传结果，
	// 其余消息转交给主 goroutine 断言。
	inbound := make(chan Outbound, 64)
	readErr := make(chan error, 1)
	go func() {
		for {
			out, err := readMsgAsync(ctx, browser)
			if err != nil {
				select {
				case readErr <- err:
				default:
				}
				close(inbound)
				return
			}
			if out.Type == MsgToolInvoke {
				raw, mErr := json.Marshal(map[string]any{
					"type":     "tool.result",
					"invokeId": out.InvokeID,
					"result": map[string]any{
						"ok":   true,
						"data": map[string]any{"orderId": "ord-42"},
					},
				})
				if mErr != nil {
					return
				}
				if err := browser.Write(ctx, websocket.MessageText, raw); err != nil {
					return
				}
				continue
			}
			select {
			case inbound <- out:
			case <-ctx.Done():
				return
			}
		}
	}()

	// 4) 用户发消息
	writeMsg(t, browser, map[string]any{"type": "chat.message", "text": "帮我下单"})

	// 5) 断言收到流式回复且内容含工具结果
	var fullText strings.Builder
	var done bool
	deadline := time.After(10 * time.Second)
	for !done {
		select {
		case <-deadline:
			t.Fatalf("never received chat.done; got %q", fullText.String())
		case err := <-readErr:
			t.Fatalf("read failed: %v", err)
		case out, ok := <-inbound:
			if !ok {
				t.Fatalf("connection closed before chat.done; got %q", fullText.String())
			}
			switch out.Type {
			case MsgChatDelta:
				fullText.WriteString(out.Text)
			case MsgChatDone:
				done = true
			case MsgChatError:
				t.Fatalf("chat error: %s", out.Message)
			}
		}
	}
	if !strings.Contains(fullText.String(), "ord-42") {
		t.Fatalf("reply must contain tool result: %q", fullText.String())
	}

	// 6) 历史应已写入
	sess, _ := srv.Hub().Session(ready.SessionID)
	if len(sess.History) != 2 {
		t.Fatalf("expected 2 history entries, got %+v", sess.History)
	}
	if sess.History[0].Role != "user" || sess.History[0].Content != "帮我下单" {
		t.Fatalf("unexpected history[0]: %+v", sess.History[0])
	}
	if !strings.Contains(sess.History[1].Content, "ord-42") {
		t.Fatalf("unexpected history[1]: %+v", sess.History[1])
	}
}
