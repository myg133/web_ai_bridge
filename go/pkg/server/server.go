// Package server 是 AI-Bridge 的 IO 层：WebSocket 接入、MCP 暴露与会话管理。
package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/upstream"
)

// Config 是 Server 的配置。
type Config struct {
	// ToolTimeout 是页面工具的默认执行超时。
	ToolTimeout time.Duration

	// ChatHandler 是对话回合处理器。为 nil 时浏览器发的 chat.message
	// 会收到一条 chat.error（而不是被静默丢弃）。
	ChatHandler core.ChatHandler
	// RemoteChatURL 非空时，用跨进程形态（HTTP+SSE）替代 ChatHandler。
	// 两者同时设置时 ChatHandler 优先。
	RemoteChatURL string

	// AllowedOrigins 是 WebSocket 握手的 Origin 白名单。
	//
	// 生产环境**必须**配置。为空时不校验任何 Origin —— 任意站点都能
	// 连上来并以自报的 Site / UserID 加入会话，构成跨租户风险。
	// 支持 coder/websocket 的模式语法（如 "acme.com"、"*.acme.com"）。
	AllowedOrigins []string

	// DefaultTrustLevel 是新会话的默认信任度。0 表示 core.TrustAssist。
	DefaultTrustLevel core.TrustLevel

	// MaxTrustLevel 是允许的最高信任度（站点策略上限）。
	// 0 表示 core.TrustAct（不额外限制）。
	// 客户端声明的信任度会被收敛到 [1, MaxTrustLevel]。
	MaxTrustLevel core.TrustLevel

	// Auditor 是审计日志输出。为 nil 时不记录（仅保留指标）。
	// 默认实现见 NewSlogAuditor。
	Auditor Auditor

	// Assets 是 embed 形态（M4）的前端构建产物。
	// 为空时不提供 /embed.js，接入方会收到 404 而不是空响应。
	Assets Assets

	// AdminAudit 接收**管理操作**的审计事件。
	//
	// 与 Auditor 的区别：
	//   Auditor     工具调用 / 对话回合，**高频**（可能上千/分钟），
	//               平台配额 600/分钟 —— 因此默认不进审计链
	//   AdminAudit  管理动作（KillRun / 改配置 / 重同步上游），**低频**，
	//               进平台审计链（audit.management 能力）
	//
	// 为 nil 时不做管理审计（独立部署或未配 DB）。
	AdminAudit AdminEventSink

	// ReadyChecks 是 /readyz 要检查的依赖。
	//
	// 与 /healthz 的区别（契约要求）：
	//   /healthz  只报告进程活着，**不查依赖**
	//   /readyz   查依赖是否就绪，失败返回 503 + 逐项结果
	//
	// 为什么分开：k8s 的 liveness 用 /healthz（进程挂了才重启），
	// readiness 用 /readyz（依赖没就绪就不接流量）。混用会导致
	// 平台抖动时把进程反复重启。
	ReadyChecks []ReadyCheck

	// UpstreamMCP 是外部 MCP 端点（后端业务系统）。
	//
	// 框架启动时拉取它们的 tools/list，按前缀注册成服务端工具，
	// 调用时转发回去。这样后端工具同样受信任度门禁约束 ——
	// 若让 agent 直连上游，order.create 就能绕过用户授权。
	UpstreamMCP []upstream.Spec
}

// Server 组装所有 IO 组件。
type Server struct {
	log      *slog.Logger
	cfg      Config
	registry *core.Registry
	hub      *Hub
	mcp      *MCPHandler
	relay    *ChatRelay
	mux      *http.ServeMux
}

// NewServer 创建 Server。
func NewServer(log *slog.Logger, cfg Config) *Server {
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = core.DefaultTimeout
	}
	reg := core.NewRegistry()
	hub := NewHubWithTimeout(log, reg, nil, cfg.ToolTimeout)
	mcp := NewMCPHandler(hub)

	// 对话回路：Config 里配了 handler 就接上，否则 WS 层会明确报错。
	relay := NewChatRelay(log, hub)
	switch {
	case cfg.ChatHandler != nil:
		relay.SetHandler(cfg.ChatHandler)
	case cfg.RemoteChatURL != "":
		relay.SetHandler(NewRemoteChatHandler(cfg.RemoteChatURL))
	}
	hub.SetChatRelay(relay)
	if cfg.Auditor != nil {
		hub.SetAuditor(cfg.Auditor)
	}
	hub.SetTrustPolicy(cfg.DefaultTrustLevel, cfg.MaxTrustLevel)

	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandlerWithOrigins(log, hub, cfg.AllowedOrigins))
	mux.Handle("/mcp/", mcp)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/readyz", readinessHandler(log, cfg.ReadyChecks))
	srv := &Server{
		log:      log,
		cfg:      cfg,
		registry: reg,
		hub:      hub,
		mcp:      mcp,
		relay:    relay,
		mux:      mux,
	}
	srv.serveAssets(mux)

	// 上游工具重同步：POST /admin/upstream/resync
	//
	// 上游工具表变化时（后端发布新工具）由运维或定时任务触发。
	// 不做自动轮询：多一个后台循环就多一类故障源，且工具表变化不频繁。
	if len(cfg.UpstreamMCP) > 0 {
		mux.HandleFunc("/admin/upstream/resync", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "POST required", http.StatusMethodNotAllowed)
				return
			}
			counts := upstream.Sync(r.Context(), srv.log, srv.registry, cfg.UpstreamMCP)

			// 管理事件进审计链（低频，不占平台配额）
			if cfg.AdminAudit != nil {
				before := map[string]any{"upstreams": upstreamNames(cfg.UpstreamMCP)}
				after := map[string]any{}
				for name, n := range counts {
					after[name] = n
				}
				cfg.AdminAudit.Record(r.Context(), AdminEvent{
					// 只写 `<domain>.<verb>`；上报层会拼成
					// `<module>.<domain>.<verb>`（契约 §8.1 要求三段）。
					Action:       "upstream.resync",
					ResourceType: "upstream",
					ResourceID:   "all",
					Result:       AdminResultSuccess,
					ActorType:    "system",
					Before:       before,
					After:        after,
					ChangedKeys:  []string{"tools"},
				})
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"synced": counts})
		})
	}

	// 指标端点：JSON 格式，宿主可抓取或转 Prometheus。
	// 不包含任何凭证或 PII。
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(srv.hub.Metrics().Snapshot())
	})

	// 上游工具注册：同步拉取。失败不阻止启动 ——
	// 后端服务暂时不可用不应该让框架整体起不来，只是没有那些工具。
	if len(cfg.UpstreamMCP) > 0 {
		upstream.Sync(context.Background(), log, reg, cfg.UpstreamMCP)
	}

	return srv
}

// ChatRelay 暴露对话中继，供同进程形态的宿主注入 handler。
func (s *Server) ChatRelay() *ChatRelay { return s.relay }

// Registry 暴露工具注册表，供宿主注册服务端工具。
func (s *Server) Registry() *core.Registry { return s.registry }

// Hub 暴露会话中心。
func (s *Server) Hub() *Hub { return s.hub }

// Handler 返回 HTTP 处理器。
func (s *Server) Handler() http.Handler { return s.mux }

// AdminEventSink 接收管理事件。
//
// 接口定义在 server 侧、实现在 main 侧：server 不应该依赖 pkg/store/pkg/audit
// （那会把数据库耦合进 IO 层）。
//
// 实现方负责：脱敏 before/after、生成全局唯一 eventId、写 outbox。
type AdminEventSink interface {
	Record(ctx context.Context, ev AdminEvent)
}

// AdminEvent 是一次管理操作。
type AdminEvent struct {
	// Action 只写 `<domain>.<verb>`，如 "upstream.resync"。
	//
	// 上报实现负责拼成契约要求的三段 `<module>.<domain>.<verb>` ——
	// server 层不知道 module（那是部署配置），拼前缀是 sink 的职责。
	//
	// ⚠️ domain 不得使用平台保留前缀（app/audit/config/iam/key/login/logout/
	// mfa/notify/oauth/org/rbac/sso/storage/tenant/user），否则 422
	// AUDIT_ACTION_RESERVED。
	Action string
	// ResourceType 是被操作对象的类型，如 "upstream"。
	ResourceType string
	// ResourceID 是被操作对象的标识。
	ResourceID string
	// Result 是 "success" 或 "failure"。
	Result string
	// ErrorCode 在 Result=failure 时填写。
	ErrorCode string
	// ActorType 通常是 "system"（运维脚本 / 平台调用）。
	ActorType string
	// ActorID 是可选的调用者标识。
	ActorID string
	// Before / After 是变更前后快照。**实现方必须脱敏**。
	Before map[string]any
	After  map[string]any
	// ChangedKeys 是被修改的键。
	ChangedKeys []string
}

// 结果常量。
const (
	AdminResultSuccess = "success"
	AdminResultFailure = "failure"
)

// ReadyCheck 是一个就绪检查项。
type ReadyCheck struct {
	// Name 是检查项名称（出现在 /readyz 响应里）。
	Name string
	// Check 返回 nil 表示就绪。ctx 带短超时（单次检查不应阻塞就绪判断）。
	Check func(ctx context.Context) error
}

// readyCheckTimeout 是单次检查的超时。
//
// 就绪探测必须是**快**的：k8s 默认 periodSeconds=10、timeoutSeconds=1。
// 依赖检查慢于这个值会导致探针本身变成故障源。
const readyCheckTimeout = 2 * time.Second

// readinessHandler 返回 /readyz 的处理器。
//
// 响应形态：
//
//	全部就绪  200 {"status":"ok","checks":[...]}
//	任一失败  503 {"status":"fail","checks":[{name,ok,error}]}
//
// 503 是契约通用组测试项 #7 的硬要求（依赖断开时返回 503）。
func readinessHandler(log *slog.Logger, checks []ReadyCheck) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		type result struct {
			Name  string `json:"name"`
			OK    bool   `json:"ok"`
			Error string `json:"error,omitempty"`
		}
		results := make([]result, 0, len(checks))
		allOK := true

		for _, c := range checks {
			ctx, cancel := context.WithTimeout(r.Context(), readyCheckTimeout)
			err := c.Check(ctx)
			cancel()

			res := result{Name: c.Name, OK: err == nil}
			if err != nil {
				res.Error = err.Error()
				allOK = false
				log.Debug("readiness check failed", "check", c.Name, "err", err)
			}
			results = append(results, res)
		}

		w.Header().Set("Content-Type", "application/json")
		status := http.StatusOK
		body := map[string]any{"status": "ok", "checks": results}
		if !allOK {
			status = http.StatusServiceUnavailable
			body["status"] = "fail"
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
}

// upstreamNames 取上游名称列表（审计 before 快照用）。
func upstreamNames(specs []upstream.Spec) []string {
	out := make([]string, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.Name)
	}
	return out
}
