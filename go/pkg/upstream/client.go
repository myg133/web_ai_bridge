// Package upstream 把外部 MCP 端点的工具聚合进框架。
//
// 为什么需要：后端业务系统的 MCP 端点（ERP / 客服 / 订单服务）必须
// 同样受信任度门禁约束。若让 agent 直连这些端点，order.create 就能
// 绕过用户授权 —— 那正是框架存在的意义。
//
// 做法：启动时拉取上游 tools/list，按前缀注册成 ScopeServer 工具，
// Handler 转发到上游 tools/call。模型因此只看到**一份**工具表。
package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// Spec 描述一个上游 MCP 端点。
type Spec struct {
	// Name 是该上游的标识，用于日志与冲突诊断。
	Name string `json:"name,omitempty"`
	// URL 是 MCP 端点（Streamable HTTP，JSON-RPC over POST）。
	URL string `json:"url,omitempty"`
	// Prefix 是模型可见的工具名前缀，默认取 Name。
	//
	// 例：Prefix="erp" 时上游工具 create_order 暴露为 erp.create_order。
	// 为什么要前缀：多个上游可能有同名工具，且前缀让模型能从名字判断
	// 「这个操作影响哪个系统」。
	Prefix string `json:"prefix,omitempty"`
	// TrustCap 是该上游的信任度门槛（下限抬升）。
	//
	// 语义：这个上游被授权的最小信任度。上游工具自报 guide 时，
	// 若 TrustCap 为 assist，则该工具在 guide 档不可用 ——
	// 因为站点认为「这个后端服务整体只应在 assist 以上被使用」。
	//
	// 只抬高不降低：TrustCap 不会让 act 工具变成 guide。
	// 0 表示不额外限制。
	TrustCap core.TrustLevel `json:"trustCap,omitempty"`
	// DefaultMinTrust 是上游未声明 minTrust 时使用的值。
	// 0 表示 core.TrustAct（服务端工具默认最严格）。
	DefaultMinTrust core.TrustLevel `json:"defaultMinTrust,omitempty"`
	// Timeout 是单次 tools/call 的超时，默认 30s。
	Timeout time.Duration `json:"timeout,omitempty"`
	// Headers 是附加请求头（鉴权等）。
	Headers map[string]string `json:"headers,omitempty"`
}

// metaMinTrustKey 是上游在工具 _meta 里声明最低信任度的键。
//
// 选择 `_meta` 而非顶层字段：MCP 规范把 `_meta` 留给实现私有的
// 扩展元数据，不污染标准字段，且多数 MCP SDK 都允许透传。
const metaMinTrustKey = "aiBridge/minTrust"

// upstreamTool 是上游 tools/list 返回的工具描述。
type upstreamTool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	Annotations *struct {
		ReadOnlyHint    bool `json:"readOnlyHint,omitempty"`
		DestructiveHint bool `json:"destructiveHint,omitempty"`
		IdempotentHint  bool `json:"idempotentHint,omitempty"`
	} `json:"annotations,omitempty"`
	Meta map[string]any `json:"_meta,omitempty"`
}

// Sync 从上游拉取工具表并注册到框架。
//
// 返回成功注册的数量。单个上游失败不影响其他上游 —— 但会记录错误，
// 因为「工具静默消失」是最难排查的故障。
func Sync(ctx context.Context, log *slog.Logger, reg *core.Registry, specs []Spec) map[string]int {
	counts := make(map[string]int, len(specs))
	for _, spec := range specs {
		n, err := syncOne(ctx, log, reg, spec)
		if err != nil {
			log.Error("upstream mcp sync failed",
				"upstream", spec.Name, "url", spec.URL, "err", err)
			continue
		}
		counts[spec.Name] = n
		log.Info("upstream mcp synced", "upstream", spec.Name, "tools", n, "prefix", prefixOf(spec))
	}
	return counts
}

// Resync 在运行期刷新某个上游（供 tools/list_changed 或定时任务调用）。
//
// 已注册的旧工具会先被移除 —— 上游删掉的工具不能继续出现在模型的手里。
func Resync(ctx context.Context, log *slog.Logger, reg *core.Registry, spec Spec) (int, error) {
	reg.RemoveServerToolsWithPrefix(prefixOf(spec))
	return syncOne(ctx, log, reg, spec)
}

func prefixOf(spec Spec) string {
	if spec.Prefix != "" {
		return spec.Prefix
	}
	return spec.Name
}

func syncOne(ctx context.Context, log *slog.Logger, reg *core.Registry, spec Spec) (int, error) {
	tools, err := listTools(ctx, log, spec)
	if err != nil {
		return 0, err
	}

	prefix := prefixOf(spec)
	n := 0
	for _, t := range tools {
		if t.Name == "" {
			continue
		}
		spec := spec // 捕获副本，避免循环变量在闭包里被改
		toolName := t.Name
		exposed := prefix + "." + toolName

		ts := &core.ToolSpec{
			Name:        exposed,
			Title:       t.Title,
			Description: descriptionFor(spec, t),
			Scope:       core.ScopeServer,
			InputSchema: t.InputSchema,
			MinTrust:    resolveMinTrust(spec, t),
			Handler:     forwardHandler(spec, toolName),
		}
		if t.Annotations != nil {
			ts.Annotations = &core.Annotations{
				ReadOnlyHint:    t.Annotations.ReadOnlyHint,
				DestructiveHint: t.Annotations.DestructiveHint,
				IdempotentHint:  t.Annotations.IdempotentHint,
			}
		}
		if err := reg.RegisterServerTool(ts); err != nil {
			// 同名工具已存在（两次 sync、或与进程内工具冲突）
			log.Warn("upstream tool not registered",
				"upstream", spec.Name, "tool", exposed, "err", err)
			continue
		}
		n++
	}
	return n, nil
}

// descriptionFor 给上游工具的描述补上来源，便于模型判断影响面。
func descriptionFor(spec Spec, t upstreamTool) string {
	desc := t.Description
	if desc == "" {
		desc = t.Name
	}
	return fmt.Sprintf("%s【来源：%s 后端服务】", desc, spec.Name)
}

// resolveMinTrust 决定上游工具的最低信任度。
//
// 优先级：
//  1. 上游在 _meta 里显式声明（最准确）
//  2. 配置的 DefaultMinTrust
//  3. core.TrustAct（服务端工具默认最严格）
//
// 最后统一与 TrustCap 取 min —— 配置可以**收紧**上游的自报值。
func resolveMinTrust(spec Spec, t upstreamTool) core.TrustLevel {
	declared := core.TrustLevel(0)
	if t.Meta != nil {
		if raw, ok := t.Meta[metaMinTrustKey]; ok {
			if lv, err := core.ParseTrustJSON(mustJSON(raw)); err == nil {
				declared = lv
			}
		}
	}
	if declared == 0 {
		if spec.DefaultMinTrust != 0 {
			declared = spec.DefaultMinTrust.Clamp()
		} else {
			declared = core.TrustAct
		}
	}
	declared = declared.Clamp()
	// 只抬高上下限：TrustCap 是「此上游被授权的最小信任度」
	//	—— 上游声称 guide 但上游整体需 assist 才能用时，工具应提升到 assist。
	// 反过来不降低：cap 不是放宽许可，act 工具不会因此变成 guide。
	if cap := spec.TrustCap.Clamp(); cap != 0 && declared < cap {
		return cap
	}
	return declared
}

// forwardHandler 生成把调用转发到上游的 Handler。
//
// 注意：信任度校验已在 Executor 里完成（服务端工具同样受约束），
// 这里不再重复判断 —— 否则会出现两处规则不一致的隐患。
func forwardHandler(spec Spec, upstreamName string) core.Handler {
	return func(ctx context.Context, args json.RawMessage, tc *core.ToolCtx) core.ToolResult {
		timeout := spec.Timeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		res, err := callTool(cctx, spec, upstreamName, args)
		if err != nil {
			return core.Fail(core.ErrToolError,
				fmt.Sprintf("upstream %s call failed: %v", spec.Name, err), true)
		}
		return res
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// ---- HTTP 传输 ----

var httpClients sync.Map // 复用 client，避免每次调用都新建连接池

func clientFor(spec Spec) *http.Client {
	if c, ok := httpClients.Load(spec.URL); ok {
		return c.(*http.Client)
	}
	c := &http.Client{Timeout: 0} // 超时由 context 控制
	actual, _ := httpClients.LoadOrStore(spec.URL, c)
	return actual.(*http.Client)
}

// rpcResult 是 JSON-RPC 响应里的 result 字段。
type rpcResult struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    any    `json:"data,omitempty"`
	} `json:"error"`
}

// doRPC 发一次 JSON-RPC 请求，返回 result 原始负载。
//
// 兼容两种响应形态：
//   - application/json：单条响应
//   - text/event-stream：MCP Streamable HTTP，事件里是响应
func doRPC(ctx context.Context, spec Spec, payload []byte) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, spec.URL, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range spec.Headers {
		req.Header.Set(k, v)
	}

	resp, err := clientFor(spec).Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("upstream returned %d: %s", resp.StatusCode, strings.TrimSpace(string(detail)))
	}

	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		var out json.RawMessage
		readErr := core.ReadSSE(resp.Body, func(payload []byte) error {
			var r rpcResult
			if err := json.Unmarshal(payload, &r); err != nil {
				return nil // 非响应事件（通知）忽略
			}
			if r.Error != nil {
				return fmt.Errorf("upstream error %d: %s", r.Error.Code, r.Error.Message)
			}
			if len(r.Result) > 0 {
				out = r.Result
			}
			return nil
		})
		if readErr != nil {
			return nil, readErr
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("upstream stream ended without result")
		}
		return out, nil
	}

	var r rpcResult
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if r.Error != nil {
		return nil, fmt.Errorf("upstream error %d: %s", r.Error.Code, r.Error.Message)
	}
	return r.Result, nil
}

func listTools(ctx context.Context, log *slog.Logger, spec Spec) ([]upstreamTool, error) {
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	if err != nil {
		return nil, err
	}
	raw, err := doRPC(ctx, spec, payload)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Tools []upstreamTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("decode tools/list: %w", err)
	}
	if parsed.Tools == nil {
		// 空工具表是合法状态，但记一条日志便于排查「配置错了端点」
		log.Warn("upstream returned no tools", "upstream", spec.Name, "url", spec.URL)
	}
	return parsed.Tools, nil
}

func callTool(ctx context.Context, spec Spec, name string, args json.RawMessage) (core.ToolResult, error) {
	argument := args
	if len(argument) == 0 {
		argument = json.RawMessage("{}")
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": json.RawMessage(argument)},
	})
	if err != nil {
		return core.ToolResult{}, err
	}
	raw, err := doRPC(ctx, spec, body)
	if err != nil {
		return core.ToolResult{}, err
	}

	// MCP tools/call 结果是 { content: [...], isError: bool }。
	// 直接透传可让模型看到上游返回的富内容（文本、图片等）。
	var parsed struct {
		Content []map[string]any `json:"content"`
		IsError bool             `json:"isError,omitempty"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return core.Fail(core.ErrToolError, "decode upstream tool result: "+err.Error(), true), nil
	}
	if parsed.IsError {
		return core.Fail(core.ErrToolError, contentText(parsed.Content), true), nil
	}
	if len(parsed.Content) == 0 {
		return core.OKResult(nil), nil
	}
	return core.OKResult(map[string]any{"content": parsed.Content}), nil
}

// contentText 把 MCP content 数组里的文本拼起来（错误消息用）。
func contentText(content []map[string]any) string {
	var b strings.Builder
	for _, c := range content {
		if s, ok := c["text"].(string); ok {
			b.WriteString(s)
		}
	}
	if b.Len() == 0 {
		return "upstream returned an error"
	}
	return b.String()
}
