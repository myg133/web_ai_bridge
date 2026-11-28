// Package config 解析 sidecar 的 YAML 配置。
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	defaultCallAddr   = ":9100"
	defaultAdminAddr  = "127.0.0.1:9101"
	defaultTimeout    = 300 * time.Second
	defaultKillGrace  = 2 * time.Second
	defaultConcurrent = 20
	defaultPerEngine  = 10
	// defaultRetention 是会话工作目录的保留时长（7 天）。
	// 默认保留是为了让「刷新页面回到同一会话」在合理时间窗内仍可用。
	defaultRetention = 7 * 24 * time.Hour
)

// Config 是 sidecar 的完整配置。
type Config struct {
	Server  ServerConfig            `yaml:"server"`
	Limits  LimitsConfig            `yaml:"limits"`
	Engines map[string]EngineConfig `yaml:"engines"`
}

// ServerConfig 是监听地址等。
type ServerConfig struct {
	CallAddr      string `yaml:"call_addr"`
	AdminAddr     string `yaml:"admin_addr"`
	AdminTokenEnv string `yaml:"admin_token_env"`

	// WorkRoot 是每会话工作目录的根（放置 agent 配置）。
	WorkRoot string `yaml:"work_root"`

	// SessionRetentionHours 是每会话工作目录的保留时长（小时）。
	//
	// 为什么需要：每会话目录里既有 agent 的配置，也有 agent 自己的会话历史。
	// 不清理会无限增长（实测每个会话约几十 KB，长期运行会撑爆磁盘）。
	// 保留期内的目录不删 —— 用户刷新页面仍应能回到同一会话。
	// <= 0 表示永不清理。
	SessionRetentionHours int `yaml:"session_retention_hours"`

	// SessionRetention 是 SessionRetentionHours 的派生值。
	SessionRetention time.Duration `yaml:"-"`

	// TemplateAgentDir 是「凭证 + 模型配置」模板目录。
	// 为每个会话从中复制一份到隔离目录，再写入 mcp.json。
	// 留空则不做 MCP 集成（agent 拿不到页面工具）。
	TemplateAgentDir string `yaml:"template_agent_dir"`

	// FrameworkMCPBase 是框架的 MCP 根地址（如 http://localhost:8080）。
	// 实际 URL 拼成 {base}/mcp/{sessionId}。
	FrameworkMCPBase string `yaml:"framework_mcp_base"`

	// SidecarBinary 是 sidecar 自身可执行文件路径（写进 agent 的 mcp.json）。
	// 省略时尝试 os.Executable()。
	SidecarBinary string `yaml:"sidecar_binary"`

	// UpstreamRoutes 是后端业务系统的 MCP 端点。
	//
	// 它们与框架一起被 mcp-proxy 平铺成一份工具表，后端工具加前缀。
	// 对 agent 仍是一个 stdio 端点。
	UpstreamRoutes []UpstreamRoute `yaml:"upstream_routes"`
}

// UpstreamRoute 描述一个后端 MCP 端点。
type UpstreamRoute struct {
	Name   string `yaml:"name"`
	URL    string `yaml:"url"`
	Prefix string `yaml:"prefix"`
}

// LimitsConfig 是并发与时长约束。
//
// TurnTimeout 与 KillGrace 由秒/毫秒字段派生，不直接从 YAML 读 Duration，
// 避免使用者写 `300s` 这类 Go 专有格式。
type LimitsConfig struct {
	MaxConcurrentTotal     int `yaml:"max_concurrent_total"`
	MaxConcurrentPerEngine int `yaml:"max_concurrent_per_engine"`
	MaxOutputLines         int `yaml:"max_output_lines"`
	MaxLineBytes           int `yaml:"max_line_bytes"`

	// 派生字段
	TurnTimeout time.Duration `yaml:"-"`
	KillGrace   time.Duration `yaml:"-"`

	TurnTimeoutSec int `yaml:"turn_timeout_seconds"`
	KillGraceMs    int `yaml:"kill_grace_ms"`
}

// EngineConfig 描述一种 agent 的启动方式。
type EngineConfig struct {
	Command    string            `yaml:"command"`
	Args       []string          `yaml:"args"`
	ResumeArgs []string          `yaml:"resume_args"`
	Parser     string            `yaml:"parser"`
	Env        map[string]string `yaml:"env"`
}

// Parse 解析 YAML 并填充默认值、执行校验。
func Parse(raw []byte) (*Config, error) {
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse yaml: %w", err)
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Server.CallAddr == "" {
		c.Server.CallAddr = defaultCallAddr
	}
	if c.Server.AdminAddr == "" {
		c.Server.AdminAddr = defaultAdminAddr
	}
	if c.Server.WorkRoot == "" {
		c.Server.WorkRoot = filepath.Join(os.TempDir(), "ai-bridge-sidecar")
	}
	if c.Server.SessionRetentionHours > 0 {
		c.Server.SessionRetention = time.Duration(c.Server.SessionRetentionHours) * time.Hour
	} else if c.Server.SessionRetentionHours == 0 {
		// 未配置：用默认保留期
		c.Server.SessionRetention = defaultRetention
	}
	// 负数表示显式禁用清理
	if c.Limits.TurnTimeoutSec <= 0 {
		c.Limits.TurnTimeout = defaultTimeout
	} else {
		c.Limits.TurnTimeout = time.Duration(c.Limits.TurnTimeoutSec) * time.Second
	}
	if c.Limits.KillGraceMs <= 0 {
		c.Limits.KillGrace = defaultKillGrace
	} else {
		c.Limits.KillGrace = time.Duration(c.Limits.KillGraceMs) * time.Millisecond
	}
	if c.Limits.MaxConcurrentTotal <= 0 {
		c.Limits.MaxConcurrentTotal = defaultConcurrent
	}
	if c.Limits.MaxConcurrentPerEngine <= 0 {
		c.Limits.MaxConcurrentPerEngine = defaultPerEngine
	}
	if c.Limits.MaxOutputLines <= 0 {
		c.Limits.MaxOutputLines = 10000
	}
	if c.Limits.MaxLineBytes <= 0 {
		c.Limits.MaxLineBytes = 1 << 20
	}
}

// knownParsers 必须与 engine.parserFactory 支持的集合一致。
//
// 保持不变式：配置校验通过 ⇒ 一定能加载成功。
// 新增 parser 时两处同时改。
var knownParsers = map[string]bool{
	"pi": true, "codex": true, "raw_text": true,
}

func (c *Config) validate() error {
	if len(c.Engines) == 0 {
		return fmt.Errorf("config: at least one engine is required")
	}
	for name, e := range c.Engines {
		if e.Command == "" {
			return fmt.Errorf("config: engine %q has no command", name)
		}
		if len(e.Args) == 0 {
			return fmt.Errorf("config: engine %q has no args", name)
		}
		if !containsPlaceholder(e.Args, "{{prompt}}") {
			return fmt.Errorf("config: engine %q args must contain {{prompt}}", name)
		}
		if len(e.ResumeArgs) > 0 {
			if !containsPlaceholder(e.ResumeArgs, "{{prompt}}") {
				return fmt.Errorf("config: engine %q resume_args must contain {{prompt}}", name)
			}
			if !containsPlaceholder(e.ResumeArgs, "{{session_id}}") {
				return fmt.Errorf("config: engine %q resume_args must contain {{session_id}}", name)
			}
		}
		if !knownParsers[e.Parser] {
			return fmt.Errorf("config: engine %q has unknown parser %q", name, e.Parser)
		}
	}
	return nil
}

func containsPlaceholder(args []string, ph string) bool {
	for _, a := range args {
		if strings.Contains(a, ph) {
			return true
		}
	}
	return false
}
