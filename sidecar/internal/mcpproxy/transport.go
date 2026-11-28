package mcpproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// httpClientPool 复用 HTTP client（Router 用）。
type httpClientPool struct {
	client *http.Client
}

func defaultHTTPClient() *http.Client {
	return &http.Client{}
}

func newLineScanner(r io.Reader, maxLineBytes int) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	return sc
}

// trimCopy 复制一行并去空白（Scanner 的缓冲会复用）。
func trimCopy(b []byte) []byte {
	line := bytes.TrimSpace(b)
	out := make([]byte, len(line))
	copy(out, line)
	return out
}

// post 向指定上游发一次 JSON-RPC，返回 result。
//
// 兼容 application/json 与 text/event-stream 两种响应形态
// （MCP Streamable HTTP 允许任一种）。
func (r *Router) post(ctx context.Context, rt Route, body []byte) (any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rt.URL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range rt.Headers {
		req.Header.Set(k, v)
	}

	resp, err := r.client.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstream %s request failed: %w", rt.Name, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("upstream %s returned %d: %s",
			rt.Name, resp.StatusCode, strings.TrimSpace(string(detail)))
	}

	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		return decodeSSE(resp.Body)
	}
	return decodeJSON(resp.Body)
}

func decodeJSON(r io.Reader) (any, error) {
	var parsed rpcResponse
	if err := json.NewDecoder(r).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode upstream response: %w", err)
	}
	if parsed.Error != nil {
		return nil, fmt.Errorf("upstream error %d: %s", parsed.Error.Code, parsed.Error.Message)
	}
	return parsed.Result, nil
}

// decodeSSE 从事件流里取第一条响应（通知事件忽略）。
func decodeSSE(r io.Reader) (any, error) {
	var (
		out  any
		got  bool
		rerr error
	)
	sc := newLineScanner(r, 8<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		var parsed rpcResponse
		if err := json.Unmarshal([]byte(payload), &parsed); err != nil {
			continue // 非响应事件
		}
		if parsed.Error != nil {
			return nil, fmt.Errorf("upstream error %d: %s", parsed.Error.Code, parsed.Error.Message)
		}
		if parsed.Result != nil {
			out, got = parsed.Result, true
			break
		}
	}
	if rerr != nil {
		return nil, rerr
	}
	if !got {
		return nil, fmt.Errorf("upstream stream ended without result")
	}
	return out, nil
}

// fetchTools 拉取单个上游的工具表。
func (r *Router) fetchTools(ctx context.Context, rt Route) ([]map[string]any, error) {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	if err != nil {
		return nil, err
	}
	raw, err := r.post(ctx, rt, body)
	if err != nil {
		return nil, err
	}
	// result 被解码成 map[string]any，取出 tools
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("upstream %s: unexpected tools/list shape", rt.Name)
	}
	list, _ := m["tools"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if t, ok := item.(map[string]any); ok {
			out = append(out, t)
		}
	}
	return out, nil
}
