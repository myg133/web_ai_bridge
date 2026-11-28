// Package runmanager 管理 agent 进程的生命周期：并发上限、超时、取消、回收。
package runmanager

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
)

// Limits 是并发与时长的约束。
type Limits struct {
	MaxConcurrentTotal     int
	MaxConcurrentPerEngine int
	TurnTimeout            time.Duration
	KillGrace              time.Duration
	MaxOutputLines         int
	MaxLineBytes           int
}

// Manager 持有所有进行中的 run，并施加并发上限。
type Manager struct {
	log    *slog.Logger
	limits Limits

	mu       sync.Mutex
	runs     map[string]*Run
	byEngine map[string]int
	total    int

	seq atomic.Uint64
}

// New 创建 Manager，并为 Limits 填充默认值。
func New(log *slog.Logger, limits Limits) *Manager {
	if limits.MaxConcurrentTotal <= 0 {
		limits.MaxConcurrentTotal = 20
	}
	if limits.MaxConcurrentPerEngine <= 0 {
		limits.MaxConcurrentPerEngine = 10
	}
	if limits.TurnTimeout <= 0 {
		limits.TurnTimeout = 5 * time.Minute
	}
	if limits.KillGrace <= 0 {
		limits.KillGrace = 2 * time.Second
	}
	if limits.MaxOutputLines <= 0 {
		limits.MaxOutputLines = 10000
	}
	if limits.MaxLineBytes <= 0 {
		limits.MaxLineBytes = 1 << 20
	}
	return &Manager{
		log:      log,
		limits:   limits,
		runs:     map[string]*Run{},
		byEngine: map[string]int{},
	}
}

// StartRequest 是一次 run 的输入。
type StartRequest struct {
	SessionID    string
	UserID       string
	EngineName   string
	Prompt       string
	WorkDir      string
	Env          map[string]string
	AgentSession string
	Registry     *engine.Registry
}

// Start 拉起一个 run 并返回其事件流。
//
// 返回 error 表示**无法启动**（并发超限、engine 不存在等）；
// 启动后的失败以事件形式出现在流里。事件流在 run 结束时关闭。
func (m *Manager) Start(ctx context.Context, req StartRequest) (<-chan core.ChatEvent, *Run, error) {
	if req.Registry == nil {
		return nil, nil, fmt.Errorf("registry is required")
	}
	eng, ok := req.Registry.Get(req.EngineName)
	if !ok {
		return nil, nil, fmt.Errorf("unknown engine %q", req.EngineName)
	}

	if err := m.acquire(req.EngineName); err != nil {
		return nil, nil, err
	}

	argv, env, err := eng.Build(engine.TurnInput{
		Prompt:  req.Prompt,
		WorkDir: req.WorkDir,
		Env:     req.Env,
	}, req.AgentSession)
	if err != nil {
		m.release(req.EngineName)
		return nil, nil, fmt.Errorf("build argv: %w", err)
	}

	run := &Run{
		ID:         fmt.Sprintf("run-%d", m.seq.Add(1)),
		SessionID:  req.SessionID,
		EngineName: req.EngineName,
		UserID:     req.UserID,
		StartedAt:  time.Now(),
		parser:     eng.Parser(),
		state:      StateSpawning,
		done:       make(chan struct{}),
	}

	m.mu.Lock()
	m.runs[run.ID] = run
	m.mu.Unlock()

	out := make(chan core.ChatEvent, 64)
	go func() {
		// 双层 recover：run.execute 内部已有，但这里的 defer m.finish
		// 一旦 panic 会让 m.total / byEngine 永久泄漏 ——
		// 表现为并发配额越来越少，最终拒绝所有请求。
		defer func() {
			if rec := recover(); rec != nil {
				m.log.Error("panicked in run goroutine", "run", run.ID, "panic", rec)
			}
		}()
		defer m.finish(run)
		run.execute(ctx, runConfig{
			argv:       argv,
			env:        env,
			workDir:    req.WorkDir,
			parser:     run.parser,
			timeout:    m.limits.TurnTimeout,
			killGrace:  m.limits.KillGrace,
			maxLines:   m.limits.MaxOutputLines,
			maxLineLen: m.limits.MaxLineBytes,
		}, out)
	}()

	return out, run, nil
}

func (m *Manager) acquire(engineName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.total >= m.limits.MaxConcurrentTotal {
		return fmt.Errorf("too many concurrent runs (%d/%d)", m.total, m.limits.MaxConcurrentTotal)
	}
	if m.byEngine[engineName] >= m.limits.MaxConcurrentPerEngine {
		return fmt.Errorf("too many concurrent runs for engine %q (%d/%d)",
			engineName, m.byEngine[engineName], m.limits.MaxConcurrentPerEngine)
	}
	m.total++
	m.byEngine[engineName]++
	return nil
}

func (m *Manager) release(engineName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.total > 0 {
		m.total--
	}
	if m.byEngine[engineName] > 0 {
		m.byEngine[engineName]--
	}
}

func (m *Manager) finish(run *Run) {
	m.mu.Lock()
	delete(m.runs, run.ID)
	m.mu.Unlock()
	m.release(run.EngineName)
}

// RunSnapshot 是一个 run 的只读快照。
type RunSnapshot struct {
	RunID     string
	SessionID string
	Engine    string
	UserID    string
	StartedAt time.Time
	PID       int
	State     string
}

// Runs 返回当前所有 run 的快照（管理面用）。
func (m *Manager) Runs() []RunSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]RunSnapshot, 0, len(m.runs))
	for _, r := range m.runs {
		out = append(out, RunSnapshot{
			RunID:     r.ID,
			SessionID: r.SessionID,
			Engine:    r.EngineName,
			UserID:    r.UserID,
			StartedAt: r.StartedAt,
			PID:       r.PID(),
			State:     string(r.State()),
		})
	}
	return out
}

// ActiveCount 返回当前 run 数。
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.total
}

// KillRun 终止指定 run。返回 false 表示该 run 不存在或已结束。
func (m *Manager) KillRun(runID string) (bool, string) {
	m.mu.Lock()
	run, ok := m.runs[runID]
	m.mu.Unlock()
	if !ok {
		return false, "run not found: " + runID
	}
	if !run.Kill() {
		return false, "run already finished: " + runID
	}
	return true, "killed"
}

// KillAll 终止全部 run 并等待它们真正退出，返回未能回收的数量。
//
// 用于 sidecar 自身退出：必须先杀干净再退出，否则 agent 进程会成为孤儿
// 继续运行（白烧 token），且工作目录不会释放。
//
// 等待上限是 grace + 余量：killProcessGroup 内部已按 killGrace 宽限，
// 这里只多等一点，避免进程在宽限期结束前被判定为「没回收」。
func (m *Manager) KillAll(grace time.Duration) int {
	m.mu.Lock()
	runs := make([]*Run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()

	for _, r := range runs {
		r.Kill()
	}

	leaked := 0
	// 每轮按剩余预算等待，总预算 grace；超时仍未退出的计入 leaked。
	deadline := time.Now().Add(grace)
	for _, r := range runs {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			remaining = 0
		}
		if !r.waitDone(remaining) {
			leaked++
		}
	}
	return leaked
}

// Limits 返回当前限制（管理面回显用）。
func (m *Manager) CurrentLimits() Limits {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.limits
}

// UpdateLimits 运行时调整限制，返回应用后的值。
//
// 只影响**后续**新建的 run：已在运行的 run 沿用启动时的超时。
// 并发上限降低不会杀掉现有 run，只会拒绝新的。
func (m *Manager) UpdateLimits(next LimitsPatch) Limits {
	m.mu.Lock()
	defer m.mu.Unlock()
	if next.MaxConcurrentTotal != nil && *next.MaxConcurrentTotal > 0 {
		m.limits.MaxConcurrentTotal = *next.MaxConcurrentTotal
	}
	if next.MaxConcurrentPerEngine != nil && *next.MaxConcurrentPerEngine > 0 {
		m.limits.MaxConcurrentPerEngine = *next.MaxConcurrentPerEngine
	}
	if next.TurnTimeoutSec != nil && *next.TurnTimeoutSec > 0 {
		m.limits.TurnTimeout = time.Duration(*next.TurnTimeoutSec) * time.Second
	}
	return m.limits
}

// LimitsPatch 是 UpdateLimits 的输入（nil 表示不修改）。
type LimitsPatch struct {
	MaxConcurrentTotal     *int
	MaxConcurrentPerEngine *int
	TurnTimeoutSec         *int
}

// RunByID 返回指定 run 的快照。
func (m *Manager) RunByID(runID string) (RunSnapshot, bool) {
	m.mu.Lock()
	run, ok := m.runs[runID]
	m.mu.Unlock()
	if !ok {
		return RunSnapshot{}, false
	}
	return RunSnapshot{
		RunID:     run.ID,
		SessionID: run.SessionID,
		Engine:    run.EngineName,
		UserID:    run.UserID,
		StartedAt: run.StartedAt,
		PID:       run.PID(),
		State:     string(run.State()),
	}, true
}

// RunsForSession 返回指定会话的 run 快照（sessionID 为空时返回全部）。
func (m *Manager) RunsForSession(sessionID string) []RunSnapshot {
	all := m.Runs()
	if sessionID == "" {
		return all
	}
	out := all[:0]
	for _, r := range all {
		if r.SessionID == sessionID {
			out = append(out, r)
		}
	}
	return out
}

// ActiveSessions 返回当前有活动 run 的会话 id 集合。
//
// 供目录清理判断「这个会话正在用，不能删」。
func (m *Manager) ActiveSessions() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]bool, len(m.runs))
	for _, r := range m.runs {
		out[r.SessionID] = true
	}
	return out
}
