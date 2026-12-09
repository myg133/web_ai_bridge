package manifest

import "github.com/aibridge/ai-bridge/go/pkg/config"

// AIBridge 返回 AI-Bridge 的应用描述。
//
// # 能力取舍
//
// 声明：manifest + config + admin-ui + events + audit.management
//
// 不声明：
//   - proxy.http：平台无入站签名（INTEGRATION-GUIDE §12），管理页拿不到
//     我们的运行数据。因此管理页只做**配置表单**，没有会话列表 / KillRun。
//   - identity / authorization：不接平台身份认证业务用户（红线：嵌入形态 C
//     的第三方站点无法接平台 IAM）。
//   - audit.business：工具调用是高频事件（可能上千/分钟），
//     平台配额 600/分钟。只报管理操作（audit.management）。
//   - observability：平台只做汇聚与跳转，我们已有 /metrics，不急。
//
// # 配置项取舍
//
// 只托管**站点策略**（可变的业务配置）。部署拓扑（监听地址、agent 服务
// 地址、embed.js 路径）保留环境变量 —— 它们是「这个进程怎么跑」，
// 平台不管，进了数据库反而让运维更糟（改端口要改库）。
//
// upstreamMCP 也暂留环境变量：它是数组+对象的复杂结构，
// 契约的 schema 子集（深度≤4、不支持 oneOf）能否表达需要实测，
// 且它是运维配置而非业务策略。
// PlaceholderBaseURL 是 outbound-only 场景下的占位 baseUrl。
//
// 为什么不用平台地址：我们的 baseUrl 若指向平台自身，而平台的
// /internal/events 被 SPA catch-all 接管（返回 200 + HTML），
// 一旦平台启用 webhook 投递（BASE_EVENT_OUTBOX=1）就会 POST 到自己、
// 收到 200、判定"投递成功" —— 事件**静默丢失**且无死信告警。
//
// 用 .invalid（RFC 2606 保留 TLD，永不解析）能保证：一旦误发，
// 立即连接失败 → 平台重试 → 进死信 → 有告警可查。
const PlaceholderBaseURL = "http://aibridge.invalid"

func AIBridge(appID, baseURL, version string) *Manifest {
	appID = config.ResolveAppID(appID)
	if baseURL == "" {
		baseURL = PlaceholderBaseURL
	}
	return &Manifest{
		ID:      appID,
		Name:    "AI Bridge",
		Version: version,
		Enabled: true,
		Capabilities: []string{
			CapManifest,
			CapConfig,
			CapAdminUI,
			CapEvents,
			CapAuditManagement,
		},
		Permissions: []Permission{
			{Code: config.Permission(appID, "config", "read"), Name: "查看 AI 助手设置", Type: "menu"},
			{Code: config.Permission(appID, "config", "write"), Name: "修改 AI 助手设置", Type: "button"},
		},
		Menus: []Menu{
			{
				Label: "AI 助手设置",
				Icon:  "sparkle",
				Route: "/admin/apps/" + appID + "/settings",
				Perm:  config.Permission(appID, "config", "read"),
			},
		},
		Dependencies: []string{},
		Config:       configSpec(appID),
		Runtime: Runtime{
			Kind:       "remote",
			BaseURL:    baseURL,
			HealthPath: "/healthz",
			ReadyPath:  "/readyz",
			Contract:   "1.0",
			// 平台当前没有入站签名链路（INTEGRATION-GUIDE §12），
			// 我方不暴露任何端点。必须声明 outbound-only ——
			// 写成 bidirectional 会让平台尝试推 webhook 与拉 proxy，
			// 全部失败并进死信。
			Reachability:  "outbound-only",
			EventDelivery: "long-poll",
			// baseUrl 见 PlaceholderBaseURL 的说明：必须是不可路由地址，
			// 不能填平台自身（否则平台误发 webhook 时会静默"成功"）。
			BusinessPath: "none",
			// 必须用空切片而非 nil：Go 的 nil slice 序列化成 null，
			// 平台反序列化要求 sequence（实测返回 422
			// "runtime.routes: invalid type: null, expected a sequence"）。
			Routes: []Route{},
		},
		Admin: adminSpec(appID),
		// ErrorCodes 留空：我方是 outbound-only，不提供任何入站 API，
		// 因此不会有 HTTP 错误码出现在平台响应里。声明未使用的码
		// 会误导平台侧的排障（以为能查到这些码）。
		//
		// 同样用空切片而非 nil —— 平台要求 sequence 而非 null。
		ErrorCodes: []ErrorCode{},
	}
}

// configSpec 定义三个站点策略配置键。
func configSpec(appID string) ConfigSpec {
	return ConfigSpec{
		config.ConfigKey(appID, config.SuffixMaxTrustLevel): {
			Type:           "enum",
			Scopes:         []string{"platform", "tenant"},
			UserEditable:   false,
			LabelKey:       "aibridge.config.maxTrustLevel.label",
			DescriptionKey: "aibridge.config.maxTrustLevel.desc",
			// 门禁上限默认 act：设成 assist 会让站点**永远不允许提交**，
			// 而 act 档是产品核心能力（用户仍需主动授权才生效）。
			Default: "act",
			Options: []Option{
				{Value: "guide", LabelKey: "aibridge.trust.guide"},
				{Value: "assist", LabelKey: "aibridge.trust.assist"},
				{Value: "act", LabelKey: "aibridge.trust.act"},
			},
			Group: "trust",
			Order: 10,
		},
		config.ConfigKey(appID, config.SuffixDefaultTrustLevel): {
			Type:           "enum",
			Scopes:         []string{"platform", "tenant"},
			UserEditable:   false,
			LabelKey:       "aibridge.config.defaultTrustLevel.label",
			DescriptionKey: "aibridge.config.defaultTrustLevel.desc",
			Default:        "assist",
			Options: []Option{
				{Value: "guide", LabelKey: "aibridge.trust.guide"},
				{Value: "assist", LabelKey: "aibridge.trust.assist"},
				{Value: "act", LabelKey: "aibridge.trust.act"},
			},
			Group: "trust",
			Order: 20,
		},
		config.ConfigKey(appID, config.SuffixAllowedOrigins): {
			Type:           "stringList",
			Scopes:         []string{"platform", "tenant"},
			UserEditable:   false,
			LabelKey:       "aibridge.config.allowedOrigins.label",
			DescriptionKey: "aibridge.config.allowedOrigins.desc",
			Default:        []any{},
			Group:          "security",
			Order:          10,
		},
	}
}

// adminSpec 是管理面描述：一个页面、两个表单区块。
//
// 只有 config 数据源 —— 没有 table / stats（那需要 proxy 数据源，
// 平台无入站签名，见能力取舍）。
func adminSpec(appID string) *Admin {
	return &Admin{
		Version: "1.1",
		Pages: []Page{
			{
				ID:         "settings",
				Placement:  "app",
				Title:      "AI 助手设置",
				Icon:       "sparkle",
				Permission: config.Permission(appID, "config", "read"),
				Sections: []Section{
					{
						Component: "form",
						Title:     "信任策略",
						Source:    &DataSource{Type: "config", Scope: "tenant"},
						Fields: []Field{
							{
								Key:      config.ConfigKey(appID, config.SuffixMaxTrustLevel),
								Label:    "最高信任度",
								Type:     "select",
								Options:  []string{"guide", "assist", "act"},
								Required: true,
							},
							{
								Key:      config.ConfigKey(appID, config.SuffixDefaultTrustLevel),
								Label:    "默认信任度",
								Type:     "select",
								Options:  []string{"guide", "assist", "act"},
								Required: true,
							},
						},
					},
					{
						Component: "form",
						Title:     "来源白名单",
						Source:    &DataSource{Type: "config", Scope: "tenant"},
						Fields: []Field{
							{
								Key:   config.ConfigKey(appID, config.SuffixAllowedOrigins),
								Label: "允许的来源",
								Type:  "stringList",
							},
						},
					},
				},
			},
		},
	}
}
