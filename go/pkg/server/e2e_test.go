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

// TestEndToEndAgentCallsBrowserTool 是 M1 的验收测试：
// Agent 经 MCP 发现并调用一个注册在浏览器里的工具，浏览器执行后结果回传给 Agent。
func TestEndToEndAgentCallsBrowserTool(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1) 浏览器连接并注册页面工具
	browser, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:]+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, browser, map[string]any{
		"type": "page.hello", "clientId": "browser-1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com", "title": "订单详情", "route": "/orders/1"},
	})
	ready := readMsg(t, browser)
	if ready.Type != MsgPageReady {
		t.Fatalf("unexpected type %q", ready.Type)
	}

	writeMsg(t, browser, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{"name": "order.submit", "description": "提交订单", "inputSchema": map[string]any{"type": "object"}},
		},
	})
	waitForTool(t, srv.Hub(), ready.SessionID, "order.submit")

	// 2) Agent 经 MCP 发现工具
	cli := agent.NewClient(ts.URL, ready.SessionID)
	if err := cli.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	tools, err := cli.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var toolName string
	for _, tool := range tools {
		if tool.Name == "order.submit" || strings.HasPrefix(tool.Name, "order.submit@") {
			toolName = tool.Name
		}
	}
	if toolName == "" {
		t.Fatalf("order.submit not exposed: %+v", tools)
	}

	// 3) Agent 调用工具 —— 浏览器侧收到 tool.invoke
	type invokeInfo struct {
		invokeID string
		name     string
	}
	invokes := make(chan invokeInfo, 1)
	readErr := make(chan error, 1)
	go func() {
		for {
			out, err := readMsgAsync(ctx, browser)
			if err != nil {
				readErr <- err
				return
			}
			if out.Type == MsgToolInvoke {
				invokes <- invokeInfo{invokeID: out.InvokeID, name: out.Name}
				return
			}
		}
	}()

	callDone := make(chan agent.CallResult, 1)
	callErr := make(chan error, 1)
	go func() {
		res, err := cli.CallTool(ctx, toolName, map[string]any{"sku": "A-1"})
		if err != nil {
			callErr <- err
			return
		}
		callDone <- res
	}()

	// 4) 浏览器执行并回传结果
	select {
	case inv := <-invokes:
		if inv.name != "order.submit" {
			t.Fatalf("unexpected invoked tool %q", inv.name)
		}
		writeMsg(t, browser, map[string]any{
			"type":     "tool.result",
			"invokeId": inv.invokeID,
			"result": map[string]any{
				"ok":   true,
				"data": map[string]any{"orderId": "ord-42"},
			},
		})
	case err := <-readErr:
		t.Fatalf("browser read failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("browser did not receive tool.invoke")
	}

	select {
	case res := <-callDone:
		if res.IsError {
			t.Fatalf("unexpected error result: %+v", res)
		}
		if !strings.Contains(res.Text(), "ord-42") {
			t.Fatalf("unexpected result text: %q", res.Text())
		}
	case err := <-callErr:
		t.Fatalf("call failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not receive tool result")
	}
}

// TestEndToEndToolErrorBecomesIsError 验证浏览器返回的业务失败被映射为 MCP isError。
func TestEndToEndToolErrorBecomesIsError(t *testing.T) {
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
	defer browser.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, browser, map[string]any{
		"type": "page.hello", "clientId": "b1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, browser)
	writeMsg(t, browser, map[string]any{
		"type":  "tool.register",
		"tools": []map[string]any{{"name": "x.y", "description": "d", "inputSchema": map[string]any{"type": "object"}}},
	})
	waitForTool(t, srv.Hub(), ready.SessionID, "x.y")

	cli := agent.NewClient(ts.URL, ready.SessionID)
	if err := cli.Initialize(ctx); err != nil {
		t.Fatal(err)
	}

	go func() {
		for {
			out, err := readMsgAsync(ctx, browser)
			if err != nil {
				return
			}
			if out.Type == MsgToolInvoke {
				writeMsg(t, browser, map[string]any{
					"type":     "tool.result",
					"invokeId": out.InvokeID,
					"result": map[string]any{
						"ok":    false,
						"error": map[string]any{"code": "TOOL_ERROR", "message": "boom", "retriable": false},
					},
				})
				return
			}
		}
	}()

	res, err := cli.CallTool(ctx, "x.y", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("expected isError: %+v", res)
	}
	if !strings.Contains(res.Text(), "TOOL_ERROR") {
		t.Fatalf("unexpected text: %q", res.Text())
	}
}

// TestEndToEndServerToolViaMCP 验证服务端工具也能经 MCP 调用。
func TestEndToEndServerToolViaMCP(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := srv.Registry().RegisterServerTool(serverToolForTest()); err != nil {
		t.Fatal(err)
	}

	browser, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:]+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close(websocket.StatusNormalClosure, "")
	writeMsg(t, browser, map[string]any{
		"type": "page.hello", "clientId": "b1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, browser)

	cli := agent.NewClient(ts.URL, ready.SessionID)
	if err := cli.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := cli.CallTool(ctx, "order.query", map[string]any{"id": "ord-1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res)
	}
	if !strings.Contains(res.Text(), "ord-1") {
		t.Fatalf("unexpected text: %q", res.Text())
	}
}

func serverToolForTest() *core.ToolSpec {
	return &core.ToolSpec{
		Name:        "order.query",
		Description: "按订单号查询订单",
		// 只读查询：guide 信任度即可调用（否则默认 assist 会拦住）
		Annotations: &core.Annotations{ReadOnlyHint: true},
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"id": map[string]any{"type": "string"}},
			"required":   []string{"id"},
		},
		Handler: func(ctx context.Context, args json.RawMessage, tc *core.ToolCtx) core.ToolResult {
			var in struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(args, &in)
			return core.OKResult(map[string]any{"id": in.ID, "status": "paid"})
		},
	}
}
