// Package server 是 AI-Bridge 的 IO 层：WebSocket 接入、MCP 暴露与会话管理。
package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/upstream"
)

// Config 是 Server 的配置。
type Config struct {
	// ToolTimeout 是页面工具的默认执行超时。
	ToolTimeout time.Duration

	// ChatHandler 是对话回合处理器。为 nil 时浏览器发的 chat.message
	// 会收到一条 chat.error（而不是被静默丢弃）。
	ChatHandler core.ChatHandler
	// RemoteChatURL 非空时，用跨进程形态（HTTP+SSE）替代 ChatHandler。
	// 两者同时设置时 ChatHandler 优先。
	RemoteChatURL string

	// AllowedOrigins 是 WebSocket 握手的 Origin 白名单。
	//
	// 生产环境**必须**配置。为空时不校验任何 Origin —— 任意站点都能
	// 连上来并以自报的 Site / UserID 加入会话，构成跨租户风险。
	// 支持 coder/websocket 的模式语法（如 "acme.com"、"*.acme.com"）。
	AllowedOrigins []string

	// DefaultTrustLevel 是新会话的默认信任度。0 表示 core.TrustAssist。
	DefaultTrustLevel core.TrustLevel

	// MaxTrustLevel 是允许的最高信任度（站点策略上限）。
	// 0 表示 core.TrustAct（不额外限制）。
	// 客户端声明的信任度会被收敛到 [1, MaxTrustLevel]。
	MaxTrustLevel core.TrustLevel

	// Auditor 是审计日志输出。为 nil 时不记录（仅保留指标）。
	// 默认实现见 NewSlogAuditor。
	Auditor Auditor

	// Assets 是 embed 形态（M4）的前端构建产物。
	// 为空时不提供 /embed.js，接入方会收到 404 而不是空响应。
	Assets Assets

	// UpstreamMCP 是外部 MCP 端点（后端业务系统）。
	//
	// 框架启动时拉取它们的 tools/list，按前缀注册成服务端工具，
	// 调用时转发回去。这样后端工具同样受信任度门禁约束 ——
	// 若让 agent 直连上游，order.create 就能绕过用户授权。
	UpstreamMCP []upstream.Spec
}

// Server 组装所有 IO 组件。
type Server struct {
	log      *slog.Logger
	cfg      Config
	registry *core.Registry
	hub      *Hub
	mcp      *MCPHandler
	relay    *ChatRelay
	mux      *http.ServeMux
}

// NewServer 创建 Server。
func NewServer(log *slog.Logger, cfg Config) *Server {
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = core.DefaultTimeout
	}
	reg := core.NewRegistry()
	hub := NewHubWithTimeout(log, reg, nil, cfg.ToolTimeout)
	mcp := NewMCPHandler(hub)

	// 对话回路：Config 里配了 handler 就接上，否则 WS 层会明确报错。
	relay := NewChatRelay(log, hub)
	switch {
	case cfg.ChatHandler != nil:
		relay.SetHandler(cfg.ChatHandler)
	case cfg.RemoteChatURL != "":
		relay.SetHandler(NewRemoteChatHandler(cfg.RemoteChatURL))
	}
	hub.SetChatRelay(relay)
	if cfg.Auditor != nil {
		hub.SetAuditor(cfg.Auditor)
	}
	hub.SetTrustPolicy(cfg.DefaultTrustLevel, cfg.MaxTrustLevel)

	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandlerWithOrigins(log, hub, cfg.AllowedOrigins))
	mux.Handle("/mcp/", mcp)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	srv := &Server{
		log:      log,
		cfg:      cfg,
		registry: reg,
		hub:      hub,
		mcp:      mcp,
		relay:    relay,
		mux:      mux,
	}
	srv.serveAssets(mux)

	// 上游工具重同步：POST /admin/upstream/resync
	//
	// 上游工具表变化时（后端发布新工具）由运维或定时任务触发。
	// 不做自动轮询：多一个后台循环就多一类故障源，且工具表变化不频繁。
	if len(cfg.UpstreamMCP) > 0 {
		mux.HandleFunc("/admin/upstream/resync", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "POST required", http.StatusMethodNotAllowed)
				return
			}
			counts := upstream.Sync(r.Context(), srv.log, srv.registry, cfg.UpstreamMCP)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"synced": counts})
		})
	}

	// 指标端点：JSON 格式，宿主可抓取或转 Prometheus。
	// 不包含任何凭证或 PII。
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(srv.hub.Metrics().Snapshot())
	})

	// 上游工具注册：同步拉取。失败不阻止启动 ——
	// 后端服务暂时不可用不应该让框架整体起不来，只是没有那些工具。
	if len(cfg.UpstreamMCP) > 0 {
		upstream.Sync(context.Background(), log, reg, cfg.UpstreamMCP)
	}

	return srv
}

// ChatRelay 暴露对话中继，供同进程形态的宿主注入 handler。
func (s *Server) ChatRelay() *ChatRelay { return s.relay }

// Registry 暴露工具注册表，供宿主注册服务端工具。
func (s *Server) Registry() *core.Registry { return s.registry }

// Hub 暴露会话中心。
func (s *Server) Hub() *Hub { return s.hub }

// Handler 返回 HTTP 处理器。
func (s *Server) Handler() http.Handler { return s.mux }
