// Package server 是 AI-Bridge 的 IO 层：WebSocket 接入、MCP 暴露与会话管理。
package server

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// Config 是 Server 的配置。
type Config struct {
	// ToolTimeout 是页面工具的默认执行超时。
	ToolTimeout time.Duration
}

// Server 组装所有 IO 组件。
type Server struct {
	log      *slog.Logger
	cfg      Config
	registry *core.Registry
	hub      *Hub
	mcp      *MCPHandler
	mux      *http.ServeMux
}

// NewServer 创建 Server。
func NewServer(log *slog.Logger, cfg Config) *Server {
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = core.DefaultTimeout
	}
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	mcp := NewMCPHandler(hub)
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(log, hub))
	mux.Handle("/mcp/", mcp)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return &Server{
		log:      log,
		cfg:      cfg,
		registry: reg,
		hub:      hub,
		mcp:      mcp,
		mux:      mux,
	}
}

// Registry 暴露工具注册表，供宿主注册服务端工具。
func (s *Server) Registry() *core.Registry { return s.registry }

// Hub 暴露会话中心。
func (s *Server) Hub() *Hub { return s.hub }

// Handler 返回 HTTP 处理器。
func (s *Server) Handler() http.Handler { return s.mux }
