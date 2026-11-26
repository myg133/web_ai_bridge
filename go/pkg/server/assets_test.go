package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// websocketDialWithOrigin 带 Origin 头建立 WS 连接。
func websocketDialWithOrigin(t *testing.T, url, origin string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{origin}},
	})
}

func newAssetServer(t *testing.T, assets Assets) *httptest.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{Assets: assets})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func TestEmbedJSServedWhenConfigured(t *testing.T) {
	ts := newAssetServer(t, Assets{EmbedJS: []byte("console.log('embed')")})
	resp, body := get(t, ts.URL+"/embed.js")

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("content-type = %q", ct)
	}
	if body != "console.log('embed')" {
		t.Fatalf("body = %q", body)
	}
}

func TestEmbedJSAllowsCrossOrigin(t *testing.T) {
	ts := newAssetServer(t, Assets{EmbedJS: []byte("x")})
	resp, _ := get(t, ts.URL+"/embed.js")
	// embed.js 的本意就是被任意宿主站点引用，必须允许跨域
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
	}
}

func TestHostBridgeJSServed(t *testing.T) {
	ts := newAssetServer(t, Assets{HostBridgeJS: []byte("bridge")})
	resp, body := get(t, ts.URL+"/host-bridge.js")
	if resp.StatusCode != http.StatusOK || body != "bridge" {
		t.Fatalf("status=%d body=%q", resp.StatusCode, body)
	}
}

func TestWidgetPageServed(t *testing.T) {
	ts := newAssetServer(t, Assets{EmbedJS: []byte("x")})
	resp, body := get(t, ts.URL+"/widget")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("content-type = %q", ct)
	}
	if !strings.Contains(body, "/embed.js") {
		t.Fatalf("widget page must load embed.js, got %q", body)
	}
	if !strings.Contains(body, "data-auto-mount") {
		t.Fatalf("widget page must auto-mount, got %q", body)
	}
}

func TestEmbedJSMissingReturns404Not200(t *testing.T) {
	// 未注入资源时必须是 404 —— 空 200 会让接入方误以为端点可用
	ts := newAssetServer(t, Assets{})
	resp, body := get(t, ts.URL+"/embed.js")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if !strings.Contains(body, "not configured") {
		t.Fatalf("404 body should explain why, got %q", body)
	}
}

func TestExistingEndpointsStillWorkWithAssets(t *testing.T) {
	ts := newAssetServer(t, Assets{EmbedJS: []byte("x")})
	resp, body := get(t, ts.URL+"/healthz")
	if resp.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("healthz broken: %d %q", resp.StatusCode, body)
	}
}
