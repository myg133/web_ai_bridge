// Command production 演示一套接近生产形态的装配：
//
//   - Origin 白名单（必须）
//   - 审计日志（必须）
//   - 会话回收定时器（必须，否则内存单调增长）
//   - 优雅关闭
//   - 指标端点
//
// 运行：
//
//	AI_BRIDGE_ADDR=:8080 \
//	AI_BRIDGE_ALLOWED_ORIGINS=https://acme.com,https://staging.acme.com \
//	go run ./examples/production
//
// 这不是「生产就绪」的完整实现（没有 TLS、没有鉴权网关、没有持久化），
// 而是把生产检查清单里与本框架相关的部分落到代码上。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/server"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	addr := envOr("AI_BRIDGE_ADDR", ":8080")

	// 必须：Origin 白名单。为空时框架接受任意 Origin 并打 warning，
	// 那在生产上等于允许跨租户混入。
	allowedOrigins := splitNonEmpty(envOr("AI_BRIDGE_ALLOWED_ORIGINS", ""))
	if len(allowedOrigins) == 0 {
		log.Error("AI_BRIDGE_ALLOWED_ORIGINS is required in production — refusing to start")
		os.Exit(1)
	}

	cfg := server.Config{
		// 必须：审计日志
		Auditor: server.NewSlogAuditor(log),
		// 必须：Origin 白名单
		AllowedOrigins: allowedOrigins,
		// 建议：按需调整工具超时
		ToolTimeout: 20 * time.Second,
	}
	if u := os.Getenv("AI_BRIDGE_CHAT_URL"); u != "" {
		// 跨进程形态：Agent 应用提供 HTTP+SSE 端点
		cfg.RemoteChatURL = u
		log.Info("chat relay configured", "mode", "remote", "url", u)
	} else if os.Getenv("AI_BRIDGE_DEMO_CHAT") == "1" {
		// 演示用：内置一个回显 handler，省去另起 Agent 进程
		cfg.ChatHandler = &echoHandler{}
		log.Warn("using built-in demo chat handler; set AI_BRIDGE_CHAT_URL for a real agent")
	} else {
		log.Warn("no chat handler configured: chat.message will return an error")
	}

	srv := server.NewServer(log, cfg)

	// 必须：定期回收空会话。conversation.new 会不断产生会话，
	// 用户点「新对话」后不发言就离开的那些永远无人清理。
	// 只回收「无页面且无历史」的会话，有历史的保留。
	stopReaper := startSessionReaper(log, srv, 10*time.Minute)
	defer stopReaper()

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// 不设 WriteTimeout：WS 与 SSE 都是长连接，写超时会切断它们。
		IdleTimeout: 0,
	}

	go func() {
		log.Info("ai-bridge starting",
			"addr", addr,
			"allowedOrigins", allowedOrigins,
		)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown error", "err", err)
	}
	log.Info("stopped", "metrics", srv.Hub().Metrics().Snapshot())
}

// startSessionReaper 启动后台会话回收。返回停止函数。
func startSessionReaper(log *slog.Logger, srv *server.Server, every time.Duration) func() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n := srv.Hub().ReapSessions(); n > 0 {
					log.Info("reaped empty sessions", "count", n, "remaining", srv.Hub().SessionCount())
				}
			}
		}
	}()
	return cancel
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func splitNonEmpty(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// echoHandler 是演示用的最小 ChatHandler。真实场景换成你的 LLM loop。
type echoHandler struct{}

func (e *echoHandler) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	ch := make(chan core.ChatEvent, 4)
	go func() {
		defer close(ch)
		reply := fmt.Sprintf("收到「%s」。当前 %d 个页面可操作，历史 %d 条。",
			turn.Text, len(turn.Pages), len(turn.History))
		select {
		case ch <- core.ChatEvent{Type: core.ChatEventDelta, Text: reply}:
		case <-ctx.Done():
			return
		}
		select {
		case ch <- core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndTurn}:
		case <-ctx.Done():
		}
	}()
	return ch, nil
}
