package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientInitializeAndListTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), "initialize"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`))
		case strings.Contains(string(body), "tools/list"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"a.b","description":"d"}]}}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "s1")
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	tools, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "a.b" {
		t.Fatalf("unexpected tools: %+v", tools)
	}
}

func TestClientSurfacesRPCError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"nope"}}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "s1")
	if err := c.Initialize(context.Background()); err == nil {
		t.Fatal("expected rpc error")
	}
}

func TestCallResultText(t *testing.T) {
	r := CallResult{Content: []Content{{Type: "text", Text: "a"}, {Type: "text", Text: "b"}}}
	if r.Text() != "a\nb" {
		t.Fatalf("unexpected text %q", r.Text())
	}
}

func TestBridgeCallToolDecodesJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"orderId\":\"ord-1\"}"}]}}`))
	}))
	defer srv.Close()

	b := NewBridge(NewClient(srv.URL, "s1"))
	data, raw, err := b.CallTool(context.Background(), "order.submit", nil)
	if err != nil {
		t.Fatal(err)
	}
	if raw.IsError {
		t.Fatal("unexpected isError")
	}
	m, ok := data.(map[string]any)
	if !ok || m["orderId"] != "ord-1" {
		t.Fatalf("unexpected data: %+v", data)
	}
}

func TestBridgeCallToolErrorResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"isError":true,"content":[{"type":"text","text":"{\"code\":\"TIMEOUT\"}"}]}}`))
	}))
	defer srv.Close()

	b := NewBridge(NewClient(srv.URL, "s1"))
	data, raw, err := b.CallTool(context.Background(), "x.y", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !raw.IsError {
		t.Fatal("expected isError")
	}
	if data != nil {
		t.Fatalf("data must be nil on tool error, got %+v", data)
	}
}
