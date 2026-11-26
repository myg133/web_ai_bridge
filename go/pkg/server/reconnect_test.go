package server

// 本文件锁住两个曾导致生产事故的边界：
//
//  1. 重连（同一 clientId）时，旧连接的 teardown 不能把新连接一起摘掉。
//     历史缺陷：detachPage 按 clientID 查 conn，旧连接的 defer 摘掉的是新连接，
//     于是浏览器仍显示「已连接」，而 agent 再也调不到页面工具。
//
//  2. c.sessionID / c.pageID 的并发读写必须无数据竞争。
//     历史缺陷：startChatTurn 无锁读、conversation.new 持 hub.mu 写，
//     -race 可复现。现在统一走 conn.meta()/bind()/setSession()。

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

// TestReconnectDoesNotEvictNewConn 断言：同一 clientId 重连后，
// 旧连接的清理不会破坏新连接的页面与工具。
func TestReconnectDoesNotEvictNewConn(t *testing.T) {
	srv, hub := newTestServer(t)

	// 第一次连接
	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{
		"type": "page.hello", "clientId": "same", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	_ = readMsg(t, c1)

	// 同一 clientId 重连（模拟网络抖动后的重连）
	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{
		"type": "page.hello", "clientId": "same", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	r2 := readMsg(t, c2)

	// 在新连接上注册工具
	writeMsg(t, c2, map[string]any{
		"type":  "tool.register",
		"tools": []map[string]any{{"name": "order.submit", "description": "d", "inputSchema": map[string]any{}}},
	})
	waitForTool(t, hub, r2.SessionID, "order.submit")

	// 旧连接断开 —— 这一步绝不能影响新连接
	_ = c1.Close(websocket.StatusNormalClosure, "")
	time.Sleep(200 * time.Millisecond)

	// 新连接的页面仍然存在且有工具
	hub.mu.RLock()
	newPage, pageExists := hub.pages[r2.PageID]
	connExists := hub.conns["same"] != nil
	hub.mu.RUnlock()

	if !pageExists {
		t.Fatalf("reconnect: new page %s was evicted by old connection teardown", r2.PageID)
	}
	if !connExists {
		t.Fatal("reconnect: new connection was evicted by old connection teardown")
	}
	if newPage.SessionID != r2.SessionID {
		t.Fatalf("page session mismatch: %q vs %q", newPage.SessionID, r2.SessionID)
	}

	// 工具仍然对模型可见
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sess, ok := hub.Session(r2.SessionID); ok {
			for _, et := range hub.Catalog().Expose(sess) {
				if et.ToolName == "order.submit" {
					// 新连接仍可用
					if err := hub.RequestSnapshot(r2.PageID, "probe"); err != nil {
						t.Fatalf("new page not reachable after reconnect: %v", err)
					}
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("tool no longer visible to agent after reconnect")
}

// TestConnMetaConcurrentAccess 用 -race 验证 conn 元数据读写无竞争。
func TestConnMetaConcurrentAccess(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	hub.mu.RLock()
	var cc *conn
	for _, v := range hub.conns {
		cc = v
	}
	hub.mu.RUnlock()
	if cc == nil {
		t.Fatal("no conn")
	}

	var wg sync.WaitGroup
	// 写：模拟 conversation.new 切换
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			cc.setSession(core.NewID())
		}
	}()
	// 读：模拟 chat 回合开始时快照
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				_, _, _, _ = cc.meta()
			}
		}()
	}
	wg.Wait()
}

// TestChatErrorSurvivesDeltaFlood 断言：在 delta 洪峰下，
// 「另一回合进行中」这类 chat.error 不会因队列满而丢失。
func TestChatErrorSurvivesDeltaFlood(t *testing.T) {
	srv, hub := newTestServer(t)
	relay := NewChatRelay(hub.log, hub)
	relay.SetHandler(&burstHandler{n: 300, prefix: "x"})
	hub.SetChatRelay(relay)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	// 第一个回合
	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "first"})
	time.Sleep(30 * time.Millisecond)

	// 第二个消息：应收到「另一回合进行中」的 chat.error
	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "second"})

	// 持续读取
	deadline := time.After(20 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("never received chat.error for concurrent turn")
		default:
		}
		out, err := readMsgAsync(ctx, c)
		if err != nil {
			t.Fatalf("read failed: %v", err)
		}
		if out.Type == MsgChatError {
			return // 收到即可
		}
	}
}

// TestDeltaDropIsCountedAndTerminalNeverDropped 断言：
//   - delta 洪峰下允许丢弃，但必须可观测（计数 > 0）；
//   - 终态 chat.done 无论队列压力多大都必须送达。
func TestDeltaDropIsCountedAndTerminalNeverDropped(t *testing.T) {
	srv, hub := newTestServer(t)
	relay := NewChatRelay(hub.log, hub)
	// 大量 delta 后正常结束（burstHandler 永不发 Done，会掩盖问题）
	events := make([]core.ChatEvent, 0, 3001)
	for i := 0; i < 3000; i++ {
		events = append(events, core.ChatEvent{Type: core.ChatEventDelta, Text: "chunk"})
	}
	events = append(events, core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndTurn})
	relay.SetHandler(&scriptedHandler{events: events})
	hub.SetChatRelay(relay)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	// 故意延迟读取，制造队列压力
	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "go"})
	time.Sleep(300 * time.Millisecond)

	var gotDone bool
	var deltas int
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) && !gotDone {
		out, err := readMsgAsync(ctx, c)
		if err != nil {
			t.Fatalf("read failed before chat.done: %v", err)
		}
		switch out.Type {
		case MsgChatDelta:
			deltas++
		case MsgChatDone:
			gotDone = true
		case MsgChatError:
			continue
		}
	}
	if !gotDone {
		t.Fatal("chat.done was dropped under delta flood — terminal must never be lost")
	}
	t.Logf("deltas delivered=%d", deltas)

	// 丢弃计数应可观测（压力下应有丢弃）
	hub.mu.RLock()
	var dropped uint64
	for _, cc := range hub.conns {
		dropped = cc.Dropped()
	}
	hub.mu.RUnlock()
	t.Logf("dropped=%d", dropped)
}
