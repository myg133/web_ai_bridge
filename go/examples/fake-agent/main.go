// Command fake-agent 演示一个最小 Agent 接入 AI-Bridge 的完整链路。
//
// 运行：
//
//	go run ./examples/fake-agent
//
// 输出应包含：
//
//	[browser] ready: pageId=p1 sessionId=<随机>
//	[agent] tools: [list_pages order.submit]
//	[browser] invoked order.submit
//	[agent] result: {"orderId":"ord-42"}
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/agent"
	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/server"
	"github.com/coder/websocket"
)

func main() {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.NewServer(log, server.Config{
		ChatHandler: &demoChatHandler{},
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	httpSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	defer httpSrv.Close()
	baseURL := "http://" + ln.Addr().String()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1) 模拟浏览器：连接并注册一个页面工具
	browser, _, err := websocket.Dial(ctx, "ws://"+ln.Addr().String()+"/ws", nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dial:", err)
		os.Exit(1)
	}
	defer browser.Close(websocket.StatusNormalClosure, "")

	writeJSON(ctx, browser, map[string]any{
		"type": "page.hello", "clientId": "demo", "userToken": "demo-user",
		"page": map[string]any{
			"origin": "https://demo.acme.com",
			"title":  "订单详情",
			"route":  "/orders/1",
		},
	})

	ready := readJSON(ctx, browser)
	sessionID, _ := ready["sessionId"].(string)
	fmt.Printf("[browser] ready: pageId=%v sessionId=%v\n", ready["pageId"], sessionID)

	writeJSON(ctx, browser, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{
				"name":        "order.submit",
				"description": "提交订单。仅当用户明确要求下单时调用。",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"sku": map[string]any{"type": "string"}},
					"required":   []string{"sku"},
				},
			},
		},
	})
	time.Sleep(50 * time.Millisecond)

	// 2) 模拟 Agent：经 MCP 发现工具
	cli := agent.NewClient(baseURL, sessionID)
	if err := cli.Initialize(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "initialize:", err)
		os.Exit(1)
	}
	tools, err := cli.ListTools(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "list tools:", err)
		os.Exit(1)
	}

	names := make([]string, 0, len(tools))
	target := ""
	for _, t := range tools {
		names = append(names, t.Name)
		if t.Name == "order.submit" || strings.HasPrefix(t.Name, "order.submit@") {
			target = t.Name
		}
	}
	fmt.Printf("[agent] tools: %v\n", names)
	if target == "" {
		fmt.Fprintln(os.Stderr, "order.submit not exposed")
		os.Exit(1)
	}

	// 3) Agent 调用工具；浏览器侧收到调用后执行并回传结果
	go func() {
		for {
			msg, err := readJSONErr(ctx, browser)
			if err != nil {
				return
			}
			if msg["type"] != "tool.invoke" {
				continue
			}
			name, _ := msg["name"].(string)
			fmt.Printf("[browser] invoked %s\n", name)
			writeJSON(ctx, browser, map[string]any{
				"type":     "tool.result",
				"invokeId": msg["invokeId"],
				"result": map[string]any{
					"ok":   true,
					"data": map[string]any{"orderId": "ord-42"},
				},
			})
		}
	}()

	res, err := cli.CallTool(ctx, target, map[string]any{"sku": "A-1"})
	if err != nil {
		fmt.Fprintln(os.Stderr, "call:", err)
		os.Exit(1)
	}
	fmt.Printf("[agent] result: %s\n", res.Text())
}

func writeJSON(ctx context.Context, c *websocket.Conn, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		panic(err)
	}
}

func readJSON(ctx context.Context, c *websocket.Conn) map[string]any {
	out, err := readJSONErr(ctx, c)
	if err != nil {
		panic(err)
	}
	return out
}

func readJSONErr(ctx context.Context, c *websocket.Conn) (map[string]any, error) {
	_, raw, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// demoChatHandler 是一个脚本化的「假 Agent」：
// 它不调 LLM，而是把用户输入原样回显，并报告当前页面状态。
// 真实系统里这里换成你的 LLM loop（经 MCP 调读册工具）。
type demoChatHandler struct{}

func (d *demoChatHandler) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	ch := make(chan core.ChatEvent, 4)
	go func() {
		defer close(ch)
		reply := "（demo）收到：" + turn.Text
		if len(turn.Pages) > 0 {
			reply += fmt.Sprintf("；当前有 %d 个页面可操作", len(turn.Pages))
		}
		select {
		case ch <- core.ChatEvent{Type: core.ChatEventDelta, Text: reply}:
		case <-ctx.Done():
			return
		}
		select {
		case ch <- core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndTurn}:
		case <-ctx.Done():
		}
	}()
	return ch, nil
}
