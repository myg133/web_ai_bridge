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

	"github.com/aibridge/ai-bridge/go/pkg/audit"
	"github.com/aibridge/ai-bridge/go/pkg/store"
	"github.com/aibridge/ai-bridge/go/pkg/store/dialect"
	"github.com/aibridge/ai-bridge/go/pkg/store/migrate"
	pb "github.com/aibridge/ai-bridge/sidecar/gen/agentmanagerv1"
	"github.com/aibridge/ai-bridge/sidecar/internal/admin"
	"github.com/aibridge/ai-bridge/sidecar/internal/agentcfg"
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
	// 管理审计（可选）。未配置 audit.kind/dsn 时跳过。
	auditor := setupAudit(log, cfg.Audit)

	adminSrv := admin.New(admin.Options{
		Log: log, Manager: mgr, Registry: reg, Version: Version,
		Auditor: auditor,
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
		UpstreamRoutes:   toRouteConfigs(cfg.Server.UpstreamRoutes),
	})

	// 启动自检：清理上次异常退出遗留的孤儿 agent 进程。
	//
	// sidecar 若被 SIGKILL / OOM / 断电，shutdown 逻辑不会执行，
	// 它拉起的 agent 会继续跑（白烧 token）。run 目录里的 run.json
	// 记录了 PID，这里据此判断并杀掉。
	reapOrphans(log, cfg.Server.WorkRoot)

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

	// 会话目录清理：启动时一次，之后每小时一次。
	// 不清理会无限增长（每会话几十 KB，长期运行撑爆磁盘）。
	prune := func() {
		res := runmanager.PruneSessions(cfg.Server.WorkRoot, cfg.Server.SessionRetention,
			time.Now(), mgr.ActiveSessions)
		if res.Removed > 0 || res.Failed > 0 {
			log.Info("session dirs pruned",
				"removed", res.Removed, "failed", res.Failed,
				"skippedActive", res.SkippedActive, "skippedOrphan", res.SkippedOrphan)
		}
	}
	prune()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pruneTicker := time.NewTicker(time.Hour)
	defer pruneTicker.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-pruneTicker.C:
				prune()
			}
		}
	}()

	<-ctx.Done()

	log.Info("shutting down", "activeRuns", mgr.ActiveCount())

	// 顺序：先杀 run，再关服务。
	// 反过来的话，HTTP 已停但 agent 进程还在跑 —— 客户端收不到终态事件，
	// 且 sidecar 退出后这些进程成为孤儿继续烧 token。
	//
	// 预算 = killGrace + 3s：killProcessGroup 内部按 killGrace 宽限，
	// 这里多给一点余量等它真正退出。
	if leaked := mgr.KillAll(cfg.Limits.KillGrace + 3*time.Second); leaked > 0 {
		log.Warn("some agent processes did not exit in time", "leaked", leaked)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	grpcSrv.GracefulStop()
	log.Info("stopped")
}

// reapOrphans 清理上次异常退出遗留的 agent 进程。
//
// 只杀**确认仍存活**的 PID：已退出的进程无需处理，
// 而 PID 可能已被系统复用 —— 因此额外校验存活即可，不做更激进的推断。
//
// 不删除工作目录：其中可能有需保留的会话状态（agent 自己的会话文件）。
// 目录清理是另一条独立的生命周期策略（P2）。
func reapOrphans(log *slog.Logger, workRoot string) {
	if workRoot == "" {
		return
	}
	orphans := runmanager.ScanOrphans(workRoot, runmanager.ProcessAlive)
	if len(orphans) == 0 {
		return
	}
	for _, o := range orphans {
		if !o.Alive {
			log.Info("stale run record found (process already gone)",
				"run", o.RunID, "session", o.SessionID, "pid", o.PID)
			continue
		}
		log.Warn("reaping orphan agent process from previous crash",
			"run", o.RunID, "session", o.SessionID, "pid", o.PID, "engine", o.Engine)
		if err := runmanager.KillPID(o.PID); err != nil {
			log.Error("failed to reap orphan", "pid", o.PID, "err", err)
		}
	}
}

// toRouteConfigs 把配置里的上游路由转成 agentcfg 的结构。
func toRouteConfigs(in []config.UpstreamRoute) []agentcfg.RouteConfig {
	out := make([]agentcfg.RouteConfig, 0, len(in))
	for _, r := range in {
		if r.URL == "" {
			continue
		}
		out = append(out, agentcfg.RouteConfig{Name: r.Name, URL: r.URL, Prefix: r.Prefix})
	}
	return out
}

// auditAdapter 把 admin.AdminAuditEvent 转成 audit.EventSpec。
//
// 职责之一：把两段 action（`run.kill`）拼成契约要求的三段
// （`<module>.run.kill`）。admin 层不需要知道 module。
type auditAdapter struct {
	rec    *audit.Recorder
	module string
}

func (a *auditAdapter) Record(ctx context.Context, ev admin.AdminAuditEvent) {
	a.rec.Record(ctx, audit.EventSpec{
		Action:       a.module + "." + ev.Action,
		ResourceType: ev.ResourceType,
		ResourceID:   ev.ResourceID,
		Result:       ev.Result,
		ErrorCode:    ev.ErrorCode,
		ActorType:    "system",
		Before:       ev.Before,
		After:        ev.After,
		ChangedKeys:  mapKeys(ev.After),
	})
}

// mapKeys 取 map 的键（审计 changedKeys 用）。
func mapKeys(m map[string]any) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// setupAudit 初始化 sidecar 的管理审计。
//
// 未配置时返回 nil（admin 层判空跳过）。
// 配置不完整或初始化失败时**直接退出** —— 审计是安全能力，
// "以为在记、实际没记"比"明确不可用"危险得多。
//
// 独立 outbox：sidecar 用自己的 DB（建议独立文件），
// 不与框架共用，避免 SQLite 单写者锁竞争。
func setupAudit(log *slog.Logger, cfg config.AuditConfig) admin.AdminAuditor {
	if !cfg.Enabled() {
		log.Info("admin audit disabled (audit.kind / audit.dsn not set)")
		return nil
	}

	kind, err := dialect.ParseKind(cfg.Kind)
	if err != nil {
		log.Error("admin audit: bad db kind", "kind", cfg.Kind, "err", err)
		os.Exit(1)
	}
	db, err := store.Open(context.Background(), store.Config{
		Kind: kind, DSN: cfg.DSN, Log: log,
	})
	if err != nil {
		log.Error("admin audit: open db failed", "err", err)
		os.Exit(1)
	}

	runner, err := migrate.New(db, log, []migrate.Migrate{audit.Migration()})
	if err != nil {
		log.Error("admin audit: migration setup failed", "err", err)
		os.Exit(1)
	}
	if _, err := runner.Up(context.Background()); err != nil {
		log.Error("admin audit: migration failed", "err", err)
		os.Exit(1)
	}

	rec := audit.NewRecorder(audit.RecorderConfig{
		DB: db, Module: cfg.Module, TenantID: cfg.TenantID, Log: log,
	})

	// 投递器：需要平台地址与令牌，缺任一则只入 outbox 不投递（可人工补投）
	if cfg.PlatformBaseURL != "" && cfg.ServiceToken != "" {
		d := audit.NewDispatcher(audit.DispatcherConfig{
			Outbox:  audit.NewOutbox(db),
			BaseURL: cfg.PlatformBaseURL,
			Token:   cfg.ServiceToken,
			Log:     log,
		})
		go d.Run(context.Background(), 2*time.Second)
		log.Info("admin audit enabled",
			"module", cfg.Module, "tenant", cfg.TenantID,
			"endpoint", cfg.PlatformBaseURL+"/api/audit/ingest")
	} else {
		log.Warn("admin audit: dispatcher not started (missing platform_base_url or service token); " +
			"events will accumulate in outbox")
	}

	return &auditAdapter{rec: rec, module: cfg.Module}
}
