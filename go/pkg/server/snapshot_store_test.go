package server

import (
	"testing"
	"time"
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
