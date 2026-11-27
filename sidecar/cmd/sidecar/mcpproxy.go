package main

import (
	"context"
	"flag"
	"log/slog"
	"os"

	"github.com/aibridge/ai-bridge/sidecar/internal/mcpproxy"
)

// runMCPProxy 是 `sidecar mcp-proxy` 子命令的实现。
//
// 它由 agent 进程（pi/codex）作为 stdio MCP Server 启动，
// 把请求转发到框架的 HTTP MCP 端点。
//
// 关键约束：日志必须写 stderr —— stdout 被 JSON-RPC 独占。
// 任何写到 stdout 的非协议内容都会破坏 MCP 连接。
func runMCPProxy(args []string) int {
	fs := flag.NewFlagSet("mcp-proxy", flag.ContinueOnError)
	session := fs.String("session", "", "framework session id (for logging)")
	upstream := fs.String("upstream", "", "framework MCP endpoint URL")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *upstream == "" {
		_, _ = os.Stderr.WriteString("mcp-proxy: --upstream is required\n")
		return 2
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	log.Debug("mcp-proxy starting", "session", *session, "upstream", *upstream)

	p := mcpproxy.New(mcpproxy.Config{
		UpstreamURL: *upstream,
		Stdout:      os.Stdout,
	})

	// 订阅上游 SSE：把 tools/list_changed 等通知转发给 agent。
	// 不转发的话，agent 会一直持有旧工具表（信任度调整后调不到新工具）。
	go p.ListenNotifications(context.Background())

	if err := p.Run(os.Stdin); err != nil {
		log.Error("mcp-proxy terminated", "err", err)
		return 1
	}
	return 0
}
