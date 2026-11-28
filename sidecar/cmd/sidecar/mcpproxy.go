package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"strings"
	"time"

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
	var routes multiFlag
	fs.Var(&routes, "route", "upstream route: name=erp,url=http://...,prefix=erp")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *upstream == "" {
		_, _ = os.Stderr.WriteString("mcp-proxy: --upstream is required\n")
		return 2
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	log.Debug("mcp-proxy starting", "session", *session, "upstream", *upstream, "routes", len(routes))

	// 多上游路由：--route 可重复，形如 "name=erp,url=http://...,prefix=erp"。
	// 没有 --route 时退化为单上游透传（既有行为不变）。
	parsed := parseRoutes(routes)
	if len(parsed) > 0 {
		if *upstream != "" {
			// 显式给出的框架端点仍是权威来源（--upstream 优先）
			parsed = append([]mcpproxy.Route{{Name: "framework", URL: *upstream}}, parsed...)
		}
		r := mcpproxy.NewRouter(mcpproxy.Config{
			Routes: parsed,
			Stdout: os.Stdout,
			Log:    log,
		}, log)
		for _, rt := range parsed {
			log.Info("mcp route", "name", rt.Name, "prefix", rt.Prefix, "url", rt.URL)
		}
		if err := r.Run(os.Stdin); err != nil {
			log.Error("mcp-proxy terminated", "err", err)
			return 1
		}
		return 0
	}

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

// parseRoutes 解析 --route 参数。
//
// 格式：name=erp,url=http://erp/mcp,prefix=erp[,header.Authorization=Bearer x]
// prefix 留空表示框架本身（工具不加前缀）。
func parseRoutes(raw []string) []mcpproxy.Route {
	out := make([]mcpproxy.Route, 0, len(raw))
	for _, spec := range raw {
		rt := mcpproxy.Route{Timeout: 60 * time.Second}
		for _, kv := range strings.Split(spec, ",") {
			kv = strings.TrimSpace(kv)
			if kv == "" {
				continue
			}
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(k) {
			case "name":
				rt.Name = v
			case "url":
				rt.URL = v
			case "prefix":
				rt.Prefix = v
			}
		}
		if rt.URL == "" {
			continue
		}
		if rt.Name == "" {
			rt.Name = rt.URL
		}
		out = append(out, rt)
	}
	return out
}
