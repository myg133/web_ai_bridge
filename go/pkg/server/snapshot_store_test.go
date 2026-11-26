package server

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

func TestSnapshotStorePutAndGet(t *testing.T) {
	s := newSnapshotStore()
	snap := &SnapshotWire{Rev: 1, Route: "/orders/1"}
	s.put("p1", snap)

	got, ok := s.get("p1")
	if !ok {
		t.Fatal("expected snapshot")
	}
	if got.Rev != 1 || got.Route != "/orders/1" {
		t.Fatalf("unexpected snapshot: %+v", got)
	}
}

func TestSnapshotStoreRejectsOlderRev(t *testing.T) {
	s := newSnapshotStore()
	s.put("p1", &SnapshotWire{Rev: 5, Route: "/new"})
	s.put("p1", &SnapshotWire{Rev: 3, Route: "/old"})

	got, _ := s.get("p1")
	if got.Rev != 5 || got.Route != "/new" {
		t.Fatalf("stale snapshot must be ignored, got %+v", got)
	}
}

func TestSnapshotStoreRemove(t *testing.T) {
	s := newSnapshotStore()
	s.put("p1", &SnapshotWire{Rev: 1})
	s.remove("p1")
	if _, ok := s.get("p1"); ok {
		t.Fatal("expected snapshot to be removed")
	}
}

func TestSnapshotStoreUnknownPage(t *testing.T) {
	s := newSnapshotStore()
	if _, ok := s.get("nope"); ok {
		t.Fatal("expected miss")
	}
}

func TestSnapshotUpdateViaWSPopulatesStore(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	writeMsg(t, c, map[string]any{
		"type": "snapshot.update",
		"snapshot": map[string]any{
			"rev":   1,
			"route": "/orders/1",
			"elements": []map[string]any{
				{"handle": "h1", "tag": "button", "text": "提交", "enabled": true, "visible": true},
			},
		},
	})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if snap, ok := hub.Snapshot(ready.PageID); ok && snap.Rev == 1 {
			if len(snap.Elements) != 1 || snap.Elements[0].Handle != "h1" {
				t.Fatalf("unexpected snapshot: %+v", snap)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("snapshot never reached the store")
}

// TestRequestSnapshotSendsDownstream 断言 snapshot.request 真的会下发，
// 而不是一个无人使用的死常量。
func TestRequestSnapshotSendsDownstream(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)

	if err := hub.RequestSnapshot(ready.PageID, "cache_expired"); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().After(time.Now().Add(3 * time.Second))
	_ = deadline
	for {
		out := readMsg(t, c)
		if out.Type == MsgSnapshotRequest {
			if out.Reason != "cache_expired" {
				t.Fatalf("unexpected reason: %q", out.Reason)
			}
			return
		}
	}
}

// TestRequestSnapshotUnknownPage 断言对不存在的页面返回错误而非 panic。
func TestRequestSnapshotUnknownPage(t *testing.T) {
	_, hub := newTestServer(t)
	if err := hub.RequestSnapshot("nope", "x"); err == nil {
		t.Fatal("expected error for unknown page")
	}
}

// TestToolTimeoutReachesExecutor 断言 Server.Config.ToolTimeout 真的生效，
// 而不是一个被忽略的配置项。
func TestToolTimeoutReachesExecutor(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{ToolTimeout: 7 * time.Millisecond})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	c := dialWS(t, ts)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, c)
	writeMsg(t, c, map[string]any{
		"type":  "tool.register",
		"tools": []map[string]any{{"name": "slow.op", "description": "d", "inputSchema": map[string]any{}}},
	})
	waitForTool(t, srv.Hub(), ready.SessionID, "slow.op")

	// 不回应 tool.invoke，应在一个远小于默认 30s 的时间内超时
	start := time.Now()
	res := srv.Hub().Executor().Invoke(context.Background(), ready.SessionID, "slow.op", nil, core.InvokeOptions{})
	elapsed := time.Since(start)

	if res.OK || res.Error == nil || res.Error.Code != core.ErrTimeout {
		t.Fatalf("expected TIMEOUT, got %+v", res)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("configured timeout not applied: took %v", elapsed)
	}
}

// TestSnapshotEpochAllowsRemount 断言：页面重新挂载（epoch 递增、rev 归零）后，
// 新快照不会被旧 epoch 的高 rev 永久压住。
func TestSnapshotEpochAllowsRemount(t *testing.T) {
	s := newSnapshotStore()

	// 第一次挂载，rev 涨到 999
	s.put("p1", &SnapshotWire{Epoch: 1, Rev: 999, Route: "/old"})

	// 重新挂载：epoch=2，rev 从 0 重数
	if !s.put("p1", &SnapshotWire{Epoch: 2, Rev: 1, Route: "/new"}) {
		t.Fatal("snapshot from a newer epoch must be accepted even with lower rev")
	}
	got, _ := s.get("p1")
	if got.Route != "/new" || got.Epoch != 2 {
		t.Fatalf("expected new epoch snapshot, got %+v", got)
	}

	// 同 epoch 下旧 rev 仍应被拒绝
	if s.put("p1", &SnapshotWire{Epoch: 2, Rev: 0, Route: "/stale"}) {
		t.Fatal("stale rev within the same epoch must be rejected")
	}
}
