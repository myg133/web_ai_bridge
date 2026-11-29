package config

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeEvents 模拟平台事件端点。
type fakeEvents struct {
	// events 按顺序返回；用完后一直 204
	events []Event
	idx    int
	status int
	hits   atomic.Int32
	// sincs 记录所有请求带的 since（用于验证续传）
	sincs struct {
		mu sync.Mutex
		v  []string
	}
}

func (f *fakeEvents) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer sat.") {
			t.Errorf("must use service token")
		}
		if since := r.URL.Query().Get("since"); since != "" {
			f.sincs.mu.Lock()
			f.sincs.v = append(f.sincs.v, since)
			f.sincs.mu.Unlock()
		}
		if f.status != 0 && f.status != http.StatusOK {
			w.WriteHeader(f.status)
			return
		}
		if f.idx >= len(f.events) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ev := f.events[f.idx]
		f.idx++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ev)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestPollerDispatchesConfigChanged 断言收到 config.changed 时触发回调。
func TestPollerDispatchesConfigChanged(t *testing.T) {
	f := &fakeEvents{events: []Event{
		{ID: "evt-1", Type: EventConfigChanged, Revision: "13", Scope: "tenant"},
	}}
	srv := f.server(t)

	var got atomic.Value
	p := NewEventPoller(PollerConfig{
		BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge", Log: quietLog(),
		HTTP:            srv.Client(),
		OnConfigChanged: func(ev Event) { got.Store(ev) },
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go p.Run(ctx)

	// 等待回调
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if v := got.Load(); v != nil {
			ev := v.(Event)
			if ev.Revision != "13" {
				t.Fatalf("revision = %q", ev.Revision)
			}
			if p.LastID() != "evt-1" {
				t.Fatalf("lastID = %q, want evt-1", p.LastID())
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("config.changed callback was not invoked")
}

// TestPollerSendsSinceForResume 断言用 lastEventId 续传。
//
// 断线重连从上次位置继续，避免漏事件（契约 §6）。
func TestPollerSendsSinceForResume(t *testing.T) {
	f := &fakeEvents{events: []Event{
		{ID: "evt-A", Type: EventConfigChanged, Revision: "1"},
		{ID: "evt-B", Type: EventConfigChanged, Revision: "2"},
	}}
	srv := f.server(t)

	var count atomic.Int32
	p := NewEventPoller(PollerConfig{
		BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge", Log: quietLog(),
		HTTP:            srv.Client(),
		OnConfigChanged: func(ev Event) { count.Add(1) },
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go p.Run(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if count.Load() >= 2 {
			// 处理 evt-A 之后的请求应带 since=evt-A
			f.sincs.mu.Lock()
			sincs := append([]string{}, f.sincs.v...)
			f.sincs.mu.Unlock()
			found := false
			for _, s := range sincs {
				if s == "evt-A" {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("resume should send since=evt-A, got %v", sincs)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected 2 events, got %d", count.Load())
}

// TestPollerIgnoresUnknownEventType 断言未知类型不报错也不崩。
//
// 契约 §9.10 硬要求：未知 type 必须忽略并返回 2xx。
// 平台将来会加新类型，旧版本客户端不能因此失败。
func TestPollerIgnoresUnknownEventType(t *testing.T) {
	f := &fakeEvents{events: []Event{
		{ID: "evt-x", Type: "some.future.event", Revision: "1"},
		{ID: "evt-y", Type: EventConfigChanged, Revision: "2"},
	}}
	srv := f.server(t)

	var cfgCount atomic.Int32
	p := NewEventPoller(PollerConfig{
		BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge", Log: quietLog(),
		HTTP:            srv.Client(),
		OnConfigChanged: func(ev Event) { cfgCount.Add(1) },
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go p.Run(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cfgCount.Load() >= 1 {
			// 未知类型没触发回调，但循环继续了（能收到后面的）
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("poller should survive unknown event types and keep going")
}

// TestPollerDoesNotExitOnError 断言平台报错时轮询继续（不退出）。
//
// 事件只是加速信号 —— 平台短暂故障不能让配置更新永久停摆。
func TestPollerDoesNotExitOnError(t *testing.T) {
	f := &fakeEvents{status: http.StatusInternalServerError}
	srv := f.server(t)

	done := make(chan struct{})
	p := NewEventPoller(PollerConfig{
		BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge",
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		HTTP: srv.Client(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	go func() { p.Run(ctx); close(done) }()

	<-ctx.Done()
	select {
	case <-done:
		// 正常：ctx 取消后退出
	case <-time.After(2 * time.Second):
		t.Fatal("poller should exit on context cancel")
	}

	if f.hits.Load() < 1 {
		t.Fatal("poller should have retried after the error")
	}
}

// TestPollerHandles204 断言 204 时立即重挂（不睡眠）。
func TestPollerHandles204(t *testing.T) {
	f := &fakeEvents{} // 一直 204
	srv := f.server(t)

	p := NewEventPoller(PollerConfig{
		BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge",
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		HTTP: srv.Client(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	p.Run(ctx)

	// 300ms 内应该发了不少请求（204 立即重挂）
	if got := f.hits.Load(); got < 2 {
		t.Fatalf("poller should re-issue immediately on 204, hits = %d", got)
	}
}

// TestEventAppDisabledIsLogged 断言 app.disabled 只记录不停服。
//
// 平台当前**没有触发点**（INTEGRATION-GUIDE §6），
// 不应当为未实现的行为写停服逻辑。
func TestEventAppDisabledIsLogged(t *testing.T) {
	f := &fakeEvents{events: []Event{
		{ID: "e1", Type: EventAppDisabled},
		{ID: "e2", Type: EventConfigChanged, Revision: "9"},
	}}
	srv := f.server(t)

	var cfgCount atomic.Int32
	p := NewEventPoller(PollerConfig{
		BaseURL: srv.URL, Token: "sat.t", AppID: "aibridge", Log: quietLog(),
		HTTP:            srv.Client(),
		OnConfigChanged: func(ev Event) { cfgCount.Add(1) },
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go p.Run(ctx)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cfgCount.Load() >= 1 {
			return // 没被 app.disabled 卡住
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("poller should keep going after app.disabled")
}
