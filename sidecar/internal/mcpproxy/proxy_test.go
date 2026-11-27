package mcpproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeUpstream 是一个最小的 HTTP MCP server，记录收到的请求。
type fakeUpstream struct {
	mu       sync.Mutex
	requests []map[string]any
	tools    []map[string]any
}

func (f *fakeUpstream) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(body, &req)

		f.mu.Lock()
		f.requests = append(f.requests, req)
		tools := f.tools
		f.mu.Unlock()

		var result any
		switch req["method"] {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-06-18",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "framework", "version": "0.1.0"},
			}
		case "tools/list":
			result = map[string]any{"tools": tools}
		case "tools/call":
			params, _ := req["params"].(map[string]any)
			name, _ := params["name"].(string)
			result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": "called:" + name}},
			}
		default:
			result = map[string]any{}
		}

		resp := map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": result}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
}

func (f *fakeUpstream) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// runProxy 启动代理，返回写入端与读取端。
func runProxy(t *testing.T, upstreamURL string) (in io.WriteCloser, out *bufio.Scanner, stop func()) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	p := New(Config{UpstreamURL: upstreamURL, Stdout: outW})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_ = p.Run(inR)
		_ = outW.Close()
	}()

	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	return inW, sc, func() {
		_ = inW.Close()
		<-finished
	}
}

func send(t *testing.T, w io.Writer, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

func recv(t *testing.T, sc *bufio.Scanner) map[string]any {
	t.Helper()
	type result struct{ m map[string]any }
	ch := make(chan result, 1)
	go func() {
		if !sc.Scan() {
			ch <- result{}
			return
		}
		var m map[string]any
		_ = json.Unmarshal(sc.Bytes(), &m)
		ch <- result{m}
	}()
	select {
	case r := <-ch:
		if r.m == nil {
			t.Fatal("no response from proxy")
		}
		return r.m
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for proxy response")
		return nil
	}
}

func TestInitializeIsForwarded(t *testing.T) {
	up := &fakeUpstream{}
	ts := httptest.NewServer(up.handler())
	defer ts.Close()

	stdin, stdout, stop := runProxy(t, ts.URL)
	defer stop()

	send(t, stdin, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18"},
	})
	resp := recv(t, stdout)

	if resp["error"] != nil {
		t.Fatalf("unexpected error: %v", resp["error"])
	}
	r, _ := resp["result"].(map[string]any)
	if r["protocolVersion"] != "2025-06-18" {
		t.Fatalf("protocolVersion = %v", r["protocolVersion"])
	}
	if up.count() != 1 {
		t.Fatalf("upstream saw %d requests, want 1", up.count())
	}
}

func TestToolsListIsForwarded(t *testing.T) {
	up := &fakeUpstream{tools: []map[string]any{
		{"name": "order.submit", "description": "提交订单", "inputSchema": map[string]any{"type": "object"}},
		{"name": "read_page", "description": "读页面", "inputSchema": map[string]any{"type": "object"}},
	}}
	ts := httptest.NewServer(up.handler())
	defer ts.Close()

	stdin, stdout, stop := runProxy(t, ts.URL)
	defer stop()

	send(t, stdin, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	resp := recv(t, stdout)

	r, _ := resp["result"].(map[string]any)
	tools, _ := r["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %v", tools)
	}
	first, _ := tools[0].(map[string]any)
	if first["name"] != "order.submit" {
		t.Fatalf("unexpected tool: %v", first)
	}
}

func TestToolsCallForwardsArguments(t *testing.T) {
	up := &fakeUpstream{}
	ts := httptest.NewServer(up.handler())
	defer ts.Close()

	stdin, stdout, stop := runProxy(t, ts.URL)
	defer stop()

	send(t, stdin, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "order.submit", "arguments": map[string]any{"sku": "A-1"}},
	})
	resp := recv(t, stdout)

	r, _ := resp["result"].(map[string]any)
	content, _ := r["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("no content: %v", resp)
	}
	block, _ := content[0].(map[string]any)
	if block["text"] != "called:order.submit" {
		t.Fatalf("unexpected content: %v", block)
	}

	// 参数必须原样转发
	up.mu.Lock()
	last := up.requests[len(up.requests)-1]
	up.mu.Unlock()
	params, _ := last["params"].(map[string]any)
	args, _ := params["arguments"].(map[string]any)
	if args["sku"] != "A-1" {
		t.Fatalf("arguments not forwarded: %v", args)
	}
}

func TestUpstreamErrorBecomesRPCError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	defer ts.Close()

	stdin, stdout, stop := runProxy(t, ts.URL)
	defer stop()

	send(t, stdin, map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/list"})
	resp := recv(t, stdout)

	if resp["error"] == nil {
		t.Fatalf("expected rpc error for upstream failure: %v", resp)
	}
	errObj, _ := resp["error"].(map[string]any)
	msg, _ := errObj["message"].(string)
	if !strings.Contains(msg, "500") && !strings.Contains(msg, "upstream") {
		t.Fatalf("unexpected error message: %v", errObj)
	}
}

func TestInvalidJSONGetsParseError(t *testing.T) {
	up := &fakeUpstream{}
	ts := httptest.NewServer(up.handler())
	defer ts.Close()

	stdin, stdout, stop := runProxy(t, ts.URL)
	defer stop()

	if _, err := stdin.Write([]byte("not json\n")); err != nil {
		t.Fatal(err)
	}
	resp := recv(t, stdout)
	errObj, _ := resp["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("expected parse error, got %v", resp)
	}
	if code, _ := errObj["code"].(float64); int(code) != codeParseError {
		t.Fatalf("code = %v, want %d", errObj["code"], codeParseError)
	}
}

func TestNotificationGetsNoResponse(t *testing.T) {
	up := &fakeUpstream{}
	ts := httptest.NewServer(up.handler())
	defer ts.Close()

	stdin, stdout, stop := runProxy(t, ts.URL)
	defer stop()

	// 通知（无 id）后紧跟一个正常请求：若通知被当成请求等待响应，这里会超时
	send(t, stdin, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	send(t, stdin, map[string]any{"jsonrpc": "2.0", "id": 5, "method": "tools/list"})

	resp := recv(t, stdout)
	if id, _ := resp["id"].(float64); id != 5 {
		t.Fatalf("expected response to id=5, got %v", resp)
	}
}

func TestConcurrentRequests(t *testing.T) {
	up := &fakeUpstream{tools: []map[string]any{{"name": "t"}}}
	ts := httptest.NewServer(up.handler())
	defer ts.Close()

	stdin, stdout, stop := runProxy(t, ts.URL)
	defer stop()

	for i := 1; i <= 5; i++ {
		send(t, stdin, map[string]any{"jsonrpc": "2.0", "id": i, "method": "tools/list"})
	}
	seen := map[float64]bool{}
	for i := 0; i < 5; i++ {
		resp := recv(t, stdout)
		if id, ok := resp["id"].(float64); ok {
			seen[id] = true
		}
	}
	if len(seen) != 5 {
		t.Fatalf("expected 5 distinct responses, got %v", seen)
	}
}

func TestLargeLineIsNotTruncated(t *testing.T) {
	big := strings.Repeat("x", 200*1024)
	up := &fakeUpstream{tools: []map[string]any{
		{"name": "big", "description": big, "inputSchema": map[string]any{}},
	}}
	ts := httptest.NewServer(up.handler())
	defer ts.Close()

	stdin, stdout, stop := runProxy(t, ts.URL)
	defer stop()

	send(t, stdin, map[string]any{"jsonrpc": "2.0", "id": 6, "method": "tools/list"})
	resp := recv(t, stdout)
	r, _ := resp["result"].(map[string]any)
	tools, _ := r["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("large tool list lost: %v", resp)
	}
}

// TestListenNotificationsForwardsSSE 断言：上游推送的通知被转发到 stdout。
//
// 这是「切信任度后 agent 能拿到新工具」的关键链路 ——
// 不转发的话，agent 一直用旧的 tools/list 结果。
func TestListenNotificationsForwardsSSE(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)

	// 上游：GET 时返回一条 SSE 通知后保持连接
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
		fl.Flush()
		wg.Done()
		<-r.Context().Done()
	}))
	defer ts.Close()

	var buf safeBuffer
	p := New(Config{UpstreamURL: ts.URL, Stdout: &buf})

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go p.ListenNotifications(ctx)
	wg.Wait()
	// 给转发一点时间
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(buf.String(), "list_changed") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("notification not forwarded; got %q", buf.String())
}

// safeBuffer 是并发安全的 buffer。
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
