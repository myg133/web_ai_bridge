package mcpproxy

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeEndpoint 是一个最小 MCP 端点。
type fakeEndpoint struct {
	tools     []map[string]any
	calls     []string
	failTools bool
}

func (f *fakeEndpoint) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		w.Header().Set("Content-Type", "application/json")

		switch req.Method {
		case "tools/list":
			if f.failTools {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{"tools": f.tools},
			})
		case "tools/call":
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params, &p)
			f.calls = append(f.calls, p.Name)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "ok:" + p.Name}},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{"protocolVersion": "2025-06-18"},
			})
		}
	})
}

// runOne 把一行请求喂给 Router，返回响应行。
func runOne(t *testing.T, r *Router, req map[string]any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(req)
	var out bytes.Buffer
	r.cfg.Stdout = &out
	if err := r.Run(bytes.NewReader(append(b, '\n'))); err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("decode response %q: %v", out.String(), err)
	}
	return resp
}

func newRouter(t *testing.T, routes []Route) *Router {
	t.Helper()
	return NewRouter(Config{
		Routes: routes,
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func serve(t *testing.T, f *fakeEndpoint) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	return srv
}

// TestListMergesFrameworkAndBackend 断言两份工具表被平铺到一处，后端加前缀。
func TestListMergesFrameworkAndBackend(t *testing.T) {
	fw := &fakeEndpoint{tools: []map[string]any{{"name": "read_page"}, {"name": "click"}}}
	be := &fakeEndpoint{tools: []map[string]any{{"name": "create_order"}}}
	fwSrv, beSrv := serve(t, fw), serve(t, be)

	r := newRouter(t, []Route{
		{Name: "framework", URL: fwSrv.URL},
		{Name: "erp", URL: beSrv.URL, Prefix: "erp"},
	})

	resp := runOne(t, r, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	result, _ := resp["result"].(map[string]any)
	tools, _ := result["tools"].([]any)

	names := make([]string, 0, len(tools))
	for _, item := range tools {
		if m, ok := item.(map[string]any); ok {
			if n, ok := m["name"].(string); ok {
				names = append(names, n)
			}
		}
	}

	// 框架工具保持原名，后端工具加前缀
	for _, want := range []string{"read_page", "click", "erp.create_order"} {
		if !contains(names, want) {
			t.Fatalf("tools = %v, want %q", names, want)
		}
	}
}

// TestCallRoutesToBackendWithStrippedName 断言 erp.x 被还原成 x 再发往后端。
func TestCallRoutesToBackendWithStrippedName(t *testing.T) {
	fw := &fakeEndpoint{tools: []map[string]any{{"name": "read_page"}}}
	be := &fakeEndpoint{tools: []map[string]any{{"name": "create_order"}}}
	fwSrv, beSrv := serve(t, fw), serve(t, be)

	r := newRouter(t, []Route{
		{Name: "framework", URL: fwSrv.URL},
		{Name: "erp", URL: beSrv.URL, Prefix: "erp"},
	})

	runOne(t, r, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "erp.create_order", "arguments": map[string]any{"sku": "A-1"}},
	})

	if len(be.calls) != 1 || be.calls[0] != "create_order" {
		t.Fatalf("backend calls = %v, want [create_order]", be.calls)
	}
	if len(fw.calls) != 0 {
		t.Fatalf("framework must not be called, got %v", fw.calls)
	}
}

// TestCallOnFrameworkToolNotRoutedToBackend 断言框架工具不会误路由到后端。
//
// 这是前缀匹配顺序的关键：先找带前缀的，再回退框架。
// 否则后端有个叫 click 的工具时，框架的 click 会被抢走。
func TestCallOnFrameworkToolNotRoutedToBackend(t *testing.T) {
	fw := &fakeEndpoint{tools: []map[string]any{{"name": "click"}}}
	be := &fakeEndpoint{tools: []map[string]any{{"name": "click"}}}
	fwSrv, beSrv := serve(t, fw), serve(t, be)

	r := newRouter(t, []Route{
		{Name: "framework", URL: fwSrv.URL},
		{Name: "erp", URL: beSrv.URL, Prefix: "erp"},
	})

	// 无前缀的 click 应走框架
	runOne(t, r, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "click"},
	})
	if len(fw.calls) != 1 {
		t.Fatalf("framework calls = %v, want 1", fw.calls)
	}
	if len(be.calls) != 0 {
		t.Fatalf("backend must not be called for unprefixed tool, got %v", be.calls)
	}

	// 带前缀的 erp.click 应走后端
	runOne(t, r, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "erp.click"},
	})
	if len(be.calls) != 1 {
		t.Fatalf("backend calls = %v, want 1 after erp.click", be.calls)
	}
}

// TestUnknownToolReturnsError 断言未知工具名明确报错（而非发给框架乱猜）。
func TestUnknownToolReturnsError(t *testing.T) {
	fw := &fakeEndpoint{tools: []map[string]any{{"name": "read_page"}}}
	fwSrv := serve(t, fw)
	r := newRouter(t, []Route{{Name: "framework", URL: fwSrv.URL}})

	resp := runOne(t, r, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "nope.do_thing"},
	})
	if resp["error"] == nil {
		t.Fatalf("expected error for unknown tool, got %v", resp)
	}
	if len(fw.calls) != 0 {
		t.Fatalf("framework must not be called, got %v", fw.calls)
	}
}

// TestBackendDownDoesNotHideFrameworkTools 断言后端挂掉时框架工具仍可见。
//
// 单个上游失败不能让 agent 失去整个工具表 —— 那是灾难性的降级。
func TestBackendDownDoesNotHideFrameworkTools(t *testing.T) {
	fw := &fakeEndpoint{tools: []map[string]any{{"name": "read_page"}}}
	be := &fakeEndpoint{failTools: true}
	fwSrv, beSrv := serve(t, fw), serve(t, be)

	r := newRouter(t, []Route{
		{Name: "framework", URL: fwSrv.URL},
		{Name: "erp", URL: beSrv.URL, Prefix: "erp", Timeout: 300 * time.Millisecond},
	})

	resp := runOne(t, r, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	result, _ := resp["result"].(map[string]any)
	tools, _ := result["tools"].([]any)

	names := []string{}
	for _, item := range tools {
		if m, ok := item.(map[string]any); ok {
			if n, ok := m["name"].(string); ok {
				names = append(names, n)
			}
		}
	}
	if !contains(names, "read_page") {
		t.Fatalf("framework tools must survive, got %v", names)
	}
	for _, n := range names {
		if strings.HasPrefix(n, "erp.") {
			t.Fatalf("no backend tools should appear, got %v", names)
		}
	}
}

// TestOtherMethodsGoToFramework 断言 initialize 等转发给框架。
func TestOtherMethodsGoToFramework(t *testing.T) {
	fw := &fakeEndpoint{tools: []map[string]any{}}
	fwSrv := serve(t, fw)
	r := newRouter(t, []Route{{Name: "framework", URL: fwSrv.URL}})

	resp := runOne(t, r, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	result, _ := resp["result"].(map[string]any)
	if result["protocolVersion"] == nil {
		t.Fatalf("initialize should be forwarded, got %v", resp)
	}
}

// TestNotificationHasNoResponse 断言无 id 的通知不产生响应行。
func TestNotificationHasNoResponse(t *testing.T) {
	fw := &fakeEndpoint{tools: []map[string]any{}}
	fwSrv := serve(t, fw)
	r := newRouter(t, []Route{{Name: "framework", URL: fwSrv.URL}})

	var out bytes.Buffer
	r.cfg.Stdout = &out
	line := []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
	if err := r.Run(bytes.NewReader(line)); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("notification must not produce a response, got %q", out.String())
	}
}

// TestParseErrorProducesError 断言坏 JSON 返回 parse error 而非崩溃。
func TestParseErrorProducesError(t *testing.T) {
	fw := &fakeEndpoint{tools: []map[string]any{}}
	fwSrv := serve(t, fw)
	r := newRouter(t, []Route{{Name: "framework", URL: fwSrv.URL}})

	var out bytes.Buffer
	r.cfg.Stdout = &out
	_ = r.Run(bytes.NewReader([]byte("{bad json\n")))

	var resp map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	errObj, _ := resp["error"].(map[string]any)
	if errObj == nil || errObj["code"] != float64(codeParseError) {
		t.Fatalf("want parse error, got %v", resp)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
