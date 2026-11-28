// Package mcpproxy 把一个 stdio 上的 MCP Server 透明转发到上游 HTTP MCP 端点。
//
// 为什么需要它：外部 agent（pi/codex）需要 stdio MCP，而框架只暴露 HTTP。
// 代理让 agent 无需知道框架的存在。
//
// 设计要点：
//   - 透明转发：不解释方法语义，initialize/tools/list/tools/call 原样转发
//   - 并发：每个请求一个 goroutine；响应按到达顺序写回（MCP 客户端按 id 匹配）
//   - 通知（无 id）：转发后不等待响应
//   - 永不因单个请求失败而退出：错误以 JSON-RPC error 返回
package mcpproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// 标准 JSON-RPC 错误码。
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeInternalError  = -32603
	codeUpstreamError  = -32603
)

// Config 是代理的配置。
type Config struct {
	// UpstreamURL 是框架的 MCP 端点，如 http://framework/mcp/<sessionId>。
	//
	// 单上游模式下用它；多上游模式（Router）用 Routes。
	UpstreamURL string
	// Routes 是多上游配置。非空时启用 Router，UpstreamURL 被忽略。
	//
	// 为什么要多上游：后端业务系统的 MCP 工具必须和页面工具一起
	// 出现在 agent 的同一份工具表里，且经框架统一校验信任度。
	Routes []Route
	// Stdout 是写 JSON-RPC 响应的地方（通常是 os.Stdout）。
	Stdout io.Writer
	// HTTPClient 可选，默认 60s 超时。
	HTTPClient *http.Client
	// MaxLineBytes 是单行上限，默认 8 MiB。
	MaxLineBytes int
	// Log 是可选日志（默认丢弃）。
	Log *slog.Logger
}

// Proxy 是 stdio ⇄ HTTP 的 MCP 转发器。
type Proxy struct {
	cfg    Config
	client *http.Client

	writeMu sync.Mutex
}

// New 创建代理。
func New(cfg Config) *Proxy {
	c := cfg.HTTPClient
	if c == nil {
		c = &http.Client{Timeout: 60 * time.Second}
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = 8 << 20
	}
	return &Proxy{cfg: cfg, client: c}
}

// rpcRequest 是入站请求（保留原始 id 的 JSON 表示）。
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// rpcResponse 是出站响应。
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Run 从 r 读 JSONL 请求直到 EOF。
//
// 返回 nil 表示正常结束（stdin 关闭）。
func (p *Proxy) Run(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), p.cfg.MaxLineBytes)

	var wg sync.WaitGroup
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		// 复制一份，因为 Scanner 的缓冲会被复用
		payload := make([]byte, len(line))
		copy(payload, line)

		wg.Add(1)
		go func() {
			defer wg.Done()
			p.handleOne(payload)
		}()
	}
	wg.Wait()
	return sc.Err()
}

// handleOne 处理单个请求并写回响应。
func (p *Proxy) handleOne(line []byte) {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		p.write(rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: codeParseError, Message: "parse error: " + err.Error()},
		})
		return
	}
	if req.Method == "" {
		p.write(rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: codeInvalidRequest, Message: "missing method"},
		})
		return
	}

	result, fwdErr := p.forward(line)

	// 通知（无 id）：不写响应
	if len(req.ID) == 0 {
		return
	}

	if fwdErr != nil {
		p.write(rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: codeUpstreamError, Message: fwdErr.Error()},
		})
		return
	}
	p.write(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
}

// forward 把原始请求体转发到上游并解析 result。
func (p *Proxy) forward(body []byte) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.UpstreamURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")

	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("upstream request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("upstream returned %d: %s", resp.StatusCode, bytes.TrimSpace(detail))
	}

	var parsed struct {
		Result any       `json:"result"`
		Error  *rpcError `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode upstream response: %w", err)
	}
	if parsed.Error != nil {
		return nil, fmt.Errorf("upstream error %d: %s", parsed.Error.Code, parsed.Error.Message)
	}
	return parsed.Result, nil
}

// write 串行化对 Stdout 的写入（一条一行）。
func (p *Proxy) write(resp rpcResponse) {
	b, err := json.Marshal(resp)
	if err != nil {
		b, _ = json.Marshal(rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: codeInternalError, Message: "internal marshal error"},
		})
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, _ = p.cfg.Stdout.Write(append(b, '\n'))
}

// ListenNotifications 订阅上游 SSE 流，把服务端推送的通知转发到 stdout。
//
// 为什么必须做：框架在工具表变化时（如信任度调整）会推送
// notifications/tools/list_changed。若不转发，agent 会一直持有旧的
// 工具列表 —— 表现为「切到 act 档也调不到 click」。
//
// 该方法在独立 goroutine 中运行，失败不致命（只记录）。
func (p *Proxy) ListenNotifications(ctx context.Context) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.UpstreamURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := p.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), p.cfg.MaxLineBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		if len(payload) == 0 {
			continue
		}
		// 原样转发：这是 JSON-RPC 通知（无 id），agent 侧会自己处理
		p.writeRaw(payload)
	}
}

// writeRaw 把原始 JSON 写一行到 stdout（供通知转发）。
func (p *Proxy) writeRaw(payload []byte) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, _ = p.cfg.Stdout.Write(append(payload, '\n'))
}
