package server

// 本文件用高并发压力测试锁住「发送 vs 关闭」的竞态。
//
// 历史问题：早期实现用 atomic.Bool 标志 + close(chan)，检查与发送之间存在
// TOCTOU 窗口，close 插入其中即 panic（实测 95/50000 次）。同一份代码里
// mcpStream 有同构问题（164/20000 次）。
//
// 这些测试必须 0 panic，且能被 -race 检测器认可。

import (
	"sync"
	"testing"
)

func TestConnEnqueueCloseRace(t *testing.T) {
	const rounds = 5000

	for i := 0; i < rounds; i++ {
		c := &conn{clientID: "c", send: make(chan []byte, 8)}

		var wg sync.WaitGroup
		// 多个发送者
		for s := 0; s < 4; s++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := 0; k < 20; k++ {
					_ = c.enqueue([]byte("x"))
				}
			}()
		}
		// 并发的关闭者
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.close()
		}()
		// 第二个关闭者（幂等性）
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.close()
		}()

		wg.Wait()

		// 关闭后投递必须返回 error，不能 panic
		if err := c.enqueue([]byte("after")); err == nil {
			t.Fatalf("round %d: enqueue after close must fail", i)
		}
	}
}

func TestMCPStreamSendCloseRace(t *testing.T) {
	const rounds = 5000

	for i := 0; i < rounds; i++ {
		st := &mcpStream{sessionID: "s", ch: make(chan []byte, 4)}

		var wg sync.WaitGroup
		for s := 0; s < 4; s++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := 0; k < 20; k++ {
					st.trySend([]byte("x"))
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			st.close()
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			st.close()
		}()

		wg.Wait()

		if st.trySend([]byte("after")) {
			t.Fatalf("round %d: trySend after close must return false", i)
		}
	}
}
