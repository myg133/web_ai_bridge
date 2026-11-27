package runmanager

import (
	"bufio"
	"context"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
)

// RunState 是一个 run 的生命周期状态。
type RunState string

const (
	// StateSpawning 表示已创建但进程尚未启动。
	StateSpawning RunState = "spawning"
	// StateRunning 表示进程正在运行。
	StateRunning RunState = "running"
	// StateStopping 表示正在终止（超时/取消）。
	StateStopping RunState = "stopping"
	// StateDone 表示正常结束。
	StateDone RunState = "done"
	// StateFailed 表示失败结束。
	StateFailed RunState = "failed"
)

// Run 表示一次 agent 进程的调用。
type Run struct {
	ID         string
	SessionID  string
	EngineName string
	UserID     string
	StartedAt  time.Time

	parser engine.Parser

	mu     sync.RWMutex
	state  RunState
	pid    int
	cancel context.CancelFunc
	// lastStderr 保留最后一行 stderr（诊断用）。
	lastStderr string
}

// setCancel 记录取消函数，使 KillRun 可以终止该 run。
func (r *Run) setCancel(c context.CancelFunc) {
	r.mu.Lock()
	r.cancel = c
	r.mu.Unlock()
}

// Kill 请求终止该 run。返回 false 表示 run 已结束（无 cancel 可用）。
func (r *Run) Kill() bool {
	r.mu.Lock()
	cancel := r.cancel
	if cancel != nil {
		r.state = StateStopping
	}
	r.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// LastStderr 返回该 run 的最后一行 stderr（诊断用）。
func (r *Run) LastStderr() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastStderr
}

// State 返回当前状态（并发安全）。
func (r *Run) State() RunState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state
}

func (r *Run) setState(s RunState) {
	r.mu.Lock()
	r.state = s
	r.mu.Unlock()
}

// PID 返回进程 PID（未启动时为 0）。
func (r *Run) PID() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.pid
}

// runConfig 是启动一个 run 所需的内部参数。
type runConfig struct {
	argv       []string
	env        []string
	workDir    string
	parser     engine.Parser
	timeout    time.Duration
	killGrace  time.Duration
	maxLines   int
	maxLineLen int
}

// execute 启动进程并把 stdout 解析为事件流写入 out。
//
// 不变式：
//   - 无论成功失败，out 最终会被关闭
//   - 无论成功失败，进程都会被回收（不留僵尸）
//   - panic 不会逃逸（否则带崩 sidecar）
//   - 恰好产生一个终态事件（Done 或 Error），除非下游已关闭
func (r *Run) execute(ctx context.Context, cfg runConfig, out chan<- core.ChatEvent) {
	defer close(out)

	terminalSent := false
	send := func(ev core.ChatEvent) {
		if ev.Type == core.ChatEventDone || ev.Type == core.ChatEventError {
			if terminalSent {
				return
			}
			terminalSent = true
		}
		emitEvent(out, ev)
	}

	defer func() {
		if rec := recover(); rec != nil {
			send(core.ChatEvent{Type: core.ChatEventError, Message: "internal error in runmanager"})
			r.setState(StateFailed)
		}
	}()

	runCtx, cancel := context.WithTimeout(ctx, cfg.timeout)
	defer cancel()
	r.setCancel(cancel)

	cmd := exec.CommandContext(runCtx, cfg.argv[0], cfg.argv[1:]...)
	cmd.Dir = cfg.workDir
	if len(cfg.env) > 0 {
		cmd.Env = append(cmd.Environ(), cfg.env...)
	}
	// 独立进程组，便于连同子进程一起 kill
	setProcessGroup(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		send(core.ChatEvent{Type: core.ChatEventError, Message: "stdout pipe: " + err.Error()})
		r.setState(StateFailed)
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		send(core.ChatEvent{Type: core.ChatEventError, Message: "stderr pipe: " + err.Error()})
		r.setState(StateFailed)
		return
	}

	if err := cmd.Start(); err != nil {
		send(core.ChatEvent{Type: core.ChatEventError, Message: "start agent: " + err.Error()})
		r.setState(StateFailed)
		return
	}

	r.mu.Lock()
	r.pid = cmd.Process.Pid
	r.mu.Unlock()
	r.setState(StateRunning)

	stderrDone := make(chan string, 1)
	go drainStderr(stderr, stderrDone)

	// 读 stdout 并解析。此 goroutine 结束时 stdout 已完全消费。
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), cfg.maxLineLen)

		lineCount := 0
		for sc.Scan() {
			lineCount++
			if lineCount > cfg.maxLines {
				send(core.ChatEvent{
					Type:    core.ChatEventError,
					Message: "agent output exceeded line limit; truncated",
				})
				return
			}
			evs, perr := cfg.parser.Parse(sc.Bytes())
			if perr != nil {
				// 解析失败不中断：agent 可能混入日志行
				continue
			}
			for _, ev := range evs {
				send(ev)
			}
		}
	}()

	<-readDone
	waitErr := cmd.Wait()
	lastStderr := <-stderrDone
	r.mu.Lock()
	r.lastStderr = lastStderr
	r.mu.Unlock()

	// 超时
	if runCtx.Err() == context.DeadlineExceeded {
		killProcessGroup(cmd, cfg.killGrace)
		send(core.ChatEvent{Type: core.ChatEventError, Message: "turn timed out"})
		r.setState(StateFailed)
		return
	}
	// 主动取消（客户端断开 / KillRun）
	if ctx.Err() != nil {
		killProcessGroup(cmd, cfg.killGrace)
		send(core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopCancelled})
		r.setState(StateStopping)
		return
	}
	// 进程异常退出且没发终态事件
	if waitErr != nil && !terminalSent {
		msg := "agent exited with error: " + waitErr.Error()
		if lastStderr != "" {
			msg += "; stderr: " + lastStderr
		}
		send(core.ChatEvent{Type: core.ChatEventError, Message: msg})
		r.setState(StateFailed)
		return
	}
	// 正常退出但没发终态事件：补一个 done，避免回合悬挂
	if !terminalSent {
		send(core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndTurn})
	}
	r.setState(StateDone)
}

// emitEvent 非阻塞投递（下游来不及消费则丢弃），保证 run 不会卡死。
//
// 终态事件同样可能被丢弃 —— 但 out 会在 execute 返回时关闭，
// 调用方的 range 循环因此一定会结束。这比阻塞整个 run 更好。
func emitEvent(out chan<- core.ChatEvent, ev core.ChatEvent) {
	select {
	case out <- ev:
	default:
	}
}

// drainStderr 收集 stderr 的最后一行（用于诊断），其余丢弃。
//
// 必须持续读取，否则 stderr 管道写满会让 agent 阻塞。
func drainStderr(r io.Reader, done chan<- string) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var last string
	for sc.Scan() {
		last = sc.Text()
	}
	done <- last
}
