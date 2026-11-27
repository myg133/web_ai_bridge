// Package callserver 提供 sidecar 的调用面：POST /chat/turn → SSE。
//
// 请求体是 core.Turn 的 JSON（Go 字段名），响应是 text/event-stream。
// 与框架的 RemoteChatHandler 对齐，无需框架改动。
package callserver

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

// Server 是调用面 HTTP 服务。
type Server struct {
	log      *slog.Logger
	manager  *runmanager.Manager
	registry *engine.Registry
	// defaultEngine 在请求未指定引擎时使用。
	defaultEngine string

	requests atomic.Int64
}

// Options 是构造 Server 的参数。
type Options struct {
	Log           *slog.Logger
	Manager       *runmanager.Manager
	Registry      *engine.Registry
	DefaultEngine string
}

// New 创建 Server。
func New(opts Options) *Server {
	return &Server{
		log:           opts.Log,
		manager:       opts.Manager,
		registry:      opts.Registry,
		defaultEngine: opts.DefaultEngine,
	}
}

// Handler 返回 HTTP 处理器。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/chat/turn", s.handleTurn)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// Requests 返回累计处理的请求数（供指标使用）。
func (s *Server) Requests() int64 { return s.requests.Load() }

// turnRequest 是请求体。
//
// 与 core.Turn 字段一致（Go 字段名，因为框架用 encoding/json 直接序列化
// core.Turn）。不直接复用 core.Turn 是为了对框架的演进更宽容：
// 多出的字段被忽略，缺字段用零值。
type turnRequest struct {
	SessionID   string
	SiteID      string
	UserID      string
	Text        string
	History     []core.Message
	Tools       []core.ToolSpec
	Pages       []core.PageBrief
	Attachments []core.Attachment

	// Engine 允许指定用哪个 engine（可选，默认取 defaultEngine）。
	Engine string
	// AgentSession 是上回合回传的 agent 会话 id（M6.2 使用）。
	AgentSession string
}

func (s *Server) handleTurn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req turnRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		http.Error(w, "text is required", http.StatusBadRequest)
		return
	}

	engineName := req.Engine
	if engineName == "" {
		engineName = s.defaultEngine
	}
	if engineName == "" {
		http.Error(w, "no engine specified and no default configured", http.StatusBadRequest)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	// 先启动 run。失败时还没开始写 SSE，可以返回普通 HTTP 错误码。
	events, run, err := s.manager.Start(r.Context(), runmanager.StartRequest{
		SessionID:    req.SessionID,
		UserID:       req.UserID,
		EngineName:   engineName,
		Prompt:       buildPrompt(req),
		WorkDir:      workDir(),
		Env:          nil,
		AgentSession: req.AgentSession,
		Registry:     s.registry,
	})
	if err != nil {
		s.log.Warn("start run failed", "err", err, "engine", engineName, "session", req.SessionID)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}

	s.requests.Add(1)
	s.log.Info("run started",
		"run", run.ID, "session", req.SessionID, "engine", engineName, "user", req.UserID)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	for ev := range events {
		payload, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			// 客户端断开：r.Context() 会被取消，run 随之终止
			return
		}
		flusher.Flush()
		if ev.Type == core.ChatEventDone || ev.Type == core.ChatEventError {
			return
		}
	}
}

// buildPrompt 把 Turn 组装成给 agent 的文本。
//
// M6.1 没有 resume 能力，因此把历史拼进 prompt。
// M6.2 引入 AgentBinding 后，有绑定时只发本轮文本（历史由 agent 自己维护）。
func buildPrompt(req turnRequest) string {
	if len(req.History) <= 1 {
		return req.Text
	}
	var b strings.Builder
	for _, m := range req.History {
		fmt.Fprintf(&b, "%s: %s\n", m.Role, m.Content)
	}
	b.WriteString("\n用户最新消息: ")
	b.WriteString(req.Text)
	return b.String()
}

// workDir 返回 agent 的工作目录。
//
// M6.1 用系统临时目录。M6.3 引入 MCP 配置写入后需改为每 run 独立目录
// 并在 run 结束时清理。
func workDir() string {
	return os.TempDir()
}
