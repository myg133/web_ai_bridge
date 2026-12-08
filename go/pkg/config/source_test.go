package config

import (
	"context"
	"testing"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// envOf 用 map 构造一个假的 Getenv。
func envOf(m map[string]string) *EnvSource {
	return &EnvSource{Getenv: func(k string) string { return m[k] }}
}

// TestEnvSourceReadsAllKeys 断言七个环境变量都被读取。
func TestEnvSourceReadsAllKeys(t *testing.T) {
	src := envOf(map[string]string{
		"AI_BRIDGE_ADDR":            ":9999",
		"AI_BRIDGE_CHAT_URL":        "http://agent/chat",
		"AI_BRIDGE_EMBED_JS":        "/tmp/embed.js",
		"AIBRIDGE_TENANT_ID":        "qingchuan",
		"AI_BRIDGE_ALLOWED_ORIGINS": "https://a.com, https://b.com ,",
		"AI_BRIDGE_DEFAULT_TRUST":   "guide",
		"AI_BRIDGE_MAX_TRUST":       "assist",
		"AI_BRIDGE_UPSTREAM_MCP":    `[{"name":"erp","url":"http://erp/mcp","prefix":"erp"}]`,
	})

	s, err := src.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Addr != ":9999" || s.ChatURL != "http://agent/chat" || s.EmbedJS != "/tmp/embed.js" {
		t.Fatalf("deployment settings wrong: %+v", s)
	}
	if s.TenantID != "qingchuan" {
		t.Fatalf("tenant = %q", s.TenantID)
	}
	// 空项被丢弃，空白被 trim
	if len(s.AllowedOrigins) != 2 || s.AllowedOrigins[0] != "https://a.com" {
		t.Fatalf("origins = %v", s.AllowedOrigins)
	}
	if s.DefaultTrustLevel != core.TrustGuide || s.MaxTrustLevel != core.TrustAssist {
		t.Fatalf("trust = %v/%v", s.DefaultTrustLevel, s.MaxTrustLevel)
	}
	if len(s.UpstreamMCP) != 1 || s.UpstreamMCP[0].Name != "erp" {
		t.Fatalf("upstream = %+v", s.UpstreamMCP)
	}
}

// TestEnvSourceToleratesBadValues 断言坏值不导致 Load 失败。
//
// 环境变量是人工配置，一个拼错的值不该让整个进程起不来
// （与引入 ConfigSource 之前的行为一致）。
func TestEnvSourceToleratesBadValues(t *testing.T) {
	src := envOf(map[string]string{
		"AI_BRIDGE_DEFAULT_TRUST": "nonsense",
		"AI_BRIDGE_MAX_TRUST":     "99",
		"AI_BRIDGE_UPSTREAM_MCP":  "{not json",
	})
	s, err := src.Load(context.Background())
	if err != nil {
		t.Fatalf("Load must not fail on bad values: %v", err)
	}
	// 坏值 → 零值，由调用方按需校验
	if s.DefaultTrustLevel != 0 || s.MaxTrustLevel != 0 {
		t.Fatalf("bad trust values should be zero, got %v/%v",
			s.DefaultTrustLevel, s.MaxTrustLevel)
	}
	if s.UpstreamMCP != nil {
		t.Fatalf("bad upstream json should yield nil, got %+v", s.UpstreamMCP)
	}
}

// TestEnvSourceEmpty 断言未设置任何变量时得到零值（独立部署的最小配置）。
func TestEnvSourceEmpty(t *testing.T) {
	s, err := envOf(map[string]string{}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Addr != "" || s.TenantID != "" || s.ConfigSource != "env" {
		t.Fatalf("unexpected defaults: %+v", s)
	}
}

// TestEnvSourceHasNoWatch 断言环境变量来源不提供变更通知。
//
// 改了环境变量必须重启 —— 调用方据此判断"不能指望热更新"。
func TestEnvSourceHasNoWatch(t *testing.T) {
	if ch := NewEnvSource().Watch(); ch != nil {
		t.Fatal("EnvSource.Watch must return nil (env changes require restart)")
	}
}

// TestParseUpstreamSpecs 断言 JSON 解析。
func TestParseUpstreamSpecs(t *testing.T) {
	got := ParseUpstreamSpecs(`[{"name":"erp","url":"http://e/mcp","prefix":"erp","trustCap":3}]`)
	if len(got) != 1 || got[0].Prefix != "erp" || got[0].TrustCap != core.TrustAct {
		t.Fatalf("got %+v", got)
	}
	if ParseUpstreamSpecs("") != nil {
		t.Fatal("empty input must return nil")
	}
}

// TestPlatformPrefixAliases 断言 PLATFORM_* 前缀优先，AIBRIDGE_* 作为回退。
//
// 平台接入相关配置统一用 PLATFORM_ 前缀（与 PLATFORM_BASE_URL /
// PLATFORM_SERVICE_TOKEN 一致），但早期部署用的是 AIBRIDGE_* ——
// 两个都认，PLATFORM_ 优先。
func TestPlatformPrefixAliases(t *testing.T) {
	uid := "app-0e9cfb36-1211-409d-b945-1efefc4c854a"

	// 只有 PLATFORM_* 时生效
	s, err := envOf(map[string]string{
		"PLATFORM_APP_ID":    uid,
		"PLATFORM_TENANT_ID": "aibridge",
	}).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.AppID != uid || s.TenantID != "aibridge" {
		t.Fatalf("got appID=%q tenantID=%q", s.AppID, s.TenantID)
	}

	// 两者都设时 PLATFORM_ 优先
	s2, _ := envOf(map[string]string{
		"PLATFORM_APP_ID":    uid,
		"AIBRIDGE_APP_ID":    "legacy-app",
		"PLATFORM_TENANT_ID": "new-tenant",
		"AIBRIDGE_TENANT_ID": "old-tenant",
	}).Load(context.Background())
	if s2.AppID != uid || s2.TenantID != "new-tenant" {
		t.Fatalf("PLATFORM_* must win, got appID=%q tenantID=%q", s2.AppID, s2.TenantID)
	}

	// 只有 AIBRIDGE_* 时回退
	s3, _ := envOf(map[string]string{
		"AIBRIDGE_APP_ID":    "legacy-app",
		"AIBRIDGE_TENANT_ID": "old-tenant",
	}).Load(context.Background())
	if s3.AppID != "legacy-app" || s3.TenantID != "old-tenant" {
		t.Fatalf("legacy fallback broken: %+v", s3)
	}
}
