package core

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// fakeTransport 记录下发过的调用。内部加锁，因为 Send 由主 goroutine 调用，
// 而测试的后台 goroutine 会读取 sent 来投递结果（需 -race 干净）。
type fakeTransport struct {
	mu   sync.Mutex
	sent []InvokeRequest
	fail bool
}

func (f *fakeTransport) Send(pageID string, req InvokeRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errFakeTransport
	}
	f.sent = append(f.sent, req)
	return nil
}

// last 返回已下发调用的副本。
func (f *fakeTransport) last() (InvokeRequest, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return InvokeRequest{}, false
	}
	return f.sent[len(f.sent)-1], true
}

// count 返回已下发调用数。
func (f *fakeTransport) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

// waitForSend 阻塞直到至少下发一次，返回该调用。
func (f *fakeTransport) waitForSend(t *testing.T) InvokeRequest {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if req, ok := f.last(); ok {
			return req
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("transport never sent a request")
	return InvokeRequest{}
}

var errFakeTransport = &fakeError{"dispatch failed"}

type fakeError struct{ msg string }

func (e *fakeError) Error() string { return e.msg }

type fakeStore struct{ sess *ConversationSession }

func (f *fakeStore) Session(id string) (*ConversationSession, bool) {
	if f.sess == nil || f.sess.ID != id {
		return nil, false
	}
	return f.sess, true
}

func newTestExecutor(t *testing.T) (*Executor, *Registry, *fakeTransport, *fakePages) {
	t.Helper()
	reg := NewRegistry()
	pages := &fakePages{
		pages:  map[string][]string{"s1": {"p1"}},
		active: map[string]string{"s1": "p1"},
		labels: map[string]string{"p1": "订单详情"},
	}
	cat := NewCatalog(reg, pages)
	tr := &fakeTransport{}
	store := &fakeStore{sess: &ConversationSession{TrustLevel: TrustAct, ID: "s1", SiteID: "acme.com", UserID: "u1"}}
	return NewExecutor(cat, store, tr, 50*time.Millisecond), reg, tr, pages
}

func TestInvokeServerToolCallsHandler(t *testing.T) {
	ex, reg, _, _ := newTestExecutor(t)
	called := false
	_ = reg.RegisterServerTool(&ToolSpec{
		Name: "a.b", Description: "d", InputSchema: map[string]any{},
		Handler: func(ctx context.Context, args json.RawMessage, tc *ToolCtx) ToolResult {
			called = true
			if tc.UserID != "u1" || tc.SiteID != "acme.com" {
				t.Fatalf("unexpected tool ctx: %+v", tc)
			}
			return OKResult("done")
		},
	})
	res := ex.Invoke(context.Background(), "s1", "a.b", json.RawMessage(`{}`), InvokeOptions{})
	if !res.OK || res.Data != "done" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !called {
		t.Fatal("handler must be called")
	}
}

func TestInvokeUnknownTool(t *testing.T) {
	ex, _, _, _ := newTestExecutor(t)
	res := ex.Invoke(context.Background(), "s1", "nope", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrInvalidTool {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestInvokeUnknownSession(t *testing.T) {
	ex, _, _, _ := newTestExecutor(t)
	res := ex.Invoke(context.Background(), "missing", "a.b", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrPageGone {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestInvokePageToolDispatchesAndDelivers(t *testing.T) {
	ex, reg, tr, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	go func() {
		req := tr.waitForSend(t)
		ex.Deliver(req.InvokeID, OKResult(map[string]any{"v": 1}))
	}()
	res := ex.Invoke(context.Background(), "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{})
	if !res.OK {
		t.Fatalf("unexpected result: %+v", res)
	}
	req, ok := tr.last()
	if !ok || req.PageID != "p1" || req.Name != "x.y" {
		t.Fatalf("unexpected dispatch: %+v", req)
	}
	if got := tr.count(); got != 1 {
		t.Fatalf("expected 1 dispatch, got %d", got)
	}
}

func TestInvokePageToolTimeout(t *testing.T) {
	ex, reg, _, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	res := ex.Invoke(context.Background(), "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrTimeout || !res.Error.Retriable {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestInvokePageToolDispatchFailure(t *testing.T) {
	ex, reg, tr, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	tr.fail = true
	res := ex.Invoke(context.Background(), "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrPageGone {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestInvokeCancelledByContext(t *testing.T) {
	ex, reg, _, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(5 * time.Millisecond); cancel() }()
	res := ex.Invoke(ctx, "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrUserCancelled {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestDeliverUnknownInvokeID(t *testing.T) {
	ex, _, _, _ := newTestExecutor(t)
	if ex.Deliver("nope", OKResult(nil)) {
		t.Fatal("delivering to unknown invoke id must return false")
	}
}

func TestInvokeRejectsWrongExplicitPage(t *testing.T) {
	ex, reg, _, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	res := ex.Invoke(context.Background(), "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{PageID: "p9"})
	if res.OK || res.Error.Code != ErrInvalidTool {
		t.Fatalf("unexpected result: %+v", res)
	}
}
