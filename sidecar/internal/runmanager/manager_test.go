package runmanager

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
)

// fakeAgentPath 返回假 agent 的绝对路径。
//
// 优先用编译好的 testagent（跨平台），回退到 shell 脚本（POSIX）。
// 两者行为一致，见 internal/testagent/main.go 与 testdata/fake-agent.sh。
func fakeAgentPath(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	// 跨平台的 Go 版
	bin := filepath.Join(root, "testdata", "testagent.exe")
	if runtime.GOOS != "windows" {
		bin = filepath.Join(root, "testdata", "testagent")
	}
	if _, err := os.Stat(bin); err == nil {
		return bin
	}

	// 回退：shell 脚本
	if runtime.GOOS != "windows" {
		sh := filepath.Join(root, "testdata", "fake-agent.sh")
		if _, err := os.Stat(sh); err == nil {
			return sh
		}
	}

	t.Fatalf("no usable fake agent found (build with: go build -o testdata/testagent%s ./internal/testagent)",
		map[bool]string{true: ".exe", false: ""}[runtime.GOOS == "windows"])
	return ""
}

func newRegistry(t *testing.T, name string) *engine.Registry {
	t.Helper()
	r := engine.NewRegistry()
	if err := r.LoadFromConfig(map[string]config.EngineConfig{
		name: {Command: fakeAgentPath(t), Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func newManager(t *testing.T, limits Limits) *Manager {
	t.Helper()
	return New(slog.New(slog.NewTextHandler(io.Discard, nil)), limits)
}

// drain 消费事件流直到关闭，汇总文本与错误。
func drain(ch <-chan core.ChatEvent) (text string, errs []string, done bool) {
	var b strings.Builder
	for ev := range ch {
		switch ev.Type {
		case core.ChatEventDelta:
			b.WriteString(ev.Text)
		case core.ChatEventDone:
			done = true
		case core.ChatEventError:
			errs = append(errs, ev.Message)
		}
	}
	return b.String(), errs, done
}

func TestNormalRunProducesDeltasAndDone(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second})
	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "fake", Prompt: "hello", Registry: newRegistry(t, "fake"),
	})
	if err != nil {
		t.Fatal(err)
	}
	text, errs, done := drain(ch)
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !done {
		t.Fatal("expected done")
	}
	if !strings.Contains(text, "hello") {
		t.Fatalf("text = %q, want to contain hello", text)
	}
}

func TestExactlyOneTerminalEvent(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second})
	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "fake", Prompt: "x", Registry: newRegistry(t, "fake"),
	})
	if err != nil {
		t.Fatal(err)
	}

	terminals := 0
	for ev := range ch {
		if ev.Type == core.ChatEventDone || ev.Type == core.ChatEventError {
			terminals++
		}
	}
	if terminals != 1 {
		t.Fatalf("terminal events = %d, want exactly 1", terminals)
	}
}

func TestTimeoutKillsProcess(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 300 * time.Millisecond, KillGrace: 200 * time.Millisecond})
	reg := newRegistry(t, "hang")

	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "hang", Prompt: "x",
		Env: map[string]string{"TESTAGENT_MODE": "hang"}, Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, errs, _ := drain(ch)
	elapsed := time.Since(start)

	if elapsed > 5*time.Second {
		t.Fatalf("timeout did not take effect quickly enough: %v", elapsed)
	}
	if len(errs) == 0 || !strings.Contains(errs[0], "timed out") {
		t.Fatalf("expected timeout error, got %v", errs)
	}
}

func TestCancelStopsProcess(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 30 * time.Second, KillGrace: 200 * time.Millisecond})
	reg := newRegistry(t, "hang")

	ctx, cancel := context.WithCancel(context.Background())
	ch, _, err := m.Start(ctx, StartRequest{
		SessionID: "s1", EngineName: "hang", Prompt: "x",
		Env: map[string]string{"TESTAGENT_MODE": "hang"}, Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()

	deadline := time.After(8 * time.Second)
	var sawCancelled bool
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				if !sawCancelled {
					t.Fatal("expected a Done{Cancelled} event")
				}
				return
			}
			if ev.Type == core.ChatEventDone && ev.StopReason == core.StopCancelled {
				sawCancelled = true
			}
		case <-deadline:
			t.Fatal("cancel did not terminate the run")
		}
	}
}

func TestConcurrencyLimitTotal(t *testing.T) {
	m := newManager(t, Limits{
		TurnTimeout: 10 * time.Second, MaxConcurrentTotal: 1,
		MaxConcurrentPerEngine: 5, KillGrace: 100 * time.Millisecond,
	})
	reg := newRegistry(t, "slow")

	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "slow", Prompt: "x",
		Env:      map[string]string{"TESTAGENT_MODE": "slow", "TESTAGENT_LINES": "3"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = m.Start(context.Background(), StartRequest{
		SessionID: "s2", EngineName: "slow", Prompt: "y", Registry: reg,
	})
	if err == nil {
		t.Fatal("expected concurrency limit error")
	}
	if !strings.Contains(err.Error(), "too many concurrent") {
		t.Fatalf("unexpected error: %v", err)
	}
	drain(ch) // 清理
}

func TestConcurrencyLimitPerEngine(t *testing.T) {
	m := newManager(t, Limits{
		TurnTimeout: 10 * time.Second, MaxConcurrentTotal: 10,
		MaxConcurrentPerEngine: 1, KillGrace: 100 * time.Millisecond,
	})
	reg := newRegistry(t, "slow")

	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "slow", Prompt: "x",
		Env:      map[string]string{"TESTAGENT_MODE": "slow", "TESTAGENT_LINES": "3"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = m.Start(context.Background(), StartRequest{
		SessionID: "s2", EngineName: "slow", Prompt: "y", Registry: reg,
	})
	if err == nil || !strings.Contains(err.Error(), `engine "slow"`) {
		t.Fatalf("expected per-engine limit error, got %v", err)
	}
	drain(ch)
}

func TestRunsAreReapedAfterFinish(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second})
	ch, run, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "fake", Prompt: "x", Registry: newRegistry(t, "fake"),
	})
	if err != nil {
		t.Fatal(err)
	}
	drain(ch)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(m.Runs()) == 0 && m.ActiveCount() == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("run %s not reaped: runs=%v active=%d", run.ID, m.Runs(), m.ActiveCount())
}

func TestCrashProducesError(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second})
	reg := newRegistry(t, "crash")

	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "crash", Prompt: "x",
		Env: map[string]string{"TESTAGENT_MODE": "crash"}, Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, errs, _ := drain(ch)
	if len(errs) == 0 {
		t.Fatal("expected an error event for a crashing agent")
	}
}

func TestBadJSONIsSkippedNotFatal(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second})
	reg := newRegistry(t, "bad")

	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "bad", Prompt: "x",
		Env: map[string]string{"TESTAGENT_MODE": "badjson"}, Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, errs, done := drain(ch)
	if len(errs) > 0 {
		t.Fatalf("bad JSON line should be skipped, not error: %v", errs)
	}
	if !done {
		t.Fatal("expected done despite a bad JSON line")
	}
}

func TestUnknownEngineRejected(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: time.Second})
	_, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "nope", Prompt: "x", Registry: engine.NewRegistry(),
	})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestMissingBinaryProducesError(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 5 * time.Second})
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"missing": {Command: "/nonexistent/agent-binary-xyz", Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}

	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "missing", Prompt: "x", Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, errs, _ := drain(ch)
	if len(errs) == 0 {
		t.Fatal("expected error for missing binary")
	}
}

// TestKillAllReapsEveryRun 断言 KillAll 会终止全部 run 并等它们真正退出。
//
// 为什么关键：sidecar 收到 SIGTERM 时若不杀干净就退出，agent 进程会变成
// 孤儿继续运行（白烧 token），且工作目录不会释放。
func TestKillAllReapsEveryRun(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 30 * time.Second, KillGrace: 200 * time.Millisecond})

	// 起 3 个长跑 run（agent 会一直输出直到被杀）
	const n = 3
	for i := 0; i < n; i++ {
		_, _, err := m.Start(context.Background(), StartRequest{
			SessionID: "s" + string(rune('a'+i)), EngineName: "fake",
			Prompt: "sleep", Registry: newRegistry(t, "fake"),
		})
		if err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}

	// 等它们真的跑起来
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && m.ActiveCount() < n {
		time.Sleep(10 * time.Millisecond)
	}
	if got := m.ActiveCount(); got != n {
		t.Fatalf("active = %d, want %d", got, n)
	}

	leaked := m.KillAll(3 * time.Second)
	if leaked != 0 {
		t.Fatalf("leaked %d runs", leaked)
	}

	// KillAll 返回后 run 必须真的从表里消失（finish 已执行）
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m.ActiveCount() == 0 && len(m.Runs()) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("runs not reaped: active=%d runs=%v", m.ActiveCount(), m.Runs())
}

// TestKillAllOnIdleManager 断言没有 run 时 KillAll 不阻塞、不报错。
func TestKillAllOnIdleManager(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second, KillGrace: 100 * time.Millisecond})
	start := time.Now()
	if leaked := m.KillAll(2 * time.Second); leaked != 0 {
		t.Fatalf("leaked = %d, want 0", leaked)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("idle KillAll took %v, should be instant", elapsed)
	}
}

// TestKillAllRespectsBudget 断言总耗时受预算约束，不会无限等待。
//
// 注意：假 agent 对 SIGTERM 响应极快，即使预算很小也可能全部回收，
// 因此这里**不断言 leaked 的具体值**（那取决于 agent 响应速度），
// 只断言「不超预算」这一条不变式 —— 这才是 shutdown 路径真正关心的。
func TestKillAllRespectsBudget(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 30 * time.Second, KillGrace: 5 * time.Second})

	for i := 0; i < 3; i++ {
		if _, _, err := m.Start(context.Background(), StartRequest{
			SessionID: "s" + string(rune('a'+i)), EngineName: "fake",
			Prompt: "sleep", Registry: newRegistry(t, "fake"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond)

	const budget = 10 * time.Millisecond
	start := time.Now()
	leaked := m.KillAll(budget)
	elapsed := time.Since(start)

	// 允许合理调度误差，但必须远小于「无限等待」
	if elapsed > time.Second {
		t.Fatalf("KillAll overran budget: %v (budget %v)", elapsed, budget)
	}
	if leaked < 0 || leaked > 3 {
		t.Fatalf("leaked = %d, want 0..3", leaked)
	}
}

// TestKillAllThenNoRunsRemain 断言 KillAll 之后管理器可以继续使用
// （引用计数已归还，不会永久占用并发配额）。
//
// 这模拟 sidecar 的 shutdown 路径：KillAll → 检查配额已释放。
// 若 release 没执行，重启后并发配额会永久少掉一部分。
func TestKillAllReleasesConcurrencyQuota(t *testing.T) {
	// 配额 3，全部占满后 KillAll，再起 3 个必须成功
	m := newManager(t, Limits{
		TurnTimeout:        30 * time.Second,
		KillGrace:          100 * time.Millisecond,
		MaxConcurrentTotal: 3,
	})

	for i := 0; i < 3; i++ {
		if _, _, err := m.Start(context.Background(), StartRequest{
			SessionID: "s" + string(rune('a'+i)), EngineName: "fake",
			Prompt: "sleep", Registry: newRegistry(t, "fake"),
		}); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}

	// 配额已满，第四个必须被拒
	if _, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s4", EngineName: "fake", Prompt: "x", Registry: newRegistry(t, "fake"),
	}); err == nil {
		t.Fatal("expected concurrency rejection")
	}

	if leaked := m.KillAll(3 * time.Second); leaked != 0 {
		t.Fatalf("leaked %d", leaked)
	}

	// 配额必须已归还
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && m.ActiveCount() != 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := m.ActiveCount(); got != 0 {
		t.Fatalf("active = %d after KillAll, want 0 (quota leaked)", got)
	}

	if _, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s5", EngineName: "fake", Prompt: "x", Registry: newRegistry(t, "fake"),
	}); err != nil {
		t.Fatalf("quota not released after KillAll: %v", err)
	}
}
