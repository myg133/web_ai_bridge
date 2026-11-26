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

	"github.com/aibridge/ai-bridge/go/pkg/server"
)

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
