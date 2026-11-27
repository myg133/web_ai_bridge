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
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"

	pb "github.com/aibridge/ai-bridge/sidecar/gen/agentmanagerv1"
	"github.com/aibridge/ai-bridge/sidecar/internal/admin"
	"github.com/aibridge/ai-bridge/sidecar/internal/callserver"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

// Version 由构建时注入（-ldflags "-X main.Version=..."）；默认为开发版本。
var Version = "0.1.0-dev"

func main() {
	// 子命令分发必须在 flag.Parse 之前：mcp-proxy 由 agent 进程启动，
	// 走 stdio 协议，不接受主命令的参数。
	if len(os.Args) > 1 && os.Args[1] == "mcp-proxy" {
		os.Exit(runMCPProxy(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "admin" {
		os.Exit(runAdmin(os.Args[2:]))
	}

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

	// MCP 集成：为每会话准备 agent 配置（含 mcp.json）。
	// 三者齐全才启用；缺项时 agent 仍可对话，但拿不到页面工具。
	sidecarBin := cfg.Server.SidecarBinary
	if sidecarBin == "" {
		if exe, err := os.Executable(); err == nil {
			sidecarBin = exe
		}
	}
	if cfg.Server.TemplateAgentDir != "" && cfg.Server.FrameworkMCPBase != "" {
		// 启动时校验模板可用性 —— 缺凭证会让每个回合都失败，
		// 与其运行期才发现，不如启动即拒绝。
		if _, err := os.Stat(cfg.Server.TemplateAgentDir); err != nil {
			log.Error("template_agent_dir not usable", "dir", cfg.Server.TemplateAgentDir, "err", err)
			os.Exit(1)
		}
		log.Info("mcp integration enabled",
			"template", cfg.Server.TemplateAgentDir,
			"framework", cfg.Server.FrameworkMCPBase,
			"workRoot", cfg.Server.WorkRoot)
	} else {
		log.Warn("mcp integration disabled: template_agent_dir or framework_mcp_base not set; " +
			"agents will not see page tools")
	}

	// 管理面（gRPC）。token 为空时服务仍启动，但所有 RPC 都会被拒绝 ——
	// 这是有意的：忘配 token 不等于放开权限。
	adminToken := ""
	if envName := cfg.Server.AdminTokenEnv; envName != "" {
		adminToken = os.Getenv(envName)
	}
	adminSrv := admin.New(admin.Options{
		Log: log, Manager: mgr, Registry: reg, Version: Version,
	})
	adminLis, err := net.Listen("tcp", cfg.Server.AdminAddr)
	if err != nil {
		log.Error("admin listen failed", "addr", cfg.Server.AdminAddr, "err", err)
		os.Exit(1)
	}
	grpcSrv := grpc.NewServer(grpc.UnaryInterceptor(admin.AuthInterceptor(adminToken)))
	pb.RegisterAgentManagerServer(grpcSrv, adminSrv)
	go func() {
		log.Info("admin listening", "addr", cfg.Server.AdminAddr, "authRequired", adminToken != "")
		if err := grpcSrv.Serve(adminLis); err != nil {
			log.Error("admin serve failed", "err", err)
		}
	}()

	srv := callserver.New(callserver.Options{
		Log: log, Manager: mgr, Registry: reg, DefaultEngine: def,
		WorkRoot:         cfg.Server.WorkRoot,
		TemplateAgentDir: cfg.Server.TemplateAgentDir,
		SidecarBinary:    sidecarBin,
		FrameworkMCPBase: cfg.Server.FrameworkMCPBase,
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
	grpcSrv.GracefulStop()
	log.Info("stopped")
}
