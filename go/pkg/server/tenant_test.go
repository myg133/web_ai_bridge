package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// newTenantServer 建一个带租户标识的测试服务。
func newTenantServer(t *testing.T, tenantID string) (*httptest.Server, *Hub) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	hub.SetTenantID(tenantID)
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(log, hub))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, hub
}

// TestTenantIDEnabledCreatesSession 断言启用租户后会话带上 TenantID。
func TestTenantIDEnabledCreatesSession(t *testing.T) {
	srv, hub := newTenantServer(t, "qingchuan")

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	defer func() { _ = c.Close(1000, "") }()

	sess, ok := hub.Session(ready.SessionID)
	if !ok {
		t.Fatal("session not found")
	}
	if sess.TenantID != "qingchuan" {
		t.Fatalf("TenantID = %q, want qingchuan", sess.TenantID)
	}
}

// TestTenantDisabledKeepsLegacyKey 断言未启用租户时行为与引入前一致。
//
// 这是向后兼容的硬要求：不接平台的独立部署不能被租户逻辑影响。
func TestTenantDisabledKeepsLegacyKey(t *testing.T) {
	srv, hub := newTenantServer(t, "") // 空串 = 未启用

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	defer func() { _ = c.Close(1000, "") }()

	sess, _ := hub.Session(ready.SessionID)
	if sess.TenantID != "" {
		t.Fatalf("TenantID should be empty in standalone mode, got %q", sess.TenantID)
	}

	// active 映射用旧键 siteID|userID
	hub.mu.RLock()
	_, legacyOK := hub.active["acme.com|u1"]
	hub.mu.RUnlock()
	if !legacyOK {
		t.Fatal("legacy session key siteID|userID must still be used when tenant is disabled")
	}
}

// TestSessionKeyIncludesTenantWhenEnabled 断言启用后键带租户前缀。
func TestSessionKeyIncludesTenantWhenEnabled(t *testing.T) {
	_, hub := newTenantServer(t, "qingchuan")

	got := hub.sessionKey("acme.com", "u1")
	want := "qingchuan|acme.com|u1"
	if got != want {
		t.Fatalf("sessionKey = %q, want %q", got, want)
	}
}

// TestSessionKeyLegacyWhenDisabled 断言未启用时键不带前缀。
func TestSessionKeyLegacyWhenDisabled(t *testing.T) {
	_, hub := newTenantServer(t, "")
	if got := hub.sessionKey("acme.com", "u1"); got != "acme.com|u1" {
		t.Fatalf("sessionKey = %q, want legacy form", got)
	}
}

// TestSameSiteUserDifferentTenantsDoNotShareSession 断言跨租户不串会话。
//
// 这是租户隔离的核心不变式：同一个 siteId + userId 在两个租户下
// 必须是两个独立会话，否则 A 租户的登录态会被 B 租户复用。
//
// 用两个独立 Hub（模拟两个租户的实例）验证键构造的差异 ——
// 单实例服务多租户时也依赖同一套键规则。
func TestSameSiteUserDifferentTenantsDoNotShareSession(t *testing.T) {
	_, hubA := newTenantServer(t, "tenant-a")
	_, hubB := newTenantServer(t, "tenant-b")

	keyA := hubA.sessionKey("acme.com", "u1")
	keyB := hubB.sessionKey("acme.com", "u1")

	if keyA == keyB {
		t.Fatalf("session keys must differ across tenants: %q == %q", keyA, keyB)
	}
	if keyA != "tenant-a|acme.com|u1" || keyB != "tenant-b|acme.com|u1" {
		t.Fatalf("unexpected keys: %q / %q", keyA, keyB)
	}
}

// TestSetTenantIDAfterSessionsIsNotRetroactive 断言设置租户不回溯已有会话。
//
// 文档要求"必须在任何页面接入前调用"。这条测试固定该语义：
// 已有会话的 TenantID 不会被后续 SetTenantID 改写（避免"半迁移"状态）。
func TestSetTenantIDNotRetroactive(t *testing.T) {
	srv, hub := newTenantServer(t, "")

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	defer func() { _ = c.Close(1000, "") }()

	hub.SetTenantID("late")

	sess, _ := hub.Session(ready.SessionID)
	if sess.TenantID != "" {
		t.Fatalf("existing session must not be retroactively scoped, got %q", sess.TenantID)
	}
}
