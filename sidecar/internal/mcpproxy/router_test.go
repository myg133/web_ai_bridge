package mcpproxy

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// fakeFramework 是框架的 MCP 端点。
type fakeFramework struct {
	tools []map[string]any
	calls []string
	body  []byte
}

func (f *fakeFramework) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.body = b
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(b, &req)
		w.Header().Set("Content-Type", "application/json")

		switch req.Method {
		case "tools/list":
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
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": "ok"}}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1, "result": map[string]any{"protocolVersion": "2025-06-18"},
			})
		}
	})
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func serve(t *testing.T, f *fakeFramework) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	return srv
}

func runOne(t *testing.T, r *Router, req map[string]any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(req)
	var out bytes.Buffer
	r.cfg.Stdout = &out
	if err := r.Run(bytes.NewReader(append(b, '\n'))); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return nil
	}
	var resp map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	return resp
}

// TestToolsListPassesThroughUntouched 断言 sidecar **不做工具表合并**。
//
// 这是本次修复的核心不变式。曾经让 sidecar 自己拉各上游 tools/list 再合并，
// 结果 guide 档能调 act 级后端工具 —— 因为 sidecar 不知道会话信任度，
// 拉的是上游全量表。工具表必须由框架唯一出。
func TestToolsListPassesThroughUntouched(t *testing.T) {
	fw := &fakeFramework{tools: []map[string]any{
		{"name": "erp.list_orders"}, // 框架已加前缀并过滤过
		{"name": "read_page"},
	}}
	srv := serve(t, fw)

	r := NewRouter(Config{UpstreamURL: srv.URL}, quietLog())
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

	// 框架给什么就返回什么：不合并、不改名
	if len(names) != 2 {
		t.Fatalf("tools = %v, want exactly what framework returned", names)
	}
	for _, want := range []string{"erp.list_orders", "read_page"} {
		if !contains(names, want) {
			t.Fatalf("tools = %v, want %q", names, want)
		}
	}
}

// TestToolsCallForwardsNameUnchanged 断言工具名原样转发（不改写前缀）。
func TestToolsCallForwardsNameUnchanged(t *testing.T) {
	fw := &fakeFramework{}
	srv := serve(t, fw)

	r := NewRouter(Config{UpstreamURL: srv.URL}, quietLog())
	runOne(t, r, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "erp.create_order", "arguments": map[string]any{"sku": "A-1"}},
	})

	if len(fw.calls) != 1 || fw.calls[0] != "erp.create_order" {
		t.Fatalf("framework calls = %v, want [erp.create_order] (name must not be rewritten)", fw.calls)
	}
	// 参数必须完整保留
	if !bytes.Contains(fw.body, []byte("A-1")) {
		t.Fatalf("arguments lost in transit: %s", fw.body)
	}
}

// TestOtherMethodsForwarded 断言 initialize 等转发给框架。
func TestOtherMethodsForwarded(t *testing.T) {
	fw := &fakeFramework{}
	srv := serve(t, fw)
	r := NewRouter(Config{UpstreamURL: srv.URL}, quietLog())

	resp := runOne(t, r, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	result, _ := resp["result"].(map[string]any)
	if result["protocolVersion"] == nil {
		t.Fatalf("initialize should be forwarded, got %v", resp)
	}
}

// TestNotificationHasNoResponse 断言无 id 的通知不产生响应行。
func TestNotificationHasNoResponse(t *testing.T) {
	fw := &fakeFramework{}
	srv := serve(t, fw)
	r := NewRouter(Config{UpstreamURL: srv.URL}, quietLog())

	var out bytes.Buffer
	r.cfg.Stdout = &out
	_ = r.Run(bytes.NewReader([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")))
	if out.Len() != 0 {
		t.Fatalf("notification must not produce a response, got %q", out.String())
	}
}

// TestParseErrorProducesError 断言坏 JSON 返回 parse error 而非崩溃。
func TestParseErrorProducesError(t *testing.T) {
	fw := &fakeFramework{}
	srv := serve(t, fw)
	r := NewRouter(Config{UpstreamURL: srv.URL}, quietLog())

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

// TestUpstreamDownReturnsError 断言框架不可达时返回 JSON-RPC error（不崩）。
func TestUpstreamDownReturnsError(t *testing.T) {
	r := NewRouter(Config{UpstreamURL: "http://127.0.0.1:1"}, quietLog())

	resp := runOne(t, r, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if resp["error"] == nil {
		t.Fatalf("want error when upstream is down, got %v", resp)
	}
}

// TestRoutesFallbackWhenNoUpstreamURL 断言配置多路由但没有 --upstream 时仍能工作。
func TestRoutesFallbackWhenNoUpstreamURL(t *testing.T) {
	fw := &fakeFramework{tools: []map[string]any{{"name": "read_page"}}}
	srv := serve(t, fw)

	r := NewRouter(Config{Routes: []Route{{Name: "fw", URL: srv.URL}}}, quietLog())
	resp := runOne(t, r, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if resp["result"] == nil {
		t.Fatalf("routes fallback failed: %v", resp)
	}
}

// TestTimeoutRespected 断言上游卡住时不无限等待。
func TestTimeoutRespected(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
	}))
	defer slow.Close()

	r := NewRouter(Config{
		Routes: []Route{{Name: "slow", URL: slow.URL, Timeout: 200 * time.Millisecond}},
	}, quietLog())

	start := time.Now()
	resp := runOne(t, r, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	elapsed := time.Since(start)

	if elapsed > time.Second {
		t.Fatalf("timeout not respected: took %v", elapsed)
	}
	if resp["error"] == nil {
		t.Fatalf("want timeout error, got %v", resp)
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
