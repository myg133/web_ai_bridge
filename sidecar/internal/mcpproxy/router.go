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

// Route 描述一个上游 MCP 端点。
//
// 场景：agent 侧只配置**一个** stdio MCP Server（sidecar mcp-proxy），
// 由 sidecar 把调用路由到正确的上游。
//
// 设计要点（踩过的坑）：sidecar **不做工具表合并**。
//
// 曾经尝试让 sidecar 自己拉各上游 tools/list 再合并 —— 结果 guide 档
// 能调 act 级的后端工具，因为 sidecar 不知道会话信任度，拉的是上游全量表。
// 信任度门禁只存在于框架，因此工具表必须由框架统一出，sidecar 只做
// 「把 tools/call 按前缀送回框架」的纯路由。
//
// 后端工具经框架聚合（见 go/pkg/upstream）后，前缀已由框架加好，
// sidecar 只看到框架那一份表 —— 所见即所得。
type Route struct {
	// Name 是上游标识（日志用）。
	Name string
	// URL 是 MCP 端点。
	URL string
	// Prefix 是该上游工具名前缀（仅用于诊断日志）。
	// 实际的 tools/call 分流由框架内部完成 —— sidecar 不做工具表合并。
	Prefix string
	// Headers 是附加请求头（鉴权）。
	Headers map[string]string
	// Timeout 是单次请求超时，默认 60s。
	Timeout time.Duration
}

// Router 把 stdio 的 MCP 请求转发给框架。
//
// 名字保留 Router 而非 Proxy：配置上支持多上游（便于将来做
// 「故障时切备用框架」这类策略），但**工具表只有一个来源**（框架）。
type Router struct {
	cfg    Config
	log    *slog.Logger
	client *httpClientPool

	writeMu sync.Mutex
}

// NewRouter 创建路由。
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
	return &Router{cfg: cfg, log: log, client: &httpClientPool{client: c}}
}

// upstreamRoute 返回实际接收请求的上游。
//
// 优先 --upstream（框架）；没有则取第一条非空 URL 的 route。
func (r *Router) upstreamRoute() (Route, bool) {
	if r.cfg.UpstreamURL != "" {
		return Route{Name: "framework", URL: r.cfg.UpstreamURL, Timeout: 60 * time.Second}, true
	}
	for _, rt := range r.cfg.Routes {
		if rt.URL != "" {
			return rt, true
		}
	}
	return Route{}, false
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

// handleOne 处理单个 JSON-RPC 请求并原样转发给框架。
//
// 「原样转发」是刻意设计：不做任何工具名改写或工具表合并。
// 框架已经是唯一权威 —— 它知道会话信任度、做过过滤、加好了前缀。
// sidecar 在这里做第二套逻辑只会制造不一致（实测导致信任度越权）。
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

	result, fwdErr := r.forward(line)

	// 通知（无 id）：不写响应
	if len(req.ID) == 0 {
		return
	}
	if fwdErr != nil {
		r.write(rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: codeUpstreamError, Message: fwdErr.Error()},
		})
		return
	}
	r.write(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
}

// forward 转发到框架并解析 result。
func (r *Router) forward(body []byte) (any, error) {
	rt, ok := r.upstreamRoute()
	if !ok {
		return nil, fmt.Errorf("no upstream configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), routeTimeout(rt))
	defer cancel()
	return r.post(ctx, rt, body)
}

func routeTimeout(rt Route) time.Duration {
	if rt.Timeout > 0 {
		return rt.Timeout
	}
	return 60 * time.Second
}

// requirePrefix 供将来做「按前缀分流到不同框架」时使用（当前不用）。
func requirePrefix(name, prefix string) bool {
	return prefix != "" && strings.HasPrefix(name, prefix+".")
}
