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

	"github.com/aibridge/ai-bridge/go/pkg/config"
	"github.com/aibridge/ai-bridge/go/pkg/server"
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
	if cs, ok := src.(*config.CachedSource); ok {
		go watchConfig(log, cs)
		startEventPoller(log, cs, settings.TenantID)
	}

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
		AppID:    "aibridge",
		TenantID: envSettings.TenantID,
		Deploy:   envSettings, // 部署拓扑来自 env
	})
	if err != nil {
		return nil, err
	}
	log.Info("config source: platform", "baseURL", baseURL,
		"tenantId", envSettings.TenantID, "snapshot", snapshot)
	return config.NewCachedSource(config.CachedConfig{
		Platform: platform,
		Path:     snapshot,
		Log:      log,
	}), nil
}

// watchConfig 处理配置变更通知，并在变化时记录新值。
//
// 注意：**本期不做运行期热替换** —— 改信任度门禁需要同步给 Hub，
// 而 Hub 的门禁在启动时设置。热替换的正确做法是给 Hub 加
// SetTrustPolicy 的并发安全调用并处理"已有会话"的收敛。
// 本期先记录日志，让人能看到"平台改了但需要重启"。
func watchConfig(log *slog.Logger, src *config.CachedSource) {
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
		log.Info("config changed (restart required to apply trust policy)",
			"source", s.ConfigSource,
			"maxTrust", s.MaxTrustLevel.String(),
			"defaultTrust", s.DefaultTrustLevel.String(),
			"origins", len(s.AllowedOrigins))
	}
}

// startEventPoller 启动平台事件长轮询。
//
// 事件是**加速信号**：收到就立即刷新配置，收不到则靠 TTL/轮询收敛
// （契约 §9.10）。因此轮询协程永不退出、永不因错误停止服务。
func startEventPoller(log *slog.Logger, cs *config.CachedSource, tenantID string) {
	poller := config.NewEventPoller(config.PollerConfig{
		BaseURL: os.Getenv("PLATFORM_BASE_URL"),
		Token:   os.Getenv("PLATFORM_SERVICE_TOKEN"),
		AppID:   "aibridge",
		Log:     log,
		OnConfigChanged: func(ev config.Event) {
			log.Info("config.changed received, refreshing", "revision", ev.Revision)
			// 通知 CachedSource：下一次 Load 会重新回源（清 TTL 计时）
			cs.NotifyChanged(ev.Revision)
		},
	})
	go poller.Run(context.Background())
}
