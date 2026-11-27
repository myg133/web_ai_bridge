// Command sidecar 是外部 agent 的进程管理器。
//
// 用法：
//
//	sidecar -config sidecar.yaml [-engine codex]
//
// 它对外提供 POST /chat/turn（HTTP+SSE），按配置拉起 agent 进程。
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aibridge/ai-bridge/sidecar/internal/callserver"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

func main() {
	cfgPath := flag.String("config", "sidecar.yaml", "path to sidecar config")
	defaultEngine := flag.String("engine", "", "default engine when the turn does not specify one")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	raw, err := os.ReadFile(*cfgPath)
	if err != nil {
		log.Error("read config", "path", *cfgPath, "err", err)
		os.Exit(1)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		log.Error("parse config", "err", err)
		os.Exit(1)
	}

	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(cfg.Engines); err != nil {
		log.Error("load engines", "err", err)
		os.Exit(1)
	}
	log.Info("engines loaded", "names", reg.Names())

	// 确定默认 engine
	def := *defaultEngine
	if def == "" && len(cfg.Engines) == 1 {
		for name := range cfg.Engines {
			def = name
		}
	}
	if def == "" {
		log.Warn("no default engine; each request must specify Engine")
	} else if _, ok := reg.Get(def); !ok {
		log.Error("default engine not registered", "engine", def)
		os.Exit(1)
	}

	mgr := runmanager.New(log, runmanager.Limits{
		MaxConcurrentTotal:     cfg.Limits.MaxConcurrentTotal,
		MaxConcurrentPerEngine: cfg.Limits.MaxConcurrentPerEngine,
		TurnTimeout:            cfg.Limits.TurnTimeout,
		KillGrace:              cfg.Limits.KillGrace,
		MaxOutputLines:         cfg.Limits.MaxOutputLines,
		MaxLineBytes:           cfg.Limits.MaxLineBytes,
	})

	srv := callserver.New(callserver.Options{
		Log: log, Manager: mgr, Registry: reg, DefaultEngine: def,
	})

	httpSrv := &http.Server{
		Addr:              cfg.Server.CallAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// 不设 WriteTimeout：SSE 是长连接
	}

	go func() {
		log.Info("sidecar listening", "addr", cfg.Server.CallAddr, "defaultEngine", def)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	log.Info("shutting down", "activeRuns", mgr.ActiveCount())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	log.Info("stopped")
}
