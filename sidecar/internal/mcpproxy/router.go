package mcpproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Route 描述一个上游 MCP 端点及其暴露给 agent 的工具前缀。
//
// 场景：agent 侧只配置**一个** stdio MCP Server（sidecar mcp-proxy），
// sidecar 把「框架（页面工具）」和「后端业务系统（服务端工具）」平铺开，
// 后端工具加前缀（erp.create_order）以便模型区分影响面。
//
// 为什么统一在 sidecar 收口：若让 agent 直连后端 MCP，后端工具会绕过
// 框架的信任度门禁。收到一个端点后，所有调用都经框架校验。
type Route struct {
	// Name 是上游标识（日志用）。
	Name string
	// URL 是 MCP 端点。
	URL string
	// Prefix 是模型可见的工具名前缀。
	//
	// 空表示该上游是「框架」本身，工具不加前缀 —— 页面工具是
	// read_page / click 这类简短名字，加前缀会破坏既有体验。
	Prefix string
	// Headers 是附加请求头（鉴权）。
	Headers map[string]string
	// Timeout 是单次请求超时，默认 60s。
	Timeout time.Duration
}

// isFramework 判断该路由是否为框架本身（无前缀）。
func (r Route) isFramework() bool { return r.Prefix == "" }

// namespaced 把上游工具名转为模型可见名。
func (r Route) namespaced(tool string) string {
	if r.isFramework() {
		return tool
	}
	return r.Prefix + "." + tool
}

// splitToolName 从模型可见名反查（前缀, 原始名）。
func (r Route) splitToolName(exposed string) (string, bool) {
	if r.isFramework() {
		// 框架工具：只要不是别的前缀形式，就算命中。
		// 具体判定由调用方按「先精确匹配前缀」的顺序处理。
		return exposed, !strings.Contains(exposed, ".")
	}
	p := r.Prefix + "."
	if strings.HasPrefix(exposed, p) {
		return strings.TrimPrefix(exposed, p), true
	}
	return "", false
}

// Router 在多个上游之间路由 MCP 请求。
//
// 与单上游 Proxy 的区别：tools/list 要合并各上游的（加前缀）结果，
// tools/call 要按前缀找到正确的上游。其余方法（initialize 等）转发给框架。
type Router struct {
	cfg    Config
	log    *slog.Logger
	client *httpClientPool

	writeMu sync.Mutex
}

// NewRouter 创建多上游路由。
func NewRouter(cfg Config, log *slog.Logger) *Router {
	c := cfg.HTTPClient
	if c == nil {
		c = defaultHTTPClient()
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = 8 << 20
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Router{
		cfg:    cfg,
		log:    log,
		client: &httpClientPool{client: c},
	}
}

// FrameworkURL 返回框架端点（无前缀的那条路由）。
func (r *Router) frameworkRoute() (Route, bool) {
	for _, rt := range r.cfg.Routes {
		if rt.isFramework() {
			return rt, true
		}
	}
	return Route{}, false
}

// routeFor 按模型可见的工具名找到对应上游。
//
// 匹配顺序很重要：先找带前缀的（更具体），再回退到框架 ——
// 否则后端工具 `erp.click` 会被误路由到框架的 `click`。
func (r *Router) routeFor(toolName string) (Route, string, bool) {
	for _, rt := range r.cfg.Routes {
		if rt.isFramework() {
			continue
		}
		if stripped, ok := rt.splitToolName(toolName); ok {
			return rt, stripped, true
		}
	}
	if fw, ok := r.frameworkRoute(); ok {
		if stripped, hit := fw.splitToolName(toolName); hit {
			return fw, stripped, true
		}
	}
	return Route{}, "", false
}

// Run 是 stdio 主循环。
func (r *Router) Run(in io.Reader) error {
	sc := newLineScanner(in, r.cfg.MaxLineBytes)

	var wg sync.WaitGroup
	for sc.Scan() {
		line := trimCopy(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.handleOne(line)
		}()
	}
	wg.Wait()
	return sc.Err()
}

// handleOne 处理单个 JSON-RPC 请求。
func (r *Router) handleOne(line []byte) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		r.write(rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: codeParseError, Message: "parse error: " + err.Error()},
		})
		return
	}
	if req.Method == "" {
		r.write(rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: codeInvalidRequest, Message: "missing method"},
		})
		return
	}

	var (
		result any
		err    error
	)
	switch req.Method {
	case "tools/list":
		result, err = r.listAllTools()
	case "tools/call":
		result, err = r.callTool(line, req.Params)
	default:
		// 其余方法（initialize / notifications / ping）转发给框架
		result, err = r.forwardToFramework(line)
	}

	// 通知（无 id）：不写响应
	if len(req.ID) == 0 {
		return
	}
	if err != nil {
		r.write(rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: codeUpstreamError, Message: err.Error()},
		})
		return
	}
	r.write(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
}

// listAllTools 合并所有上游的工具表，给非框架上游加前缀。
//
// 单个上游失败不影响其余：某个后端挂了不应让 agent 看不到页面工具。
func (r *Router) listAllTools() (any, error) {
	type toolList struct {
		Tools []map[string]any `json:"tools"`
	}

	var (
		mu  sync.Mutex
		out = make([]map[string]any, 0)
		wg  sync.WaitGroup
	)

	for _, rt := range r.cfg.Routes {
		wg.Add(1)
		go func(rt Route) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), routeTimeout(rt))
			defer cancel()

			tools, err := r.fetchTools(ctx, rt)
			if err != nil {
				r.log.Error("upstream tools/list failed",
					"upstream", rt.Name, "url", rt.URL, "err", err)
				return
			}
			mu.Lock()
			for _, t := range tools {
				name, _ := t["name"].(string)
				if name == "" {
					continue
				}
				t["name"] = rt.namespaced(name)
				out = append(out, t)
			}
			mu.Unlock()
		}(rt)
	}
	wg.Wait()

	return map[string]any{"tools": out}, nil
}

// callTool 把 tools/call 路由到正确的上游，并把工具名还原。
func (r *Router) callTool(original []byte, params json.RawMessage) (any, error) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("decode params: %w", err)
	}

	rt, upstreamName, ok := r.routeFor(p.Name)
	if !ok {
		return nil, fmt.Errorf("unknown tool: %s", p.Name)
	}

	// 还原成上游认识的名字再转发
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{
			"name":      upstreamName,
			"arguments": json.RawMessage(normalizeArgs(p.Arguments)),
		},
	})
	if err != nil {
		return nil, err
	}
	_ = original

	ctx, cancel := context.WithTimeout(context.Background(), routeTimeout(rt))
	defer cancel()
	return r.post(ctx, rt, body)
}

// forwardToFramework 把非 tools 方法转发给框架。
func (r *Router) forwardToFramework(line []byte) (any, error) {
	fw, ok := r.frameworkRoute()
	if !ok {
		return nil, fmt.Errorf("no framework upstream configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), routeTimeout(fw))
	defer cancel()
	return r.post(ctx, fw, line)
}

func routeTimeout(rt Route) time.Duration {
	if rt.Timeout > 0 {
		return rt.Timeout
	}
	return 60 * time.Second
}

func normalizeArgs(args json.RawMessage) json.RawMessage {
	if len(args) == 0 {
		return json.RawMessage("{}")
	}
	return args
}
