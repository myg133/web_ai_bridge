// Package agentcfg 为每个会话准备隔离的 agent 配置目录。
//
// 为什么需要：实测发现 pi 的项目级 .pi/mcp.json 需要 project trust
// （非交互模式下无法提供），因此必须用 PI_CODING_AGENT_DIR 指向一个
// user-level 的隔离目录，并在其中放置凭证与 mcp.json。
//
// 目录布局：
//
//		{WorkRoot}/{SessionID}/
//		  ├── agent/          ← 本包产物，作为 PI_CODING_AGENT_DIR / CODEX_HOME
//		  │   ├── auth.json
//		  │   ├── models.json
//	 	  │   ├── settings.json
//		  │   └── mcp.json
//		  └── (agent 的 cwd，M6.2 使用)
package agentcfg

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Options 是 Prepare 的输入。
type Options struct {
	// WorkRoot 是所有会话工作目录的根。
	WorkRoot string
	// SessionID 用于隔离目录（框架的会话 id）。
	SessionID string
	// TemplateAgentDir 是「凭证 + 模型配置」的模板目录（运维提供）。
	TemplateAgentDir string
	// SidecarBinary 是 sidecar 可执行文件路径（写进 mcp.json 的 command）。
	SidecarBinary string
	// UpstreamURL 是框架的 MCP 端点。
	UpstreamURL string
	// UpstreamRoutes 是后端业务系统的 MCP 端点（可选）。
	//
	// 它们与框架一起被 sidecar 的 mcp-proxy 平铺成一份工具表，
	// 后端工具加前缀（如 erp.create_order）。对 agent 仍是一个 stdio 端点。
	UpstreamRoutes []RouteConfig
}

// RouteConfig 描述一个后端 MCP 端点。
type RouteConfig struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Prefix string `json:"prefix"`
}

// requiredTemplateFiles 是模板中必须存在的文件。
//
// 缺任何一个都会导致 agent 无法正常工作（缺 auth.json 会让模型不可用），
// 因此准备阶段就明确报错，而不是等到运行期才暴露。
var requiredTemplateFiles = []string{
	"auth.json",     // 凭证
	"models.json",   // 模型定义
	"settings.json", // 默认 provider/model
}

// optionalTemplateFiles 存在则复制，不存在则跳过。
var optionalTemplateFiles = []string{
	"models.yaml",
	"models-store.json",
}

// Prepare 创建并填充会话的 agent 配置目录，返回其绝对路径。
//
// 幂等：重复调用返回同一路径，并会刷新 mcp.json
// （upstream URL 可能随会话重建而变化）。
func Prepare(opts Options) (string, error) {
	if opts.WorkRoot == "" || opts.SessionID == "" {
		return "", fmt.Errorf("agentcfg: WorkRoot and SessionID are required")
	}
	if opts.SidecarBinary == "" || opts.UpstreamURL == "" {
		return "", fmt.Errorf("agentcfg: SidecarBinary and UpstreamURL are required")
	}

	info, err := os.Stat(opts.TemplateAgentDir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("agentcfg: template agent dir %q is not usable: %w",
			opts.TemplateAgentDir, err)
	}
	for _, f := range requiredTemplateFiles {
		if _, err := os.Stat(filepath.Join(opts.TemplateAgentDir, f)); err != nil {
			return "", fmt.Errorf("agentcfg: template is missing required file %q: %w", f, err)
		}
	}

	agentDir := filepath.Join(opts.WorkRoot, opts.SessionID, "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return "", fmt.Errorf("agentcfg: mkdir %q: %w", agentDir, err)
	}

	for _, f := range append(append([]string{}, requiredTemplateFiles...), optionalTemplateFiles...) {
		if err := copyIfExists(filepath.Join(opts.TemplateAgentDir, f), filepath.Join(agentDir, f)); err != nil {
			return "", err
		}
	}

	if err := writeMCPConfig(agentDir, opts); err != nil {
		return "", err
	}
	if err := disableBuiltinTools(agentDir); err != nil {
		return "", err
	}
	return agentDir, nil
}

// copyIfExists 复制文件（存在则覆盖；不存在则跳过）。
func copyIfExists(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("agentcfg: read %q: %w", src, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return fmt.Errorf("agentcfg: write %q: %w", dst, err)
	}
	return nil
}

// Env 返回该 engine 需要的环境变量。
//
// pi 用 PI_CODING_AGENT_DIR，codex 用 CODEX_HOME。
func Env(agentDir, engineName string) map[string]string {
	switch engineName {
	case "codex":
		return map[string]string{"CODEX_HOME": agentDir}
	default:
		return map[string]string{"PI_CODING_AGENT_DIR": agentDir}
	}
}

// mcpServerName 写进 mcp.json 的 server 名。
//
// pi 限制：只允许字母/数字/_/-，且不同 server 名仅 _ 与 - 不同视为同名。
const mcpServerName = "aibridge"

type mcpConfigFile struct {
	MCPServers map[string]mcpServerEntry `json:"mcpServers"`
}

type mcpServerEntry struct {
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Exposure    string   `json:"exposure"`
	Description string   `json:"description"`
}

// writeMCPConfig 写入 mcp.json。
//
// 关键：exposure 必须是 "direct"。
// 实测确认默认的 "codemode" 不会把工具声明给模型 —— 模型完全看不到它们，
// 且 `pi mcp list` 仍显示连接正常，极难排查。
func writeMCPConfig(agentDir string, opts Options) error {
	cfg := mcpConfigFile{
		MCPServers: map[string]mcpServerEntry{
			mcpServerName: {
				Command:  opts.SidecarBinary,
				Args:     proxyArgs(opts),
				Exposure: "direct",
				// 说明要具体到「这是一个活着的网页」，否则 coding agent 会
				// 跑去翻本地文件系统找「页面」。
				Description: "A LIVE WEB PAGE the user is looking at right now. " +
					"Call read_page to see its elements, then highlight/fill/click them. " +
					"Do NOT search the local filesystem — the page is not a file.",
			},
		},
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("agentcfg: marshal mcp.json: %w", err)
	}
	path := filepath.Join(agentDir, "mcp.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return fmt.Errorf("agentcfg: write mcp.json: %w", err)
	}
	return nil
}

// disableBuiltinTools 把 settings.json 的 defaultTools 清空。
//
// 为什么必须做：pi 是 coding agent，默认挂载 read / bash / edit / write。
// 在「网页助手」场景下这些工具既无关又危险 —— 模型会去翻本地文件系统
// 找「页面」（实测发生过），甚至可能执行命令。
//
// defaultTools 只控制**内置工具**，不影响 MCP 工具（由 exposure 决定），
// 因此清空后 agent 仍然能通过 MCP 操作网页。
func disableBuiltinTools(agentDir string) error {
	path := filepath.Join(agentDir, "settings.json")

	// 保留模板里的其他设置（provider/model 等），只覆盖 defaultTools
	settings := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &settings); err != nil {
			// 模板里的 JSON 损坏：不静默失败，而是明确报错
			return fmt.Errorf("agentcfg: settings.json in template is not valid JSON: %w", err)
		}
	}
	settings["defaultTools"] = []string{}

	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("agentcfg: marshal settings.json: %w", err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return fmt.Errorf("agentcfg: write settings.json: %w", err)
	}
	return nil
}

// proxyArgs 组装 mcp-proxy 的启动参数。
//
// 单上游（只有框架）时保持原样；有后端上游时追加 --route，
// 让 sidecar 把两边工具平铺成一份表。
func proxyArgs(opts Options) []string {
	args := []string{"mcp-proxy", "--session", opts.SessionID, "--upstream", opts.UpstreamURL}
	for _, rt := range opts.UpstreamRoutes {
		if rt.URL == "" {
			continue
		}
		prefix := rt.Prefix
		if prefix == "" {
			prefix = rt.Name
		}
		args = append(args, "--route",
			"name="+rt.Name+",url="+rt.URL+",prefix="+prefix)
	}
	return args
}
