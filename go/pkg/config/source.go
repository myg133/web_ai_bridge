// Package config 提供配置来源的抽象。
//
// # 为什么需要抽象
//
// 现在配置散在 cmd/ai-bridge/main.go 里直接 os.Getenv。接入平台后，
// 站点策略（allowedOrigins / maxTrustLevel / defaultTrustLevel）改由平台
// 托管，需要换成 HTTP 拉取。若不抽象，改配置来源就要动 server 装配代码。
//
// 抽象后：
//
//	EnvSource       现在的行为（独立部署）
//	PlatformSource  平台下发（接入后）
//	CachedSource    包一层，实现 last-known-good 快照
//
// server.NewServer 只依赖 ConfigSource，不关心具体实现。
//
// # 边界
//
// 本包只负责「把配置读出来」，不负责：
//   - 配置的语义校验（由调用方按需做）
//   - 热加载的触发时机（Watch 只报告"有变化"，怎么处理由调用方定）
//   - 配置写入（平台契约规定写入只经平台 UI，我们不写）
package config

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/upstream"
)

// Settings 是框架的可配置项。
//
// 注意区分两类：
//   - 部署拓扑（Addr / ChatURL / EmbedJS）：**不属于**平台托管的配置，
//     它们是「这个进程怎么跑」。保留环境变量。
//   - 站点策略（AllowedOrigins / MaxTrustLevel / DefaultTrustLevel /
//     UpstreamMCP）：可变的业务策略，接入平台后由平台托管。
type Settings struct {
	// Addr 是监听地址（部署拓扑，不托管）。
	Addr string
	// ChatURL 是 agent 服务地址（部署拓扑，不托管）。
	ChatURL string
	// EmbedJS 是 embed.js 文件路径（部署拓扑，不托管）。
	EmbedJS string

	// AppID 是本模块在平台上的应用标识。
	//
	// 平台分配的 ID 可能是 UUID 形式（如 app-0e9cfb36-...）。
	// 它决定三件事：manifest 的 id、配置键前缀（app.<appId>.）、
	// 权限点前缀（<appId>:config:read）、API 路径（/api/apps/<appId>/...）。
	//
	// 留空时用 legacyAppID（"aibridge"），保证独立部署不受影响。
	AppID string

	// PermissionPrefix 是权限点的 module 段。
	//
	// 通常等于 AppID，但平台实际允许两者不同（实测：appId 为
	// aibridge-anchnet 时，平台已有权限点仍是 aibridge:config:read）。
	// 留空时回退到 legacyPermissionPrefix。
	PermissionPrefix string

	// TenantID 是租户标识。空串表示未启用租户（独立部署）。
	TenantID string

	// AllowedOrigins 是 WebSocket 握手的 Origin 白名单（站点策略）。
	AllowedOrigins []string
	// DefaultTrustLevel 是新会话的默认信任度（站点策略）。
	DefaultTrustLevel core.TrustLevel
	// MaxTrustLevel 是站点门禁上限（站点策略）。
	MaxTrustLevel core.TrustLevel
	// UpstreamMCP 是后端业务系统的 MCP 端点（站点策略）。
	UpstreamMCP []upstream.Spec

	// ConfigSource 记录配置来源，便于诊断（"env" / "platform"）。
	ConfigSource string
}

// Change 是一次配置变更的通知。
type Change struct {
	// Revision 是平台侧的配置版本号；EnvSource 恒为空。
	//
	// 用途：调用方据此判断「是不是比手上的新」。平台契约要求
	// revision 单调递增，不回退。
	Revision string
	// Settings 是变更后的完整配置（不是增量）。
	Settings Settings
}

// Source 是配置来源。
type Source interface {
	// Load 读取当前配置。
	//
	// 返回错误时调用方必须决定降级还是失败 —— 本包不替调用方做决定，
	// 因为「平台挂了要不要启动」是部署策略。
	Load(ctx context.Context) (Settings, error)

	// Watch 返回变更通知通道。
	//
	// 返回 nil 表示该来源不支持变更通知（如环境变量，改了要重启）。
	// 通道在 Source 生命周期内有效，由实现负责关闭。
	Watch() <-chan Change

	// Name 返回来源名称（诊断用）。
	Name() string
}

// EnvSource 从环境变量读配置。
//
// 这是独立部署（不接平台）的实现，也是接入平台前的过渡方案。
type EnvSource struct {
	// Getenv 可替换（测试用）。nil 时用 os.Getenv。
	Getenv func(string) string
}

// NewEnvSource 创建环境变量配置来源。
func NewEnvSource() *EnvSource { return &EnvSource{} }

func (e *EnvSource) getenv(key string) string {
	if e.Getenv != nil {
		return e.Getenv(key)
	}
	return os.Getenv(key)
}

// Name 返回 "env"。
func (e *EnvSource) Name() string { return "env" }

// Watch 返回 nil —— 环境变量改了必须重启，没有变更通知。
func (e *EnvSource) Watch() <-chan Change { return nil }

// Load 读取全部配置。
//
// 解析失败的项**保留零值**而不是报错：环境变量是人工配置，
// 一个拼错的值不应该让整个进程起不来（现有行为如此，保持一致）。
// 调用方按需校验关键项。
func (e *EnvSource) Load(_ context.Context) (Settings, error) {
	s := Settings{
		Addr:             e.getenv("AI_BRIDGE_ADDR"),
		ChatURL:          e.getenv("AI_BRIDGE_CHAT_URL"),
		EmbedJS:          e.getenv("AI_BRIDGE_EMBED_JS"),
		AppID:            ResolveAppID(firstNonEmpty(e.getenv("PLATFORM_APP_ID"), e.getenv("AIBRIDGE_APP_ID"))),
		PermissionPrefix: ResolvePermissionPrefix(e.getenv("PLATFORM_PERMISSION_PREFIX")),
		TenantID:         strings.TrimSpace(firstNonEmpty(e.getenv("PLATFORM_TENANT_ID"), e.getenv("AIBRIDGE_TENANT_ID"))),
		ConfigSource:     "env",
	}

	if origins := e.getenv("AI_BRIDGE_ALLOWED_ORIGINS"); origins != "" {
		s.AllowedOrigins = splitNonEmpty(origins)
	}
	if v := e.getenv("AI_BRIDGE_DEFAULT_TRUST"); v != "" {
		if lvl, err := core.ParseTrustLevel(v); err == nil && lvl != 0 {
			s.DefaultTrustLevel = lvl
		}
	}
	if v := e.getenv("AI_BRIDGE_MAX_TRUST"); v != "" {
		if lvl, err := core.ParseTrustLevel(v); err == nil && lvl != 0 {
			s.MaxTrustLevel = lvl
		}
	}
	if v := e.getenv("AI_BRIDGE_UPSTREAM_MCP"); v != "" {
		s.UpstreamMCP = ParseUpstreamSpecs(v)
	}
	return s, nil
}

// firstNonEmpty 返回第一个非空值（去空白后）。
//
// 用于变量名兼容：平台接入相关配置优先用 PLATFORM_* 前缀
// （与 PLATFORM_BASE_URL / PLATFORM_SERVICE_TOKEN 一致），
// 同时保留早期的 AIBRIDGE_* 名字，避免已部署实例失效。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// splitNonEmpty 把逗号分隔的列表切成非空项。
func splitNonEmpty(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// ParsePositiveInt 解析正整数，失败返回 0（供 TTL 等配置）。
func ParsePositiveInt(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// ParseUpstreamSpecs 解析 AI_BRIDGE_UPSTREAM_MCP 的 JSON 数组。
//
// 格式：
//
//	'[{"name":"erp","url":"http://erp/mcp","prefix":"erp","trustCap":3}]'
//
// 解析失败返回 nil（调用方应记录告警）—— 一个写错的上游配置
// 不该让整个框架起不来，但也不能静默变成"没有上游工具"，
// 所以调用方必须检查返回长度与原始输入是否匹配。
func ParseUpstreamSpecs(raw string) []upstream.Spec {
	var specs []upstream.Spec
	if err := json.Unmarshal([]byte(raw), &specs); err != nil {
		return nil
	}
	return specs
}
