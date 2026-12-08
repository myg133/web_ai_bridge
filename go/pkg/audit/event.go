// Package audit 产出并投递管理事件到平台审计链。
//
// # 边界
//
// 本包只负责**管理事件**（谁杀了 run、谁改了上游配置），不负责：
//   - 工具调用 / 对话回合的逐条记录（高频，会打爆平台配额 600/分钟）
//   - 审计链的哈希与校验（平台侧数据库函数完成，见契约 C12）
//   - 审计查询界面（平台提供）
//
// # 为什么走 outbox
//
// 契约 §8.2 要求「业务事务内写 outbox，投递至少一次」。这样：
//   - 业务操作成功但投递失败 → 事件不丢（下次重试）
//   - 投递失败不影响业务操作的结果
//
// 反过来（先投递再提交业务）会在投递成功但提交失败时产生"幽灵事件"。
package audit

import (
	"encoding/json"
	"strings"
	"time"
)

// Event 是一条管理事件。字段对齐契约 §8.1 / §8.4。
type Event struct {
	// EventID 全局唯一，是幂等键。
	//
	// 契约要求：重复投递同一 eventId，平台返回 duplicates 而不重复入链。
	// 因此生成规则必须保证「同一件事重试时 eventId 不变」——
	// 用业务键派生或生成后持久化，不能每次重试重新生成。
	EventID string `json:"eventId"`
	// OccurredAt 是事件发生时刻（UTC）。
	OccurredAt time.Time `json:"occurredAt"`
	// Module 必须等于服务令牌所属应用（"aibridge"）。
	Module string `json:"module"`
	// TenantID 必须与请求上下文一致。
	TenantID string `json:"tenantId"`
	// Actor 是操作者。
	Actor Actor `json:"actor"`
	// Action 用 `<resource>.<verb>`，如 "run.kill"、"config.update"。
	Action string `json:"action"`
	// Resource 是被操作对象。
	Resource Resource `json:"resource"`
	// Result 只允许 "success" / "failure"。
	Result string `json:"result"`
	// ErrorCode 在 Result=failure 时必填。
	ErrorCode string `json:"errorCode,omitempty"`
	// TraceID 用于串联链路。
	TraceID string `json:"traceId,omitempty"`
	// ChangedKeys 是被修改的键名（配置类事件用），上限 200。
	ChangedKeys []string `json:"changedKeys,omitempty"`
	// Before / After 是变更前后快照。**不可含敏感键**。
	Before map[string]any `json:"before,omitempty"`
	After  map[string]any `json:"after,omitempty"`
}

// Actor 是事件操作者。
type Actor struct {
	// Type 是 "user" 或 "system"。
	Type string `json:"type"`
	// UserID 在 Type=user 时填；系统调用用 "system:<job>" 形式放在这里。
	UserID string `json:"userId,omitempty"`
}

// Resource 是被操作对象。
type Resource struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// 结果常量。
const (
	ResultSuccess = "success"
	ResultFailure = "failure"
)

// MaxChangedKeys 是单事件 changedKeys 上限（契约 §8.4）。
const MaxChangedKeys = 200

// MaxBatchSize 是单次 ingest 的批量上限（契约 §5）。
const MaxBatchSize = 100

// sensitiveSubstrings 是契约 §5 定义的敏感键子串（大小写不敏感）。
//
// 命名含 token/password/secret 的字段一律不进 before/after ——
// 平台会整条拒绝（AUDIT_SENSITIVE_PAYLOAD_REJECTED），
// 我们要在**写入 outbox 之前**拦下，否则整条事件白丢。
var sensitiveSubstrings = []string{
	"token",
	"password",
	"secret",
	"authorization",
	"cookie",
	"accesskey",
	"privatekey",
	"credential",
}

// IsSensitiveKey 判断键名是否含敏感子串（大小写不敏感）。
//
// 用子串匹配而非精确匹配：userToken、apiSecret、accessToken 都要命中。
// 宁可误杀（少记一个字段的变更）也不能把凭证写进审计链。
func IsSensitiveKey(key string) bool {
	lower := strings.ToLower(key)
	for _, sub := range sensitiveSubstrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

// SanitizeMap 移除含敏感键的字段，返回被移除的键名。
//
// 只在**顶层**过滤：before/after 是扁平的键值对（契约示例如此），
// 嵌套结构里的敏感键由调用方在构造时避免。若将来需要深过滤，
// 应在这里加递归并补测试，而不是让调用方各自实现。
func SanitizeMap(m map[string]any) (clean map[string]any, removed []string) {
	if m == nil {
		return nil, nil
	}
	clean = make(map[string]any, len(m))
	for k, v := range m {
		if IsSensitiveKey(k) {
			removed = append(removed, k)
			continue
		}
		clean[k] = v
	}
	return clean, removed
}

// Validate 校验事件是否满足平台的硬性要求。
//
// 返回的错误是**本地可判定的**错误（不需要调平台就知道会被拒）。
// 提前校验的价值：避免一条坏事件反复重试到死信。
func (e *Event) Validate() error {
	if e.EventID == "" {
		return errEvent("eventId is required")
	}
	if e.Module == "" {
		return errEvent("module is required")
	}
	if e.TenantID == "" {
		return errEvent("tenantId is required")
	}
	if e.Action == "" {
		return errEvent("action is required")
	}
	if e.Resource.Type == "" || e.Resource.ID == "" {
		return errEvent("resource.type and resource.id are required")
	}
	if e.Result != ResultSuccess && e.Result != ResultFailure {
		return errEvent(`result must be "success" or "failure"`)
	}
	if e.Result == ResultFailure && e.ErrorCode == "" {
		return errEvent("errorCode is required when result=failure")
	}
	if len(e.ChangedKeys) > MaxChangedKeys {
		return errEvent("changedKeys exceeds 200")
	}
	if e.OccurredAt.IsZero() {
		return errEvent("occurredAt is required")
	}
	// actor.type 与 actor.userId 都必填（平台实测要求，缺了返回 422）
	if e.Actor.Type == "" {
		return errEvent("actor.type is required")
	}
	if e.Actor.UserID == "" {
		return errEvent("actor.userId is required (system calls use system:<job>)")
	}
	// 平台要求 traceId 必填（实测 422 "missing field `traceId`"）
	if e.TraceID == "" {
		return errEvent("traceId is required")
	}
	return nil
}

// errEvent 是校验错误。
type errEvent string

func (e errEvent) Error() string { return "audit event invalid: " + string(e) }

// MarshalPayload 把事件序列化为 outbox 里存的 payload。
func (e *Event) MarshalPayload() ([]byte, error) {
	return json.Marshal(e)
}
