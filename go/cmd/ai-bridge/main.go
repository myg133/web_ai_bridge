// Command ai-bridge 以独立进程形态运行 AI-Bridge 服务端。
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/config"
	"github.com/aibridge/ai-bridge/go/pkg/server"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	// 配置来源抽象：现在是环境变量，接入平台后换成 PlatformSource。
	// 装配代码不关心具体实现，只依赖 config.Source。
	src := config.NewEnvSource()
	settings, err := src.Load(context.Background())
	if err != nil {
		log.Error("load config failed", "source", src.Name(), "err", err)
		os.Exit(1)
	}
	log.Info("config loaded", "source", settings.ConfigSource,
		"tenantId", settings.TenantID)

	addr := settings.Addr
	if addr == "" {
		addr = ":8080"
	}

	cfg := server.Config{}
	// 对话回路需要 Agent 应用提供 ChatHandler。
	// 独立进程形态用 HTTP+SSE 回调：
	//	AI_BRIDGE_CHAT_URL=http://localhost:9000/chat/turn ./ai-bridge
	// 未设置时浏览器发 chat.message 会收到明确的 chat.error，而不是被静默丢弃。
	if settings.ChatURL != "" {
		cfg.RemoteChatURL = settings.ChatURL
		log.Info("chat relay configured", "mode", "remote", "url", settings.ChatURL)
	} else {
		log.Warn("AI_BRIDGE_CHAT_URL not set: chat messages will return an error")
	}

	// Origin 白名单：生产必须配置；本地演示可用 *
	if len(settings.AllowedOrigins) > 0 {
		cfg.AllowedOrigins = settings.AllowedOrigins
		log.Info("websocket origin allowlist", "origins", cfg.AllowedOrigins)
	}

	// embed.js：设置后框架会提供 /embed.js 与 /widget
	if p := settings.EmbedJS; p != "" {
		if b, err := os.ReadFile(p); err == nil {
			cfg.Assets.EmbedJS = b
			log.Info("embed assets loaded", "path", p, "bytes", len(b))
		} else {
			log.Error("read AI_BRIDGE_EMBED_JS failed", "path", p, "err", err)
		}
	}

	// 信任度策略（可选）
	if settings.DefaultTrustLevel != 0 {
		cfg.DefaultTrustLevel = settings.DefaultTrustLevel
	}
	if settings.MaxTrustLevel != 0 {
		cfg.MaxTrustLevel = settings.MaxTrustLevel
	}

	// 上游 MCP 端点（后端业务系统）：JSON 数组
	//   AI_BRIDGE_UPSTREAM_MCP='[{"name":"erp","url":"http://erp/mcp","prefix":"erp","trustCap":3}]'
	if len(settings.UpstreamMCP) > 0 {
		cfg.UpstreamMCP = settings.UpstreamMCP
		names := make([]string, 0, len(settings.UpstreamMCP))
		for _, u := range settings.UpstreamMCP {
			names = append(names, u.Name)
		}
		log.Info("upstream mcp configured", "count", len(settings.UpstreamMCP), "names", names)
	}

	srv := server.NewServer(log, cfg)
	// 租户标识：空串表示未启用（独立部署）。
	// 必须在任何页面接入前设置 —— 它影响会话键的构造。
	if settings.TenantID != "" {
		srv.Hub().SetTenantID(settings.TenantID)
		log.Info("tenant scoping enabled", "tenantId", settings.TenantID)
	}
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Info("ai-bridge listening", "addr", addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	log.Info("ai-bridge stopped")
}
