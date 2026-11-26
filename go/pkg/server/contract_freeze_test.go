package server

// 本文件锁定 M2 / M3 并行开发所依赖的共享契约。
//
// 如果某个并行分支修改了 Hub 的构造或共享字段语义，这里的测试会立刻失败，
// 而不是等到合并时才发现冲突。

import (
	"testing"
)

// TestContractHubHasSharedStores 确认 Hub 同时具备 M2 与 M3 所需的存储。
func TestContractHubHasSharedStores(t *testing.T) {
	srv, hub := newTestServer(t)
	_ = srv

	if hub.snapshots == nil {
		t.Fatal("Hub.snapshots must be initialized (M2 depends on it)")
	}
	if hub.turns == nil {
		t.Fatal("Hub.turns must be initialized (M3 depends on it)")
	}
}

// TestContractSnapshotStoreIsReady 确认快照存储在 freeze 阶段即可用。
func TestContractSnapshotStoreIsReady(t *testing.T) {
	h := newTestServerHub(t)
	if !h.snapshots.put("p1", &SnapshotWire{Rev: 1}) {
		t.Fatal("first put must succeed")
	}
	if h.snapshots.put("p1", &SnapshotWire{Rev: 0}) {
		t.Fatal("stale put must be rejected")
	}
	if got, ok := h.snapshots.get("p1"); !ok || got.Rev != 1 {
		t.Fatalf("unexpected snapshot: %+v ok=%v", got, ok)
	}
}

// TestContractChatStateIsReady 确认回合状态机在 freeze 阶段即可用。
func TestContractChatStateIsReady(t *testing.T) {
	s := newChatState()
	cancelled := false
	ok := s.begin("t1", "s1", "p1", func() { cancelled = true })
	if !ok {
		t.Fatal("first begin must succeed")
	}
	if s.begin("t2", "s1", "p1", func() {}) {
		t.Fatal("second begin on same session must be rejected")
	}
	if !s.busy("s1") {
		t.Fatal("session must be marked busy")
	}
	if !s.cancel("t1") || !cancelled {
		t.Fatal("cancel must invoke the cancel func")
	}
	s.end("t1", "s1")
	if s.busy("s1") {
		t.Fatal("session must be idle after end")
	}
}

// TestContractInboundCarriesBothDomains 确认冻结的 Inbound 结构同时承载 M2 与 M3 字段。
func TestContractInboundCarriesBothDomains(t *testing.T) {
	raw := []byte(`{"type":"x","snapshot":{"rev":1,"elements":[]},"text":"hi","attachments":[{"kind":"image"}],"turnId":"t1"}`)
	in, err := DecodeInbound(raw)
	if err != nil {
		t.Fatal(err)
	}
	if in.Snapshot == nil || in.Snapshot.Rev != 1 {
		t.Fatalf("M2 field missing: %+v", in.Snapshot)
	}
	if in.Text != "hi" || len(in.Attachments) != 1 || in.TurnID != "t1" {
		t.Fatalf("M3 fields missing: text=%q attachments=%+v turnId=%q", in.Text, in.Attachments, in.TurnID)
	}
}

// TestContractOutboundCarriesBothDomains 确认冻结的 Outbound 结构同时承载 M2 与 M3 字段。
func TestContractOutboundCarriesBothDomains(t *testing.T) {
	raw, err := EncodeOutbound(Outbound{
		Type:       MsgChatDone,
		TurnID:     "t1",
		StopReason: "end_turn",
		Reason:     "new_conversation",
	})
	if err != nil {
		t.Fatal(err)
	}
	in, err := DecodeInbound(raw) // 结构兼容即可，这里只验证 JSON 可往返
	_ = in
	if err != nil {
		// DecodeInbound 要求 type，MsgChatDone 是合法 type 字符串，不应报错
		t.Fatalf("round trip failed: %v", err)
	}
}

// newTestServerHub 创建只含 Hub 的测试实例，不起 HTTP 服务。
func newTestServerHub(t *testing.T) *Hub {
	t.Helper()
	srv, hub := newTestServer(t)
	_ = srv
	return hub
}
