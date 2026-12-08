// Command ai-bridge 以独立进程形态运行 AI-Bridge 服务端。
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

	"github.com/aibridge/ai-bridge/go/pkg/audit"
	"github.com/aibridge/ai-bridge/go/pkg/config"
	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/server"
	"github.com/aibridge/ai-bridge/go/pkg/store"
	"github.com/aibridge/ai-bridge/go/pkg/store/dialect"
	"github.com/aibridge/ai-bridge/go/pkg/store/migrate"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	// 配置来源：默认环境变量（独立部署），可选平台托管。
	//
	//	AIBRIDGE_CONFIG_SOURCE=env       （默认）环境变量
	//	AIBRIDGE_CONFIG_SOURCE=platform  平台托管
	//
	// platform 模式需要：
	//	PLATFORM_BASE_URL / PLATFORM_SERVICE_TOKEN / AIBRIDGE_TENANT_ID
	//	以及可选的 AIBRIDGE_CONFIG_SNAPSHOT（快照路径）
	//
	// **不接平台时必须功能完整** —— 这是产品的硬承诺，
	// 由 TestServerStartsWithoutPlatform 持续守护。
	envSettings, _ := config.NewEnvSource().Load(context.Background())
	src, err := buildConfigSource(log, envSettings)
	if err != nil {
		log.Error("build config source failed", "err", err)
		os.Exit(1)
	}
	settings, err := src.Load(context.Background())
	if err != nil {
		// platform 模式无快照且平台不可用 → 这里必须退出（fail closed）。
		// 不能静默用内置默认值：那会让配了门禁的站点悄悄放宽。
		log.Error("load config failed", "source", src.Name(), "err", err)
		os.Exit(1)
	}
	log.Info("config loaded", "source", settings.ConfigSource,
		"tenantId", settings.TenantID, "maxTrust", settings.MaxTrustLevel.String())

	// 平台模式下启动配置热更新：
	//   - 事件长轮询（加速信号，收到即刷）
	//   - 30s 轮询兜底（契约 §9.6；事件丢了也能收敛）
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

	// 持久化 + 管理审计（可选）
	//
	// 未配 AIBRIDGE_DB_KIND 时完全跳过：审计是**旁路能力**，
	// 不能因为没配数据库就让服务起不来。
	auditRecorder, dbHandle, dbErr := setupAudit(log, settings)
	if dbErr != nil {
		// 配了 DB 但连不上/迁移失败 → 启动失败。
		// 静默降级会让"以为有审计"变成"实际没有"，比直接失败更危险。
		log.Error("audit setup failed", "err", dbErr)
		os.Exit(1)
	}
	if auditRecorder != nil && auditRecorder.Enabled() {
		cfg.AdminAudit = auditSink{rec: auditRecorder, module: settings.AppID}
		log.Info("admin audit enabled", "module", settings.AppID, "tenant", settings.TenantID)
	}

	// 就绪检查（/readyz）：与 /healthz 分开 ——
	// liveness 只关心进程活着，readiness 关心依赖可用。
	if dbHandle != nil {
		cfg.ReadyChecks = append(cfg.ReadyChecks, server.ReadyCheck{
			Name:  "database",
			Check: func(ctx context.Context) error { return dbHandle.Ping(ctx) },
		})
	}
	if cs, ok := src.(*config.CachedSource); ok {
		cfg.ReadyChecks = append(cfg.ReadyChecks, server.ReadyCheck{
			Name: "config",
			Check: func(ctx context.Context) error {
				_, err := cs.Load(ctx)
				return err
			},
		})
	}

	srv := server.NewServer(log, cfg)
	// 租户标识：空串表示未启用（独立部署）。
	// 必须在任何页面接入前设置 —— 它影响会话键的构造。
	if settings.TenantID != "" {
		srv.Hub().SetTenantID(settings.TenantID)
		log.Info("tenant scoping enabled", "tenantId", settings.TenantID)
	}

	// 平台模式下启动配置热更新：
	//   - 事件长轮询（加速信号，收到即刷）
	//   - TTL 轮询兜底（契约 §9.6；事件丢了也能收敛）
	// 必须在 srv 创建之后 —— 热更新要能调用 Hub 应用新策略。
	if cs, ok := src.(*config.CachedSource); ok {
		go watchConfig(log, cs, srv)
		startEventPoller(log, cs, srv, settings.AppID)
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

// buildConfigSource 按环境变量选择配置来源。
//
// 默认 env（独立部署）。选 platform 时缺参数直接报错 ——
// 半配置的平台模式比不接平台更危险（可能静默用错租户）。
func buildConfigSource(log *slog.Logger, envSettings config.Settings) (config.Source, error) {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("AIBRIDGE_CONFIG_SOURCE")))
	if mode == "" || mode == "env" {
		return config.NewEnvSource(), nil
	}
	if mode != "platform" {
		return nil, fmt.Errorf("unknown AIBRIDGE_CONFIG_SOURCE %q (want env|platform)", mode)
	}

	baseURL := os.Getenv("PLATFORM_BASE_URL")
	token := os.Getenv("PLATFORM_SERVICE_TOKEN")
	snapshot := os.Getenv("AIBRIDGE_CONFIG_SNAPSHOT")
	if snapshot == "" {
		// 默认放在当前目录，避免"忘了配快照"导致平台抖动时起不来
		snapshot = "aibridge-config-snapshot.json"
	}

	platform, err := config.NewPlatformSource(config.PlatformConfig{
		BaseURL:  baseURL,
		Token:    token,
		AppID:    envSettings.AppID,
		TenantID: envSettings.TenantID,
		Deploy:   envSettings, // 部署拓扑来自 env
		Log:      log,
	})
	if err != nil {
		return nil, err
	}
	log.Info("config source: platform", "baseURL", baseURL,
		"appId", envSettings.AppID, "tenantId", envSettings.TenantID, "snapshot", snapshot)
	return config.NewCachedSource(config.CachedConfig{
		Platform: platform,
		Path:     snapshot,
		Log:      log,
	}), nil
}

// watchConfig 在配置变更时应用新策略到运行中的 Hub。
//
// 只处理**信任度策略**（maxTrustLevel / defaultTrustLevel）。
// allowedOrigins 无法运行期生效 —— Origin 白名单在 WS 握手时使用，
// 换白名单需要重建 handler，代价远大于收益（重启即可）。
func watchConfig(log *slog.Logger, src *config.CachedSource, srv *server.Server) {
	ch := src.Watch()
	if ch == nil {
		return
	}
	for range ch {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s, err := src.Load(ctx)
		cancel()
		if err != nil {
			log.Warn("config reload failed", "err", err)
			continue
		}
		applyTrustPolicy(log, srv, s)
	}
}

// applyTrustPolicy 把新的信任度策略应用到运行中的 Hub，并通知受影响会话。
func applyTrustPolicy(log *slog.Logger, srv *server.Server, s config.Settings) {
	hub := srv.Hub()

	// 未配置时用默认值（与启动路径一致）
	maximum := s.MaxTrustLevel
	if maximum == 0 {
		maximum = core.TrustAct
	}
	def := s.DefaultTrustLevel
	if def == 0 {
		def = core.TrustAssist
	}

	change, err := hub.ApplyTrustPolicy(def, maximum)
	if err != nil {
		log.Error("apply trust policy failed", "err", err)
		return
	}

	log.Info("trust policy applied",
		"maxTrust", change.MaxLevel.String(),
		"defaultTrust", change.DefaultLevel.String(),
		"lowered", change.Lowered,
		"clampedSessions", change.Clamped)

	// 被降级的会话必须通知前端 —— 否则用户看到的仍是旧档位，
	// 点下去会失败且不明白原因。
	//
	// 下发的是该会话**实际生效**的信任度（收敛后等于新门禁），
	// 而不是笼统的门禁上限：前端据此判断"我当前在哪一档"。
	for _, sid := range change.Affected {
		hub.BroadcastToSession(sid, server.Outbound{
			Type:          "trust.changed",
			TrustLevel:    change.MaxLevel.String(),
			MaxTrustLevel: change.MaxLevel.String(),
		})
	}
}

// startEventPoller 启动平台事件长轮询。
//
// 事件是**加速信号**：收到就立即刷新配置，收不到则靠 TTL/轮询收敛
// （契约 §9.10）。因此轮询协程永不退出、永不因错误停止服务。
func startEventPoller(log *slog.Logger, cs *config.CachedSource, srv *server.Server, appID string) {
	poller := config.NewEventPoller(config.PollerConfig{
		BaseURL: os.Getenv("PLATFORM_BASE_URL"),
		Token:   os.Getenv("PLATFORM_SERVICE_TOKEN"),
		AppID:   appID,
		Log:     log,
		OnConfigChanged: func(ev config.Event) {
			log.Info("config.changed received, notifying refresher", "revision", ev.Revision)
			// 只做通知，**实际刷新交给 watchConfig**（它监听同一个 channel）。
			//
			// 为什么不在这里直接 Load + apply：那会让同一次变更被执行两遍
			// （这里一次 + watchConfig 一次），导致重复拉配置、重复应用、
			// 日志里出现两条 trust policy applied（实测踩到）。
			//
			// NotifyChanged 会同时：
			//   1. 设置 forceNext（下一次 Load 绕 ETag 全量拉）
			//   2. 唤醒 watchConfig
			cs.NotifyChanged(ev.Revision)
		},
	})
	go poller.Run(context.Background())
}

// auditSink 把 server.AdminEvent 转成 audit.EventSpec。
//
// 适配层放在 main：server 不依赖 pkg/audit，pkg/audit 不依赖 server。
type auditSink struct {
	rec    *audit.Recorder
	module string
}

func (a auditSink) Record(ctx context.Context, ev server.AdminEvent) {
	a.rec.Record(ctx, audit.EventSpec{
		// 拼成契约要求的三段 `<module>.<domain>.<verb>`：
		// 平台审计表没有「来源模块」列，靠前缀区分来源（§8.1）。
		Action:       a.module + "." + ev.Action,
		ResourceType: ev.ResourceType,
		ResourceID:   ev.ResourceID,
		Result:       ev.Result,
		ErrorCode:    ev.ErrorCode,
		ActorType:    ev.ActorType,
		ActorID:      ev.ActorID,
		Before:       ev.Before,
		After:        ev.After,
		ChangedKeys:  ev.ChangedKeys,
	})
}

// setupAudit 按需初始化数据库、跑迁移、启动投递器。
//
// 返回的 recorder 可能为 nil（未配置 DB）。
// 返回的 db 用于 /readyz 检查。
func setupAudit(log *slog.Logger, settings config.Settings) (*audit.Recorder, *store.DB, error) {
	kind := strings.TrimSpace(os.Getenv("AIBRIDGE_DB_KIND"))
	dsn := strings.TrimSpace(os.Getenv("AIBRIDGE_DB_DSN"))
	if kind == "" && dsn == "" {
		log.Info("audit disabled (AIBRIDGE_DB_KIND / AIBRIDGE_DB_DSN not set)")
		return nil, nil, nil
	}
	if kind == "" || dsn == "" {
		return nil, nil, fmt.Errorf(
			"audit requires both AIBRIDGE_DB_KIND (sqlite|postgres) and AIBRIDGE_DB_DSN")
	}

	dbKind, err := dialect.ParseKind(kind)
	if err != nil {
		return nil, nil, err
	}
	db, err := store.Open(context.Background(), store.Config{
		Kind: dbKind, DSN: dsn, Log: log,
	})
	if err != nil {
		return nil, nil, err
	}

	// 建表（幂等）
	runner, err := migrate.New(db, log, []migrate.Migrate{audit.Migration()})
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	if _, err := runner.Up(context.Background()); err != nil {
		_ = db.Close()
		return nil, nil, err
	}

	rec := audit.NewRecorder(audit.RecorderConfig{
		DB:       db,
		Module:   settings.AppID,
		TenantID: settings.TenantID,
		Log:      log,
	})

	// 投递器：只有配了平台地址与令牌才启动
	baseURL := strings.TrimSpace(os.Getenv("PLATFORM_BASE_URL"))
	token := strings.TrimSpace(os.Getenv("PLATFORM_SERVICE_TOKEN"))
	if baseURL != "" && token != "" {
		d := audit.NewDispatcher(audit.DispatcherConfig{
			Outbox:  audit.NewOutbox(db),
			BaseURL: baseURL,
			Token:   token,
			Log:     log,
		})
		go d.Run(context.Background(), 2*time.Second)
		log.Info("audit dispatcher started", "endpoint", baseURL+"/api/audit/ingest")
	} else {
		log.Warn("audit dispatcher not started (missing PLATFORM_BASE_URL or SERVICE_TOKEN); " +
			"events will accumulate in outbox")
	}

	return rec, db, nil
}
