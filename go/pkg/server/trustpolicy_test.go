package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// newPolicyServer 建一个可设置信任度策略的测试服务。
func newPolicyServer(t *testing.T, def, max core.TrustLevel) (*httptest.Server, *Hub) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	hub.SetTrustPolicy(def, max)
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(log, hub))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, hub
}

// mkSession 建一个指定信任度的会话。
func mkSession(t *testing.T, srv *httptest.Server, hub *Hub, clientID, trust string) string {
	t.Helper()
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": clientID, "userId": "u-" + clientID,
		"trustLevel": trust,
		"page":       map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	t.Cleanup(func() { _ = c.Close(1000, "") })
	return ready.SessionID
}

// TestApplyTrustPolicyClampsExistingSessions 断言门禁收紧时收敛已有会话。
//
// 这是热替换的核心安全不变式：平台管理员把门禁从 act 调到 assist 后，
// 之前已提升到 act 的会话必须立即失效 —— 否则收紧不生效。
func TestApplyTrustPolicyClampsExistingSessions(t *testing.T) {
	srv, hub := newPolicyServer(t, core.TrustAssist, core.TrustAct)

	// 一个 act 档的会话
	sid := mkSession(t, srv, hub, "c1", "act")
	sess, ok := hub.Session(sid)
	if !ok {
		t.Fatal("session not found")
	}
	if sess.TrustLevel != core.TrustAct {
		t.Fatalf("initial trust = %v, want act", sess.TrustLevel)
	}

	// 门禁收紧到 assist
	change, err := hub.ApplyTrustPolicy(core.TrustAssist, core.TrustAssist)
	if err != nil {
		t.Fatal(err)
	}
	if !change.Lowered {
		t.Fatal("change should be marked as lowered")
	}
	if change.Clamped != 1 {
		t.Fatalf("clamped = %d, want 1", change.Clamped)
	}
	if len(change.Affected) != 1 || change.Affected[0] != sid {
		t.Fatalf("affected = %v, want [%s]", change.Affected, sid)
	}

	// 会话信任度必须已收敛
	sess, _ = hub.Session(sid)
	if sess.TrustLevel != core.TrustAssist {
		t.Fatalf("session trust = %v, must be clamped to assist", sess.TrustLevel)
	}
}

// TestApplyTrustPolicyDoesNotRaiseSessions 断言门禁放宽时**不**自动提升会话。
//
// 门禁放宽只是"允许到更高档"，用户仍需主动授权。
// 自动提升等于绕过用户同意 —— 那是安全倒退。
func TestApplyTrustPolicyDoesNotRaiseSessions(t *testing.T) {
	srv, hub := newPolicyServer(t, core.TrustAssist, core.TrustAssist)
	sid := mkSession(t, srv, hub, "c1", "assist")

	// 放宽到 act
	change, err := hub.ApplyTrustPolicy(core.TrustAssist, core.TrustAct)
	if err != nil {
		t.Fatal(err)
	}
	if change.Lowered {
		t.Fatal("widening should not be marked as lowered")
	}
	if change.Clamped != 0 {
		t.Fatalf("clamped = %d, want 0 (widening must not touch sessions)", change.Clamped)
	}

	sess, _ := hub.Session(sid)
	if sess.TrustLevel != core.TrustAssist {
		t.Fatalf("session trust = %v, must stay assist (no auto-grant)", sess.TrustLevel)
	}
}

// TestApplyTrustPolicyUpdatesCeiling 断言门禁上限被更新。
func TestApplyTrustPolicyUpdatesCeiling(t *testing.T) {
	_, hub := newPolicyServer(t, core.TrustAssist, core.TrustAct)
	if got := hub.trustCeiling(); got != core.TrustAct {
		t.Fatalf("ceiling = %v, want act", got)
	}

	if _, err := hub.ApplyTrustPolicy(core.TrustGuide, core.TrustGuide); err != nil {
		t.Fatal(err)
	}
	if got := hub.trustCeiling(); got != core.TrustGuide {
		t.Fatalf("ceiling = %v, want guide", got)
	}
}

// TestApplyTrustPolicyAffectsNewRequests 断言新请求受新门禁约束。
//
// 收紧后，客户端再声明 act 必须被压到新上限。
func TestApplyTrustPolicyAffectsNewRequests(t *testing.T) {
	_, hub := newPolicyServer(t, core.TrustAssist, core.TrustAct)

	if got := hub.clampTrust(core.TrustAct); got != core.TrustAct {
		t.Fatalf("before: clampTrust(act) = %v", got)
	}

	if _, err := hub.ApplyTrustPolicy(core.TrustAssist, core.TrustAssist); err != nil {
		t.Fatal(err)
	}

	if got := hub.clampTrust(core.TrustAct); got != core.TrustAssist {
		t.Fatalf("after: clampTrust(act) = %v, want assist", got)
	}
}

// TestApplyTrustPolicyDefaultsOnZero 断言零值用默认值（与启动路径一致）。
func TestApplyTrustPolicyDefaultsOnZero(t *testing.T) {
	_, hub := newPolicyServer(t, 0, 0)
	change, err := hub.ApplyTrustPolicy(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if change.DefaultLevel != core.TrustAssist {
		t.Fatalf("default = %v, want assist", change.DefaultLevel)
	}
	if change.MaxLevel != core.TrustAct {
		t.Fatalf("max = %v, want act", change.MaxLevel)
	}
}

// TestApplyTrustPolicyIsRaceFree 断言并发调整策略与会话操作无数据竞争。
//
// 这个测试要配合 -race 运行才有意义：
//
//	go test -race ./pkg/server/ -run TestApplyTrustPolicyIsRaceFree
//
// 背景：clampTrust / trustCeiling 原先无锁读 maxTrust，
// 热替换引入后构成真实的数据竞争。
func TestApplyTrustPolicyIsRaceFree(t *testing.T) {
	_, hub := newPolicyServer(t, core.TrustAssist, core.TrustAct)

	done := make(chan struct{})
	// 读侧：模拟请求路径反复读门禁
	for i := 0; i < 4; i++ {
		go func() {
			for {
				select {
				case <-done:
					return
				default:
					_ = hub.clampTrust(core.TrustAct)
					_ = hub.trustCeiling()
				}
			}
		}()
	}
	// 写侧：反复调整策略
	go func() {
		for i := 0; i < 50; i++ {
			_, _ = hub.ApplyTrustPolicy(core.TrustAssist, core.TrustAct)
			_, _ = hub.ApplyTrustPolicy(core.TrustGuide, core.TrustAssist)
		}
		close(done)
	}()

	deadline := time.After(5 * time.Second)
	select {
	case <-done:
		// 再等一会让读协程退出
		time.Sleep(100 * time.Millisecond)
	case <-deadline:
		t.Fatal("test timed out")
	}
}

// TestApplyTrustPolicyReturnsEmptyWhenNoSessions 断言无会话时影响为空。
func TestApplyTrustPolicyReturnsEmptyWhenNoSessions(t *testing.T) {
	_, hub := newPolicyServer(t, core.TrustAssist, core.TrustAct)
	change, err := hub.ApplyTrustPolicy(core.TrustGuide, core.TrustGuide)
	if err != nil {
		t.Fatal(err)
	}
	if change.Clamped != 0 || len(change.Affected) != 0 {
		t.Fatalf("no sessions should mean no impact, got %+v", change)
	}
}
