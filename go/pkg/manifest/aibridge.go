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
func AIBridge(appID, baseURL, version string) *Manifest {
	appID = config.ResolveAppID(appID)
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
			Kind:          "remote",
			BaseURL:       baseURL,
			HealthPath:    "/healthz",
			ReadyPath:     "/readyz",
			Contract:      "1.0",
			Reachability:  "outbound-only", // 平台无入站签名，我们只做出站调用
			EventDelivery: "long-poll",
			BusinessPath:  "none",
			Routes:        nil, // 不暴露任何 /api/aibridge/* 端点
		},
		Admin:      adminSpec(appID),
		ErrorCodes: errorCodes(),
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
			Default:        "act",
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

// errorCodes 是应用自定义错误码。
//
// 只注册**确实会出现在响应里**的码。未注册的码不能出现在响应中
// （契约 §5），因此这里的清单必须与代码里的错误分支一致。
func errorCodes() []ErrorCode {
	return []ErrorCode{
		{
			Code:       "AIBRIDGE_ORIGIN_NOT_ALLOWED",
			HTTPStatus: 403,
			MessageKey: "aibridge.error.originNotAllowed",
		},
		{
			Code:       "AIBRIDGE_TRUST_INSUFFICIENT",
			HTTPStatus: 403,
			MessageKey: "aibridge.error.trustInsufficient",
		},
		{
			Code:       "AIBRIDGE_SESSION_NOT_FOUND",
			HTTPStatus: 404,
			MessageKey: "aibridge.error.sessionNotFound",
		},
	}
}
