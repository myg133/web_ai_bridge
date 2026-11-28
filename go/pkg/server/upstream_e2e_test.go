package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/upstream"
)

// fakeBackend 模拟后端业务系统的 MCP 端点。
func fakeBackend(t *testing.T, calls *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")

		switch req.Method {
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{"tools": []map[string]any{
					{"name": "create_order", "description": "创建订单",
						"inputSchema": map[string]any{"type": "object"},
						"_meta":       map[string]any{"aiBridge/minTrust": "act"}},
				}},
			})
		case "tools/call":
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(req.Params, &p)
			*calls = append(*calls, p.Name)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "created"}},
				},
			})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// mcpListTools 调框架的 tools/list。
func mcpListTools(t *testing.T, base, sessionID string) []string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	resp, err := http.Post(base+"/mcp/"+sessionID, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var parsed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(parsed.Result.Tools))
	for _, tl := range parsed.Result.Tools {
		names = append(names, tl.Name)
	}
	return names
}

// mcpCallTool 调框架的 tools/call。
func mcpCallTool(t *testing.T, base, sessionID, name string) map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": map[string]any{"sku": "A-1"}},
	})
	resp, err := http.Post(base+"/mcp/"+sessionID, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out
}

// createSession 建一个 WS 会话并返回 sessionID。
func createSession(t *testing.T, srv *httptest.Server, trust string) string {
	t.Helper()
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c-" + trust, "userId": "u1",
		"trustLevel": trust,
		"page":       map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	t.Cleanup(func() { _ = c.Close(1000, "") })
	return ready.SessionID
}

// TestUpstreamToolsVisibleViaFramework 断言后端工具出现在框架的 tools/list 里（带前缀）。
func TestUpstreamToolsVisibleViaFramework(t *testing.T) {
	var calls []string
	backend := fakeBackend(t, &calls)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{
		UpstreamMCP: []upstream.Spec{
			{Name: "erp", URL: backend.URL, Prefix: "erp"},
		},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	sid := createSession(t, ts, "act")
	names := mcpListTools(t, ts.URL, sid)

	if !containsStr(names, "erp.create_order") {
		t.Fatalf("tools = %v, want erp.create_order (prefixed backend tool)", names)
	}
}

// TestUpstreamToolBlockedByTrust 断言信任度不足时后端工具不可见、也调不动。
//
// 这是整个设计的关键：后端工具必须和页面工具受同一个门禁约束，
// 否则 agent 直连后端就能绕过用户授权。
func TestUpstreamToolBlockedByTrust(t *testing.T) {
	var calls []string
	backend := fakeBackend(t, &calls)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{
		UpstreamMCP: []upstream.Spec{
			{Name: "erp", URL: backend.URL, Prefix: "erp", DefaultMinTrust: core.TrustAct},
		},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// guide 档：工具应当不可见
	sid := createSession(t, ts, "guide")
	names := mcpListTools(t, ts.URL, sid)
	if containsStr(names, "erp.create_order") {
		t.Fatalf("act-level backend tool must be hidden at guide: %v", names)
	}

	// 即使强行调用也必须被拒
	out := mcpCallTool(t, ts.URL, sid, "erp.create_order")
	if res, ok := out["result"].(map[string]any); ok {
		if isErr, _ := res["isError"].(bool); !isErr {
			t.Fatalf("direct call should be rejected at guide, got %v", res)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("backend must NOT be called at guide, calls = %v", calls)
	}
}

// TestUpstreamToolCallableAtAct 断言 act 档能真正调到后端。
func TestUpstreamToolCallableAtAct(t *testing.T) {
	var calls []string
	backend := fakeBackend(t, &calls)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{
		UpstreamMCP: []upstream.Spec{
			{Name: "erp", URL: backend.URL, Prefix: "erp"},
		},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	sid := createSession(t, ts, "act")
	out := mcpCallTool(t, ts.URL, sid, "erp.create_order")
	if len(calls) != 1 || calls[0] != "create_order" {
		t.Fatalf("backend calls = %v, want [create_order] (out=%v)", calls, out)
	}
}

// TestUpstreamUnavailableDoesNotBreakServer 断言后端挂了框架仍可用。
func TestUpstreamUnavailableDoesNotBreakServer(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{
		UpstreamMCP: []upstream.Spec{
			{Name: "dead", URL: "http://127.0.0.1:1", Prefix: "dead",
				Timeout: 300 * time.Millisecond},
		},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 框架自身功能不受影响：list_pages 总是存在（read_page 需页面注册工具）
	sid := createSession(t, ts, "act")
	names := mcpListTools(t, ts.URL, sid)
	if !containsStr(names, "list_pages") {
		t.Fatalf("framework tool list_pages should still work, got %v", names)
	}
	for _, n := range names {
		if n == "dead.anything" {
			t.Fatalf("no tools should come from dead upstream")
		}
	}
}

func containsStr(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
