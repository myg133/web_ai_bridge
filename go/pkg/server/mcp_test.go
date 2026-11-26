package server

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

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

func newTestMCP(t *testing.T) (*httptest.Server, *Hub) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	mcp := NewMCPHandler(hub)
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(log, hub))
	mux.Handle("/mcp/", mcp)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, hub
}

func rpcCall(t *testing.T, srv *httptest.Server, sessionID string, req map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL+"/mcp/"+sessionID, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("bad response %s: %v", raw, err)
	}
	return out
}

// sessionWithToolViaWS 建立一条浏览器连接，在本页面注册一个工具，返回所属会话 ID。
func sessionWithToolViaWS(t *testing.T, srv *httptest.Server, clientID, userToken string, tool map[string]any) string {
	t.Helper()
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": clientID, "userToken": userToken,
		"page": map[string]any{"origin": "https://acme.com", "title": "订单"},
	})
	out := readMsg(t, c)
	writeMsg(t, c, map[string]any{"type": "tool.register", "tools": []map[string]any{tool}})
	return out.SessionID
}

// waitForTool 轮询直到链表里出现指定工具。
func waitForTool(t *testing.T, hub *Hub, sessionID, toolName string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sess, ok := hub.Session(sessionID); ok {
			for _, et := range hub.Catalog().Expose(sess) {
				if et.ToolName == toolName {
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("tool %q never appeared in session %s", toolName, sessionID)
}

// sessionOnlyViaWS 建立一条浏览器连接但不注册工具，返回所属会话 ID。
func sessionOnlyViaWS(t *testing.T, srv *httptest.Server, clientID, userToken string) string {
	t.Helper()
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": clientID, "userToken": userToken,
		"page": map[string]any{"origin": "https://acme.com", "title": "订单"},
	})
	out := readMsg(t, c)
	return out.SessionID
}

func TestMCPInitialize(t *testing.T) {
	srv, _ := newTestMCP(t)
	sessionID := sessionOnlyViaWS(t, srv, "c1", "u1")
	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	res, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("unexpected response: %+v", out)
	}
	if res["protocolVersion"] != MCPProtocolVersion {
		t.Fatalf("unexpected protocol version %v", res["protocolVersion"])
	}
	if _, isErr := out["error"]; isErr {
		t.Fatalf("unexpected error: %+v", out["error"])
	}
}

func TestMCPToolsListIncludesPageTools(t *testing.T) {
	srv, hub := newTestMCP(t)
	sessionID := sessionWithToolViaWS(t, srv, "c1", "u1", map[string]any{
		"name": "order.submit", "description": "提交订单",
		"inputSchema": map[string]any{"type": "object"},
	})
	waitForTool(t, hub, sessionID, "order.submit")

	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list",
	})
	res := out["result"].(map[string]any)
	tools := res["tools"].([]any)
	names := map[string]bool{}
	for _, x := range tools {
		names[x.(map[string]any)["name"].(string)] = true
	}
	if !names["order.submit"] {
		t.Fatalf("page tool missing: %+v", names)
	}
	if !names[listPagesToolName] {
		t.Fatalf("list_pages missing: %+v", names)
	}
}

func TestMCPToolsCallUnknownSession(t *testing.T) {
	srv, _ := newTestMCP(t)
	out := rpcCall(t, srv, "nope", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/list",
	})
	if _, ok := out["error"]; !ok {
		t.Fatalf("expected error: %+v", out)
	}
}

func TestMCPUnknownMethod(t *testing.T) {
	srv, _ := newTestMCP(t)
	sessionID := sessionOnlyViaWS(t, srv, "c1", "u1")
	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "no/such",
	})
	errObj, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected error: %+v", out)
	}
	if int(errObj["code"].(float64)) != rpcMethodNotFound {
		t.Fatalf("unexpected code: %+v", errObj)
	}
}

func TestMCPToolsCallInvalidParams(t *testing.T) {
	srv, _ := newTestMCP(t)
	sessionID := sessionOnlyViaWS(t, srv, "c1", "u1")
	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{},
	})
	if _, ok := out["error"]; !ok {
		t.Fatalf("expected error: %+v", out)
	}
}

func TestMCPListPages(t *testing.T) {
	srv, hub := newTestMCP(t)
	sessionID := sessionWithToolViaWS(t, srv, "c1", "u1", map[string]any{
		"name": "x.y", "description": "d", "inputSchema": map[string]any{},
	})
	waitForTool(t, hub, sessionID, "x.y")

	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "tools/call",
		"params": map[string]any{"name": "list_pages"},
	})
	res, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("unexpected response: %+v", out)
	}
	content := res["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "\"p1\"") || !strings.Contains(text, "x.y") {
		t.Fatalf("unexpected list_pages payload: %s", text)
	}
}

func TestToMCPResultMapping(t *testing.T) {
	ok := toMCPResult(core.OKResult(map[string]any{"v": 1}))
	if ok.IsError || len(ok.Content) != 1 || ok.Content[0].Text != `{"v":1}` {
		t.Fatalf("unexpected ok mapping: %+v", ok)
	}
	bad := toMCPResult(core.Fail(core.ErrTimeout, "boom", true))
	if !bad.IsError || !strings.Contains(bad.Content[0].Text, "TIMEOUT") {
		t.Fatalf("unexpected error mapping: %+v", bad)
	}
}
