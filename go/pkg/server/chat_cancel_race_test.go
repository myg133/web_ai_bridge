package server

// 本文件专门针对「取消时机竞争」写压力测试。
//
// verify 审查发现：原实现中 delta 投递失败会静默 return，导致浏览器
// 收不到 chat.done（实测 7/20 失败）。已有测试用慢速 handler，
// 恰好总落在安全分支，掩盖了该 bug。
//
// 这里用快速 burst 让「取消」与「增量输出」真实竞争。

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// burstHandler 先快速吐出 n 个增量，然后挂起等待取消。
type burstHandler struct {
	n      int
	prefix string
}

func (b *burstHandler) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	ch := make(chan core.ChatEvent, 16)
	go func() {
		defer close(ch)
		// 快速 burst：制造 out 缓冲压力
		for i := 0; i < b.n; i++ {
			select {
			case ch <- core.ChatEvent{Type: core.ChatEventDelta, Text: b.prefix}:
			case <-ctx.Done():
				return
			}
		}
		// burst 完成后挂起，等待被取消
		<-ctx.Done()
	}()
	return ch, nil
}

// TestCancelAlwaysDeliversTerminalEvent 断言：无论取消与输出如何竞争，
// 事件流必须恰好以一个终态事件结束。
//
// 关键场景：**不消费 out**，让缓冲填满 → delta 的投递阻塞 → 此时取消。
// 原实现下 emit 返回 false 后直接 return，不投终态，前端会一直转圈。
func TestCancelAlwaysDeliversTerminalEvent(t *testing.T) {
	const rounds = 40

	for _, burst := range []int{20, 200, 1000} {
		burst := burst
		t.Run("burst"+itoa(burst), func(t *testing.T) {
			failures := 0
			for i := 0; i < rounds; i++ {
				hub, relay := newTestRelay(t)
				sess := &core.ConversationSession{ID: "s1", SiteID: "acme.com", UserID: "u1"}
				hub.putSessionForTest(sess)
				relay.SetHandler(&burstHandler{n: burst, prefix: "x"})

				ctx, cancel := context.WithCancel(context.Background())
				events, err := relay.Run(ctx, "s1", "go", nil)
				if err != nil {
					cancel()
					t.Fatal(err)
				}

				// 故意不消费：让 out 缓冲（容量 16）填满，delta 投递阻塞
				time.Sleep(2 * time.Millisecond)
				cancel()

				// 现在才开始消费，检查是否以终态结束
				var terminal *core.ChatEvent
				drained := make(chan struct{})
				go func() {
					defer close(drained)
					for ev := range events {
						if ev.Type == core.ChatEventDone || ev.Type == core.ChatEventError {
							e := ev
							terminal = &e
						}
					}
				}()

				select {
				case <-drained:
				case <-time.After(3 * time.Second):
					t.Fatalf("round %d: event channel never closed after cancel", i)
				}

				if terminal == nil {
					failures++
				}
			}
			if failures > 0 {
				t.Fatalf("burst=%d: %d/%d rounds delivered no terminal event", burst, failures, rounds)
			}
		})
	}
}

// TestCancelNeverWritesPartialHistory 断言：取消的回合绝不写入历史。
func TestCancelNeverWritesPartialHistory(t *testing.T) {
	const rounds = 30

	for i := 0; i < rounds; i++ {
		hub, relay := newTestRelay(t)
		sess := &core.ConversationSession{ID: "s1", SiteID: "acme.com", UserID: "u1"}
		hub.putSessionForTest(sess)
		relay.SetHandler(&burstHandler{n: 300, prefix: "partial"})

		ctx, cancel := context.WithCancel(context.Background())
		events, err := relay.Run(ctx, "s1", "go", nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}

		go func() {
			for range events {
			}
		}()

		time.Sleep(2 * time.Millisecond)
		cancel()

		// 等事件流结束
		deadline := time.After(3 * time.Second)
		for {
			sessGot, _ := hub.Session("s1")
			busy := len(sessGot.History)
			if busy == 0 {
				break
			}
			select {
			case <-deadline:
				t.Fatalf("round %d: cancelled turn wrote history: %+v", i, sessGot.History)
			default:
				time.Sleep(time.Millisecond)
			}
		}
		// 再等一会儿确保没有延迟写入
		time.Sleep(5 * time.Millisecond)
		sessGot, _ := hub.Session("s1")
		if len(sessGot.History) != 0 {
			t.Fatalf("round %d: cancelled turn leaked history: %+v", i, sessGot.History)
		}
	}
}

// TestNormalTurnStillWritesHistory 确保修复没有破坏正常路径。
func TestNormalTurnStillWritesHistory(t *testing.T) {
	hub, relay := newTestRelay(t)
	sess := &core.ConversationSession{ID: "s1"}
	hub.putSessionForTest(sess)
	relay.SetHandler(&scriptedHandler{events: []core.ChatEvent{
		{Type: core.ChatEventDelta, Text: "完整"},
		{Type: core.ChatEventDelta, Text: "回复"},
		{Type: core.ChatEventDone, StopReason: core.StopEndTurn},
	}})

	events, err := relay.Run(context.Background(), "s1", "问题", nil)
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}

	sessGot, _ := hub.Session("s1")
	if len(sessGot.History) != 2 {
		t.Fatalf("normal turn must write 2 entries, got %+v", sessGot.History)
	}
	if sessGot.History[1].Content != "完整回复" {
		t.Fatalf("unexpected assistant text: %q", sessGot.History[1].Content)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

var _ = io.Discard
var _ = slog.New
var _ sync.Mutex
