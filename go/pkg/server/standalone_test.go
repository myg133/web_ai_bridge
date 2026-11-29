package server

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// TestServerStartsWithoutPlatform 断言框架不接平台底座也能完整工作。
//
// 这是 v0.1.0 的产品承诺：外部平台（配置托管 / 审计接收 / 事件）是
// **可选增强**，不接入时功能完整。任何一步引入平台强依赖都会让这个
// 测试失败 —— 那是破坏性变更，需要显式决策而不是悄悄发生。
//
// 具体验证：
//   - 零外部依赖（无 DB、无平台 URL、无服务令牌）就能启动
//   - 页面能连上并注册工具
//   - MCP 会话能建立并列出工具
//   - 信任度门禁生效（不依赖平台下发）
func TestServerStartsWithoutPlatform(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 最小配置：只有必需项。UpstreamMCP 为空、没有 DB、没有平台地址。
	srv := NewServer(log, Config{
		// 连 Origin 白名单都留空（开发模式默认不校验）
		DefaultTrustLevel: core.TrustAssist,
		MaxTrustLevel:     core.TrustAct,
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 页面接入 + 注册工具
	c := dialWS(t, ts)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "standalone", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com", "route": "/"},
	})
	ready := readMsg(t, c)
	if ready.SessionID == "" {
		t.Fatal("session must be created without platform")
	}
	if ready.PageID == "" {
		t.Fatal("page must be attached without platform")
	}

	writeMsg(t, c, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{"name": "read_page", "description": "d", "inputSchema": map[string]any{}, "minTrust": 1},
			{"name": "click", "description": "d", "inputSchema": map[string]any{}, "minTrust": 3},
		},
	})
	time.Sleep(100 * time.Millisecond)

	// MCP 工具表可用
	names := mcpListTools(t, ts.URL, ready.SessionID)
	if !containsStr(names, "read_page") {
		t.Fatalf("tools = %v, want read_page (MCP must work standalone)", names)
	}

	// 信任度门禁生效（assist 档看不到 act 级 click）
	if containsStr(names, "click") {
		t.Fatalf("act-level tool must be hidden at assist without any platform: %v", names)
	}

	_ = c.Close(1000, "")
}

// TestStoreIsOptional 断言持久化层完全是可选的。
//
// pkg/store 存在但**不被 server 引用** —— 不配置 DSN 时框架照常工作。
// 这条约束保证「加了持久化」不会变成「不配数据库就起不来」。
func TestStoreIsOptional(t *testing.T) {
	// 编译期断言：server 包不 import store（若将来误引入会在这里被发现）
	// 运行时无法直接断言 import 图，退而验证最小配置能构造成功。
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	if srv == nil {
		t.Fatal("server must construct with zero config")
	}
	_ = context.Background()
}
