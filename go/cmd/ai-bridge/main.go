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

	srv := server.NewServer(log, server.Config{})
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
