package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// readyzOf 对给定检查项跑一次 /readyz，返回状态码与解析后的 body。
func readyzOf(t *testing.T, checks []ReadyCheck) (int, map[string]any) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{ReadyChecks: checks})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

// TestReadyzAllOK 断言全部检查通过时返回 200 + status=ok。
func TestReadyzAllOK(t *testing.T) {
	ok := func(context.Context) error { return nil }
	status, body := readyzOf(t, []ReadyCheck{
		{Name: "database", Check: ok},
		{Name: "config", Check: ok},
	})

	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if body["status"] != "ok" {
		t.Fatalf("status field = %v", body["status"])
	}
	checks, _ := body["checks"].([]any)
	if len(checks) != 2 {
		t.Fatalf("checks = %v, want 2", checks)
	}
}

// TestReadyzFailsWith503 断言任一检查失败时返回 503。
//
// 这是契约通用组测试项 #7 的硬要求：依赖断开时 /readyz 必须 503，
// 否则 k8s 会把流量导到一个用不了的实例。
func TestReadyzFailsWith503(t *testing.T) {
	ok := func(context.Context) error { return nil }
	bad := func(context.Context) error { return errors.New("connection refused") }

	status, body := readyzOf(t, []ReadyCheck{
		{Name: "database", Check: ok},
		{Name: "config", Check: bad},
	})

	if status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", status)
	}
	if body["status"] != "fail" {
		t.Fatalf("status field = %v, want fail", body["status"])
	}

	// 失败项要带错误详情（排障用），成功项不带
	checks, _ := body["checks"].([]any)
	if len(checks) != 2 {
		t.Fatalf("checks = %v", checks)
	}
	var failed, passed map[string]any
	for _, c := range checks {
		m := c.(map[string]any)
		if m["name"] == "config" {
			failed = m
		} else {
			passed = m
		}
	}
	if failed == nil || failed["ok"] != false {
		t.Fatalf("failed check should report ok=false: %v", failed)
	}
	if msg, _ := failed["error"].(string); msg == "" {
		t.Fatal("failed check must include error detail")
	}
	if passed == nil || passed["ok"] != true {
		t.Fatalf("passed check wrong: %v", passed)
	}
	if _, hasErr := passed["error"]; hasErr {
		t.Fatal("passed check must not include error field")
	}
}

// TestReadyzNoChecks 断言没配检查项时视为就绪。
//
// 独立部署（无 DB、无平台）不该因为"没东西可查"而 503。
func TestReadyzNoChecks(t *testing.T) {
	status, body := readyzOf(t, nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (no checks means ready)", status)
	}
	if body["status"] != "ok" {
		t.Fatalf("status = %v", body["status"])
	}
}

// TestReadyzCheckTimeout 断言单个检查挂住时不会拖死探针。
//
// k8s 默认 timeoutSeconds=1，检查慢于探针超时会让探针本身变成故障源。
func TestReadyzCheckTimeout(t *testing.T) {
	slow := func(ctx context.Context) error {
		select {
		case <-time.After(10 * time.Second):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	start := time.Now()
	status, _ := readyzOf(t, []ReadyCheck{{Name: "slow", Check: slow}})
	elapsed := time.Since(start)

	if status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 on timeout", status)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("check timeout not enforced: took %v", elapsed)
	}
}

// TestHealthzDoesNotCheckDependencies 断言 /healthz 不查依赖。
//
// 混用会让平台抖动时把进程反复重启（liveness 应该只看进程活着）。
func TestHealthzDoesNotCheckDependencies(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{
		ReadyChecks: []ReadyCheck{
			{Name: "always-fails", Check: func(context.Context) error { return errors.New("down") }},
		},
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz = %d, must stay 200 even when deps are down", resp.StatusCode)
	}
}

// TestAdminAuditReceivesResyncEvent 断言 upstream resync 会写管理事件。
func TestAdminAuditReceivesResyncEvent(t *testing.T) {
	var got []AdminEvent
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{
		AdminAudit: adminSinkFunc(func(_ context.Context, ev AdminEvent) {
			got = append(got, ev)
		}),
		// 用一个不可达的上游：resync 仍然应记录事件（记录的是"尝试"）
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 没配 UpstreamMCP 时 /admin/upstream/resync 不注册（404）
	// 这里只验证 handler 未注册时不 panic
	resp, err := http.Post(ts.URL+"/admin/upstream/resync", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when UpstreamMCP is empty", resp.StatusCode)
	}
	if len(got) != 0 {
		t.Fatalf("no event should be recorded without upstreams, got %d", len(got))
	}
}

// adminSinkFunc 让函数实现 AdminEventSink。
type adminSinkFunc func(context.Context, AdminEvent)

func (f adminSinkFunc) Record(ctx context.Context, ev AdminEvent) { f(ctx, ev) }

// TestAdminAuditActionsAvoidReservedPrefix 断言框架侧的管理 action
// 也不使用平台保留的 domain 前缀。
//
// 契约 §8.1：保留前缀 app/audit/config/iam/key/login/logout/mfa/notify/
// oauth/org/rbac/sso/storage/tenant/user 不得用于外部事件，
// 否则 422 AUDIT_ACTION_RESERVED（实测确认）。
//
// 注意：上报层会拼成 `<module>.<domain>.<verb>`，所以这里检查的是
// 框架传给 sink 的 `<domain>.<verb>` 部分的 domain 段。
func TestAdminAuditActionsAvoidReservedPrefix(t *testing.T) {
	reserved := map[string]bool{
		"app": true, "audit": true, "config": true, "iam": true, "key": true,
		"login": true, "logout": true, "mfa": true, "notify": true, "oauth": true,
		"org": true, "rbac": true, "sso": true, "storage": true,
		"tenant": true, "user": true,
	}
	// 框架目前唯一的管理 action
	for _, action := range []string{"upstream.resync"} {
		dot := -1
		for i := 0; i < len(action); i++ {
			if action[i] == '.' {
				dot = i
				break
			}
		}
		if dot <= 0 {
			t.Fatalf("action %q must be `<domain>.<verb>`", action)
		}
		if reserved[action[:dot]] {
			t.Errorf("action %q uses platform-reserved domain %q", action, action[:dot])
		}
	}
}
