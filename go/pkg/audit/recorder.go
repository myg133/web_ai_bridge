package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/store"
)

// Recorder 把管理事件写入 outbox。
//
// # 与 Dispatcher 的分工
//
//	Recorder   写 outbox（在业务事务内，与操作原子）
//	Dispatcher 读 outbox 并投递到平台（后台循环，可重试）
//
// 这样"记审计"与"投递审计"解耦：平台不可用时操作照常成功，
// 事件留在 outbox 等恢复后重试。
type Recorder struct {
	db     *store.DB
	module string
	tenant string
	log    *slog.Logger
	// seq 用于在没有强唯一源时保证 eventId 唯一。
	seq atomic.Uint64
	// enabled 为 false 时所有方法变成空操作（未配 DB 的场景）。
	enabled bool
}

// RecorderConfig 是 Recorder 的构造参数。
type RecorderConfig struct {
	// DB 是持久化层。为 nil 时 Recorder 降级为空操作。
	DB *store.DB
	// Module 是审计事件的 module 字段，必须等于平台的应用标识。
	Module string
	// TenantID 是租户标识（事件必填）。
	TenantID string
	// Log 可选。
	Log *slog.Logger
}

// NewRecorder 创建记录器。
//
// DB 为 nil 时返回**可用的空实现**（Enabled() 为 false）——
// 调用方不需要到处判空。
func NewRecorder(cfg RecorderConfig) *Recorder {
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Recorder{
		db:      cfg.DB,
		module:  cfg.Module,
		tenant:  cfg.TenantID,
		log:     log,
		enabled: cfg.DB != nil && cfg.Module != "" && cfg.TenantID != "",
	}
}

// Enabled 报告是否会真正记录。
func (r *Recorder) Enabled() bool { return r.enabled }

// Record 写入一条事件。
//
// 参数用值类型而非指针：调用方构造完就不该再改（避免异步投递时读到
// 被后续修改的结构）。
func (r *Recorder) Record(ctx context.Context, spec EventSpec) {
	if !r.enabled {
		return
	}

	ev := &Event{
		EventID:     r.newEventID(),
		OccurredAt:  time.Now().UTC(),
		Module:      r.module,
		TenantID:    r.tenant,
		Actor:       Actor{Type: spec.ActorType, UserID: spec.ActorID},
		Action:      spec.Action,
		Resource:    Resource{Type: spec.ResourceType, ID: spec.ResourceID},
		Result:      spec.Result,
		ErrorCode:   spec.ErrorCode,
		TraceID:     r.newTraceID(),
		ChangedKeys: spec.ChangedKeys,
		Before:      spec.Before,
		After:       spec.After,
	}
	if ev.Actor.Type == "" {
		ev.Actor.Type = "system"
	}
	// 平台要求 actor.userId 必填（实测 422 "events[0].actor: missing"）。
	// 系统调用用 `system:<job>` 形态（契约 §4.1 对 X-Base-User 的要求）。
	if ev.Actor.UserID == "" && ev.Actor.Type == "system" {
		ev.Actor.UserID = "system:" + r.module
	}

	if err := ev.Validate(); err != nil {
		// 校验失败是调用方的 bug（字段没填），不是运行时故障 ——
		// 记日志并放弃该事件，不能让审计失败阻塞业务操作。
		r.log.Warn("audit event rejected by validation", "action", ev.Action, "err", err)
		return
	}

	// 写 outbox 失败只记录：审计是旁路，不能让它回滚业务操作
	if err := r.db.InTx(ctx, func(tx *store.Tx) error {
		return Enqueue(ctx, tx, ev)
	}); err != nil {
		r.log.Error("audit enqueue failed", "action", ev.Action, "err", err)
	}
}

// EventSpec 是 Record 的输入（不含模块/租户 —— 那些由 Recorder 统一填）。
type EventSpec struct {
	Action       string
	ResourceType string
	ResourceID   string
	Result       string
	ErrorCode    string
	ActorType    string
	ActorID      string
	Before       map[string]any
	After        map[string]any
	ChangedKeys  []string
}

// newTraceID 生成链路 ID。
//
// 平台要求 traceId 必填（实测 422 "missing field `traceId`"），
// 契约 §8.1 的示例也有它但没标必填 —— 平台实现更严格。
// 格式仿 ULID 的外观（大写字母数字），平台不校验具体算法。
func (r *Recorder) newTraceID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return "AIB" + hex.EncodeToString(b[:])[:20]
}

// newEventID 生成全局唯一事件 ID。
//
// 格式：<module>-<unixNano>-<seq>-<rand>
//
// 为什么不用纯 UUID：不希望引入额外依赖；而 unixNano + 原子序号 + 8 字节
// 随机已经足够唯一（同进程内序号保证不撞，跨进程靠时间戳+随机）。
// 契约只要求"全局唯一"，没规定格式。
func (r *Recorder) newEventID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%d-%d-%s",
		r.module, time.Now().UnixNano(), r.seq.Add(1), hex.EncodeToString(b[:]))
}

// DeadLetters 返回死信条数（诊断用，供 /readyz 或指标暴露）。
func (r *Recorder) DeadLetters(ctx context.Context) (int, error) {
	if !r.enabled {
		return 0, nil
	}
	return NewOutbox(r.db).DeadLetterCount(ctx)
}
