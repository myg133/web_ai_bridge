package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// JSON-RPC 2.0 错误码
const (
	rpcVersion        = "2.0"
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// mcpStream 是一条与某个会话绑定的 SSE 通知通道。
//
// 与 conn 同理：发送与关闭必须串行化，否则向已关闭 channel 发送会 panic
// 并带倒进程（实测 164/20000 次）。这里没有写队列，满即丢弃是预期行为。
type mcpStream struct {
	sessionID string
	mu        sync.Mutex
	ch        chan []byte
	closed    bool
}

// trySend 尝试投递一条通知。通道满或已关闭时返回 false（丢弃通知）。
func (s *mcpStream) trySend(payload []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	select {
	case s.ch <- payload:
		return true
	default:
		return false
	}
}

func (s *mcpStream) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	close(s.ch)
	s.mu.Unlock()
}

// MCPHandler 提供 /mcp/{sessionId} 端点。
type MCPHandler struct {
	hub *Hub

	mu      sync.Mutex
	streams map[string]*mcpStream
}

// NewMCPHandler 创建 MCP 处理器，并向 Hub 注册为工具集变化通知器。
func NewMCPHandler(hub *Hub) *MCPHandler {
	h := &MCPHandler{hub: hub, streams: map[string]*mcpStream{}}
	hub.SetNotifier(h)
	return h
}

// NotifyToolSetChanged 实现 ToolSetNotifier。
func (h *MCPHandler) NotifyToolSetChanged(sessionID string) {
	h.mu.Lock()
	st, ok := h.streams[sessionID]
	h.mu.Unlock()
	if !ok {
		return
	}
	payload := mustJSON(map[string]any{
		"jsonrpc": rpcVersion,
		"method":  "notifications/tools/list_changed",
	})
	st.trySend([]byte(payload))
}

// ServeHTTP 处理 MCP 请求。路径形如 /mcp/{sessionId}。
func (h *MCPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.Trim(strings.TrimPrefix(r.URL.Path, "/mcp/"), "/")
	if sessionID == "" {
		writeRPCError(w, nil, rpcInvalidRequest, "missing session id")
		return
	}
	if _, ok := h.hub.Session(sessionID); !ok {
		writeRPCError(w, nil, rpcInvalidRequest, "unknown session: "+sessionID)
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.serveStream(w, r, sessionID)
	case http.MethodPost:
		h.servePost(w, r, sessionID)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *MCPHandler) servePost(w http.ResponseWriter, r *http.Request, sessionID string) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeRPCError(w, nil, rpcParseError, "read body: "+err.Error())
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPCError(w, nil, rpcParseError, err.Error())
		return
	}
	if req.JSONRPC != rpcVersion || req.Method == "" {
		writeRPCError(w, req.ID, rpcInvalidRequest, "invalid jsonrpc request")
		return
	}

	// 通知（无 id）不返回响应体
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	result, rpcErr := h.dispatch(r.Context(), sessionID, &req)
	if rpcErr != nil {
		writeRPCError(w, req.ID, rpcErr.Code, rpcErr.Message)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rpcResponse{JSONRPC: rpcVersion, ID: req.ID, Result: result})
}

func (h *MCPHandler) dispatch(ctx context.Context, sessionID string, req *rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": MCPProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": true}},
			"serverInfo":      map[string]any{"name": "ai-bridge", "version": "0.1.0"},
		}, nil

	case "tools/list":
		sess, ok := h.hub.Session(sessionID)
		if !ok {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "unknown session"}
		}
		tools := toMCPTools(h.hub.Catalog().Expose(sess))
		names := make([]string, 0, len(tools))
		for _, t := range tools {
			names = append(names, t.Name)
		}
		h.hub.log.Info("[TRUST] tools/list",
			"session", shortID(sessionID),
			"count", len(names),
			"tools", names)
		tools = append(tools, mcpTool{
			Name:        listPagesToolName,
			Description: "列出当前会话中所有可被操作的页面及其可用工具。",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		})
		return map[string]any{"tools": tools}, nil

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return nil, &rpcError{Code: rpcInvalidParams, Message: err.Error()}
			}
		}
		if params.Name == "" {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "missing tool name"}
		}
		if params.Arguments == nil {
			params.Arguments = json.RawMessage(`{}`)
		}
		if params.Name == listPagesToolName {
			// 内置工具也计入指标与审计，否则 metrics 系统性低估调用量
			started := time.Now()
			payload := listPagesResult(h.hub, sessionID)
			res := core.OKResult(payload)
			h.recordToolCall(sessionID, listPagesToolName, len(params.Arguments), res, time.Since(started))
			return toMCPResult(res), nil
		}

		started := time.Now()
		res := h.hub.Executor().Invoke(ctx, sessionID, params.Name, params.Arguments, core.InvokeOptions{})
		h.recordToolCall(sessionID, params.Name, len(params.Arguments), res, time.Since(started))
		return toMCPResult(res), nil

	default:
		return nil, &rpcError{Code: rpcMethodNotFound, Message: "method not found: " + req.Method}
	}
}

// recordToolCall 更新指标并输出审计日志（不含凭证与参数值）。
func (h *MCPHandler) recordToolCall(sessionID, toolName string, argsBytes int, res core.ToolResult, d time.Duration) {
	m := h.hub.Metrics()
	m.ToolCalls.Add(1)
	errCode := ""
	if !res.OK {
		m.ToolErrors.Add(1)
		if res.Error != nil {
			errCode = res.Error.Code
			if res.Error.Code == core.ErrTimeout {
				m.ToolTimeouts.Add(1)
			}
		}
	}

	var siteID, userID, pageID string
	if sess, ok := h.hub.Session(sessionID); ok {
		siteID, userID = sess.SiteID, sess.UserID
		// 页面工具能溯源到目标页：优先取该工具绑定的 pageId，
		// 否则退化为会话的活跃页。
		pageID = h.hub.ActivePageOfSession(sessionID)
	}

	h.hub.audit().ToolInvoked(ToolAuditEvent{
		Time:      time.Now(),
		SessionID: sessionID,
		SiteID:    siteID,
		UserID:    userID,
		PageID:    pageID,
		ToolName:  toolName,
		OK:        res.OK,
		ErrorCode: errCode,
		Duration:  d,
		ArgsBytes: argsBytes,
	})
}

func (h *MCPHandler) serveStream(w http.ResponseWriter, r *http.Request, sessionID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	st := &mcpStream{sessionID: sessionID, ch: make(chan []byte, 16)}
	h.mu.Lock()
	if old, ok := h.streams[sessionID]; ok {
		old.close()
	}
	h.streams[sessionID] = st
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		if cur, ok := h.streams[sessionID]; ok && cur == st {
			delete(h.streams, sessionID)
		}
		h.mu.Unlock()
		st.close()
	}()

	for {
		select {
		case <-r.Context().Done():
			return
		case payload, ok := <-st.ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", payload)
			flusher.Flush()
		}
	}
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rpcResponse{
		JSONRPC: rpcVersion,
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	})
}
