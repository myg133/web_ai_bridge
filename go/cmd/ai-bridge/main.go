// Command ai-bridge 以独立进程形态运行 AI-Bridge 服务端。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/server"
	"github.com/aibridge/ai-bridge/go/pkg/upstream"
)

// splitNonEmpty 把逗号分隔的列表切成非空项。
func splitNonEmpty(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	addr := os.Getenv("AI_BRIDGE_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	cfg := server.Config{}
	// 对话回路需要 Agent 应用提供 ChatHandler。
	// 独立进程形态用 HTTP+SSE 回调：
	//	AI_BRIDGE_CHAT_URL=http://localhost:9000/chat/turn ./ai-bridge
	// 未设置时浏览器发 chat.message 会收到明确的 chat.error，而不是被静默丢弃。
	if u := os.Getenv("AI_BRIDGE_CHAT_URL"); u != "" {
		cfg.RemoteChatURL = u
		log.Info("chat relay configured", "mode", "remote", "url", u)
	} else {
		log.Warn("AI_BRIDGE_CHAT_URL not set: chat messages will return an error")
	}

	// Origin 白名单：生产必须配置；本地演示可用 *
	if origins := os.Getenv("AI_BRIDGE_ALLOWED_ORIGINS"); origins != "" {
		cfg.AllowedOrigins = splitNonEmpty(origins)
		log.Info("websocket origin allowlist", "origins", cfg.AllowedOrigins)
	}

	// embed.js：设置后框架会提供 /embed.js 与 /widget
	if p := os.Getenv("AI_BRIDGE_EMBED_JS"); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			cfg.Assets.EmbedJS = b
			log.Info("embed assets loaded", "path", p, "bytes", len(b))
		} else {
			log.Error("read AI_BRIDGE_EMBED_JS failed", "path", p, "err", err)
		}
	}

	// 信任度策略（可选）
	if v := os.Getenv("AI_BRIDGE_DEFAULT_TRUST"); v != "" {
		if lvl, err := core.ParseTrustLevel(v); err == nil && lvl != 0 {
			cfg.DefaultTrustLevel = lvl
		}
	}
	if v := os.Getenv("AI_BRIDGE_MAX_TRUST"); v != "" {
		if lvl, err := core.ParseTrustLevel(v); err == nil && lvl != 0 {
			cfg.MaxTrustLevel = lvl
		}
	}

	// 上游 MCP 端点（后端业务系统）：JSON 数组
	//   AI_BRIDGE_UPSTREAM_MCP='[{"name":"erp","url":"http://erp/mcp","prefix":"erp","trustCap":3}]'
	if v := os.Getenv("AI_BRIDGE_UPSTREAM_MCP"); v != "" {
		var specs []upstream.Spec
		if err := json.Unmarshal([]byte(v), &specs); err != nil {
			log.Error("parse AI_BRIDGE_UPSTREAM_MCP failed", "err", err)
		} else {
			cfg.UpstreamMCP = specs
			names := make([]string, 0, len(specs))
			for _, s := range specs {
				names = append(names, s.Name)
			}
			log.Info("upstream mcp configured", "count", len(specs), "names", names)
		}
	}

	srv := server.NewServer(log, cfg)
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
