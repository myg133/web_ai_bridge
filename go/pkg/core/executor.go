package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// DefaultTimeout 是页面工具的默认执行超时。
const DefaultTimeout = 30 * time.Second

// SessionStore 提供会话查询。由 server 层实现。
type SessionStore interface {
	Session(sessionID string) (*ConversationSession, bool)
}

// Executor 是唯一的工具执行入口。它不认识 MCP、不认识 WebSocket。
type Executor struct {
	catalog *Catalog
	store   SessionStore
	tr      Transport
	timeout time.Duration

	mu      sync.Mutex
	pending map[string]chan ToolResult
}

// NewExecutor 创建执行器。
func NewExecutor(catalog *Catalog, store SessionStore, tr Transport, timeout time.Duration) *Executor {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Executor{
		catalog: catalog,
		store:   store,
		tr:      tr,
		timeout: timeout,
		pending: map[string]chan ToolResult{},
	}
}

// InvokeOptions 是调用的可选参数。
type InvokeOptions struct {
	// PageID 指定目标页面；为空时由暴露的工具表唯一确定。
	PageID string
}

// Invoke 执行一次工具调用。无论成功失败都返回 ToolResult，绝不返回 error。
func (e *Executor) Invoke(ctx context.Context, sessionID, exposedName string, args json.RawMessage, opt InvokeOptions) ToolResult {
	sess, ok := e.store.Session(sessionID)
	if !ok {
		return Fail(ErrPageGone, "session not found: "+sessionID, true)
	}
	tools := e.catalog.Expose(sess)

	var target *ExposedTool
	for i := range tools {
		if tools[i].ToolName == exposedName {
			target = &tools[i]
			break
		}
	}
	if target == nil {
		return Fail(ErrInvalidTool, "tool not found: "+exposedName, false)
	}

	// 信任度校验：这是安全边界的关键点。
	//
	// 必须在**任何**执行之前拦截 —— 服务端工具和页面工具一视同仁，
	// 否则「信任度只能拦住页面点击」这个假设会让服务端副作用漏网。
	if need := target.Spec.EffectiveMinTrust(); !sess.TrustLevel.Allows(need) {
		return Fail(ErrTrustInsufficient,
			fmt.Sprintf("tool %q requires trust level %q, but this session allows %q",
				exposedName, need.String(), sess.TrustLevel.Clamp().String()),
			true) // 可重试：用户提升信任度后再试应当成功
	}

	if target.Scope == ScopeServer {
		if target.Spec.Handler == nil {
			return Fail(ErrToolError, "server tool has no handler: "+exposedName, false)
		}
		tc := &ToolCtx{
			SessionID:   sessionID,
			SiteID:      target.SiteID,
			UserID:      target.UserID,
			PageID:      target.PageID,
			Credentials: target.Credentials,
		}
		return target.Spec.Handler(ctx, args, tc)
	}

	pageID := target.PageID
	if opt.PageID != "" && opt.PageID != pageID {
		return Fail(ErrInvalidTool, "tool "+exposedName+" is not available on page "+opt.PageID, false)
	}

	timeout := e.timeout
	if target.Spec.TimeoutMs > 0 {
		timeout = time.Duration(target.Spec.TimeoutMs) * time.Millisecond
	}

	ch := make(chan ToolResult, 1)
	invokeID := NewID()
	e.mu.Lock()
	e.pending[invokeID] = ch
	e.mu.Unlock()

	err := e.tr.Send(pageID, InvokeRequest{
		InvokeID:    invokeID,
		PageID:      pageID,
		Name:        target.Spec.Name,
		Args:        args,
		Credentials: target.Credentials,
		TimeoutMs:   int(timeout / time.Millisecond),
	})
	if err != nil {
		e.removePending(invokeID)
		return Fail(ErrPageGone, "failed to dispatch tool call: "+err.Error(), true)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res
	case <-timer.C:
		e.removePending(invokeID)
		return Fail(ErrTimeout, "tool call timed out after "+timeout.String(), true)
	case <-ctx.Done():
		e.removePending(invokeID)
		return Fail(ErrUserCancelled, "tool call cancelled", false)
	}
}

// Deliver 投递浏览器回传的工具执行结果。返回 false 表示该调用已超时或已取消。
func (e *Executor) Deliver(invokeID string, res ToolResult) bool {
	e.mu.Lock()
	ch, ok := e.pending[invokeID]
	if ok {
		delete(e.pending, invokeID)
	}
	e.mu.Unlock()
	if !ok {
		return false
	}
	ch <- res
	return true
}

func (e *Executor) removePending(invokeID string) {
	e.mu.Lock()
	delete(e.pending, invokeID)
	e.mu.Unlock()
}

// NewID 生成一个随机的 128 位十六进制标识。
func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(b)
}
