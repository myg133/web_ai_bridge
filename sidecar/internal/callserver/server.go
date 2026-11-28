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
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/agentcfg"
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

	// M6.3：每会话 agent 配置
	workRoot         string
	templateAgentDir string
	sidecarBinary    string
	frameworkMCPBase string
	upstreamRoutes   []agentcfg.RouteConfig

	requests atomic.Int64
}

// Options 是构造 Server 的参数。
type Options struct {
	Log           *slog.Logger
	Manager       *runmanager.Manager
	Registry      *engine.Registry
	DefaultEngine string

	// M6.3：MCP 集成。四者齐全时才启用；
	// 缺任一项则 agent 拿不到页面工具（但对话仍可用）。
	WorkRoot         string
	TemplateAgentDir string
	SidecarBinary    string
	FrameworkMCPBase string
	// UpstreamRoutes 是后端业务系统的 MCP 端点（可选）。
	// 它们与框架一起被平铺成一份工具表，后端工具加前缀。
	UpstreamRoutes []agentcfg.RouteConfig
}

// New 创建 Server。
func New(opts Options) *Server {
	return &Server{
		log:              opts.Log,
		manager:          opts.Manager,
		registry:         opts.Registry,
		defaultEngine:    opts.DefaultEngine,
		workRoot:         opts.WorkRoot,
		templateAgentDir: opts.TemplateAgentDir,
		sidecarBinary:    opts.SidecarBinary,
		frameworkMCPBase: opts.FrameworkMCPBase,
		upstreamRoutes:   opts.UpstreamRoutes,
	}
}

// WorkRoot 返回工作根目录（测试用）。
func (s *Server) WorkRoot() string { return s.workRoot }

// mcpEnabled 报告是否启用了 MCP 集成。
func (s *Server) mcpEnabled() bool {
	return s.templateAgentDir != "" && s.frameworkMCPBase != "" && s.sidecarBinary != ""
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
	// AgentSession 是 agent 侧的会话标识。
	//
	// 实测确认 pi 的 --session-id 是「存在则恢复、不存在则创建」，
	// 因此默认可直接用框架的 SessionID —— 零映射、零状态。
	// 留空时自动取 SessionID。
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

	// 准备该会话的 agent 配置目录（含 mcp.json），使 agent 一启动
	// 就能拿到该会话的页面工具。失败时返回 503：缺凭证/模板会让
	// agent 完全不可用，早失败好过晚。
	var runEnv map[string]string
	var runWorkDir string
	if s.mcpEnabled() {
		upstream := fmt.Sprintf("%s/mcp/%s", strings.TrimSuffix(s.frameworkMCPBase, "/"), req.SessionID)
		agentDir, err := agentcfg.Prepare(agentcfg.Options{
			WorkRoot:         s.workRoot,
			SessionID:        req.SessionID,
			TemplateAgentDir: s.templateAgentDir,
			SidecarBinary:    s.sidecarBinary,
			UpstreamURL:      upstream,
			UpstreamRoutes:   s.upstreamRoutes,
		})
		if err != nil {
			s.log.Error("prepare agent config failed", "err", err, "session", req.SessionID)
			http.Error(w, "agent config unavailable: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		runEnv = agentcfg.Env(agentDir, engineName)
		// agent 的 cwd 用会话目录（不是 agent 目录），
		// 使 pi 的会话查找落在稳定的路径上（实测：换 cwd 会丢历史）。
		runWorkDir = filepath.Join(s.workRoot, req.SessionID)
	} else {
		runWorkDir = workDir()
	}

	// agent 会话 id：优先用框架下发的 AgentSession（跨 engine 场景），
	// 否则直接用 SessionID（确定性，无需映射）。
	agentSession := req.AgentSession
	if agentSession == "" {
		agentSession = req.SessionID
	}

	// 该 engine 是否支持按会话 id 恢复。决定 prompt 要不要重放历史。
	canResume := false
	if eng, ok := s.registry.Get(engineName); ok {
		canResume = eng.CanResume()
	}

	// 先启动 run。失败时还没开始写 SSE，可以返回普通 HTTP 错误码。
	events, run, err := s.manager.Start(r.Context(), runmanager.StartRequest{
		SessionID:    req.SessionID,
		UserID:       req.UserID,
		EngineName:   engineName,
		Prompt:       buildPrompt(req, canResume),
		WorkDir:      runWorkDir,
		Env:          runEnv,
		AgentSession: agentSession,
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
// 是否重放历史取决于该 engine 是否支持 resume：
//   - 支持（配置了 resume_args）：agent 自己维护历史，只发本轮文本，
//     否则会与 agent 自己的历史重复（同一段对话出现两遍）。
//   - 不支持：把完整历史拼进 prompt，靠重放维持上下文。
//
// 判断依据是 engine 的 resume 能力，而不是「有没有 AgentSession」——
// 后者在确定性 id 方案下永远有值，不能用来区分首轮/后续轮。
func buildPrompt(req turnRequest, canResume bool) string {
	if canResume || len(req.History) <= 1 {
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
