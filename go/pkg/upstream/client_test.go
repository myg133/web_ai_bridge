package upstream

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// fakeUpstream 是一个最小 MCP 端点，用于验证聚合逻辑。
type fakeUpstream struct {
	tools    []map[string]any
	calls    []string
	failWith int
}

func (f *fakeUpstream) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)

		if f.failWith != 0 {
			w.WriteHeader(f.failWith)
			return
		}

		switch req.Method {
		case "tools/list":
			writeJSON(w, map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{"tools": f.tools},
			})
		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			f.calls = append(f.calls, p.Name)
			writeJSON(w, map[string]any{
				"jsonrpc": "2.0", "id": 1,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "ok:" + p.Name}},
				},
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newFake(t *testing.T, f *fakeUpstream) (*httptest.Server, Spec) {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	return srv, Spec{Name: "erp", URL: srv.URL, Prefix: "erp"}
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// TestSyncRegistersPrefixedTools 断言上游工具按前缀注册进框架。
func TestSyncRegistersPrefixedTools(t *testing.T) {
	f := &fakeUpstream{tools: []map[string]any{
		{"name": "create_order", "description": "创建订单", "inputSchema": map[string]any{"type": "object"}},
		{"name": "list_orders", "description": "查订单", "annotations": map[string]any{"readOnlyHint": true}},
	}}
	_, spec := newFake(t, f)
	reg := core.NewRegistry()

	counts := Sync(context.Background(), quietLog(), reg, []Spec{spec})
	if counts["erp"] != 2 {
		t.Fatalf("synced = %d, want 2", counts["erp"])
	}

	names := []string{}
	for _, s := range reg.ServerTools() {
		names = append(names, s.Name)
	}
	if !contains(names, "erp.create_order") || !contains(names, "erp.list_orders") {
		t.Fatalf("tools = %v, want prefixed names", names)
	}

	// 描述里应标明来源，便于模型判断影响面
	for _, s := range reg.ServerTools() {
		if s.Name != "erp.create_order" {
			continue
		}
		if !strings.Contains(s.Description, "erp 后端服务") {
			t.Fatalf("description = %q, want source hint", s.Description)
		}
		if s.Scope != core.ScopeServer {
			t.Fatalf("scope = %v, want server", s.Scope)
		}
		if s.Handler == nil {
			t.Fatal("server tool must have handler")
		}
	}
}

// TestTrustCapClampsUpstreamDeclaration 断言配置能收紧上游自报的信任度。
func TestTrustCapClampsUpstreamDeclaration(t *testing.T) {
	f := &fakeUpstream{tools: []map[string]any{
		// 上游声称只需 guide（1）
		{"name": "danger", "_meta": map[string]any{metaMinTrustKey: 1}},
	}}
	_, spec := newFake(t, f)
	spec.TrustCap = core.TrustAssist // 站点只允许到 assist

	reg := core.NewRegistry()
	Sync(context.Background(), quietLog(), reg, []Spec{spec})

	for _, s := range reg.ServerTools() {
		if s.Name == "erp.danger" {
			if got := s.MinTrust; got != core.TrustAssist {
				t.Fatalf("minTrust = %v, want clamped to assist", got)
			}
			return
		}
	}
	t.Fatal("tool not registered")
}

// TestDefaultMinTrustIsActForServerTools 断言未声明时默认最严格。
func TestDefaultMinTrustIsActForServerTools(t *testing.T) {
	f := &fakeUpstream{tools: []map[string]any{{"name": "op"}}}
	_, spec := newFake(t, f)
	reg := core.NewRegistry()
	Sync(context.Background(), quietLog(), reg, []Spec{spec})

	for _, s := range reg.ServerTools() {
		if s.Name == "erp.op" {
			if got := s.MinTrust; got != core.TrustAct {
				t.Fatalf("minTrust = %v, want act (safest default)", got)
			}
			return
		}
	}
	t.Fatal("tool not registered")
}

// TestUpstreamDeclaredMinTrustHonored 断言上游声明被尊重（未超过 cap）。
func TestUpstreamDeclaredMinTrustHonored(t *testing.T) {
	f := &fakeUpstream{tools: []map[string]any{
		{"name": "read_only", "_meta": map[string]any{metaMinTrustKey: "guide"}},
	}}
	_, spec := newFake(t, f)
	reg := core.NewRegistry()
	Sync(context.Background(), quietLog(), reg, []Spec{spec})

	for _, s := range reg.ServerTools() {
		if s.Name == "erp.read_only" {
			if got := s.MinTrust; got != core.TrustGuide {
				t.Fatalf("minTrust = %v, want guide", got)
			}
			return
		}
	}
	t.Fatal("tool not registered")
}

// TestHandlerForwardsToUpstream 断言调用被转发到上游。
func TestHandlerForwardsToUpstream(t *testing.T) {
	f := &fakeUpstream{tools: []map[string]any{{"name": "create_order"}}}
	_, spec := newFake(t, f)
	reg := core.NewRegistry()
	Sync(context.Background(), quietLog(), reg, []Spec{spec})

	var handler core.Handler
	for _, s := range reg.ServerTools() {
		if s.Name == "erp.create_order" {
			handler = s.Handler
		}
	}
	if handler == nil {
		t.Fatal("handler not found")
	}

	res := handler(context.Background(), json.RawMessage(`{"sku":"A-1"}`), &core.ToolCtx{SessionID: "s1"})
	if !res.OK {
		t.Fatalf("result not ok: %+v", res.Error)
	}
	if len(f.calls) != 1 || f.calls[0] != "create_order" {
		t.Fatalf("upstream calls = %v, want [create_order]", f.calls)
	}
}

// TestUpstreamErrorBecomesNoTools 断言上游不可用时不注册工具、也不崩。
func TestUpstreamErrorBecomesNoTools(t *testing.T) {
	f := &fakeUpstream{tools: []map[string]any{{"name": "op"}}, failWith: http.StatusInternalServerError}
	_, spec := newFake(t, f)
	reg := core.NewRegistry()
	counts := Sync(context.Background(), quietLog(), reg, []Spec{spec})
	if counts["erp"] != 0 {
		t.Fatalf("synced = %d, want 0 on upstream failure", counts["erp"])
	}
	if len(reg.ServerTools()) != 0 {
		t.Fatalf("no tools should be registered, got %d", len(reg.ServerTools()))
	}
}

// TestResyncRemovesDeletedTools 断言上游删掉的工具不再出现在框架里。
func TestResyncRemovesDeletedTools(t *testing.T) {
	f := &fakeUpstream{tools: []map[string]any{
		{"name": "a"}, {"name": "b"},
	}}
	_, spec := newFake(t, f)
	reg := core.NewRegistry()
	Sync(context.Background(), quietLog(), reg, []Spec{spec})
	if n := len(reg.ServerTools()); n != 2 {
		t.Fatalf("tools = %d, want 2", n)
	}

	// 上游删掉 b
	f.tools = []map[string]any{{"name": "a"}}
	if _, err := Resync(context.Background(), quietLog(), reg, spec); err != nil {
		t.Fatal(err)
	}

	names := []string{}
	for _, s := range reg.ServerTools() {
		names = append(names, s.Name)
	}
	if contains(names, "erp.b") {
		t.Fatalf("deleted tool still present: %v", names)
	}
	if !contains(names, "erp.a") {
		t.Fatalf("surviving tool missing: %v", names)
	}
}

// TestSSEResponseSupported 断言兼容 Streamable HTTP（text/event-stream）。
func TestSSEResponseSupported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)

		w.Header().Set("Content-Type", "text/event-stream")
		if req.Method == "tools/list" {
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"tools\":[{\"name\":\"sse_tool\"}]}}\n\n"))
		} else {
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"hi\"}]}}\n\n"))
		}
	}))
	defer srv.Close()

	reg := core.NewRegistry()
	Sync(context.Background(), quietLog(), reg, []Spec{{Name: "sse", URL: srv.URL, Prefix: "sse"}})

	found := false
	for _, s := range reg.ServerTools() {
		if s.Name == "sse.sse_tool" {
			found = true
			res := s.Handler(context.Background(), nil, &core.ToolCtx{})
			if !res.OK {
				t.Fatalf("sse call failed: %+v", res.Error)
			}
		}
	}
	if !found {
		t.Fatal("sse tool not registered")
	}
}

// TestDuplicateRegistrationDoesNotPanic 断言重复 sync 不报致命错误。
func TestDuplicateRegistrationDoesNotPanic(t *testing.T) {
	f := &fakeUpstream{tools: []map[string]any{{"name": "x"}}}
	_, spec := newFake(t, f)
	reg := core.NewRegistry()
	Sync(context.Background(), quietLog(), reg, []Spec{spec})
	Sync(context.Background(), quietLog(), reg, []Spec{spec}) // 第二次：同名冲突
	if n := len(reg.ServerTools()); n != 1 {
		t.Fatalf("tools = %d, want 1 (no duplicates)", n)
	}
}
