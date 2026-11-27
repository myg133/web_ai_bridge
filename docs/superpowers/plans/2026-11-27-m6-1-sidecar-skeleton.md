# AI-Bridge M6.1 实现计划：Sidecar 骨架与 Engine 抽象

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans. Steps use checkbox (`- [ ]`) syntax.

**Goal:** 交付一个可运行的 sidecar 骨架 —— 它通过 HTTP+SSE 接框架的对话回合，按配置拉起 pi 或 codex 进程，把 agent 的 JSONL 输出解析成 `ChatEvent` 流回传。用一个假 agent 脚本跑通端到端，不依赖真 LLM。

**Architecture:** 新增独立 Go module `sidecar/`。核心是 `engine` 包（描述一种 agent 怎么被拉起、怎么解析输出）与 `runmanager` 包（进程生命周期）。`callserver` 是 HTTP 入口。框架侧只做两处小改：`ChatEvent` 加 `Binding` 字段（本步骤仅占位，M6.2 使用）、给回合 goroutine 加 `recover`。

**Tech Stack:** Go 1.25、标准库 `os/exec`、`net/http`（SSE）、`gopkg.in/yaml.v3`（配置）

**前置：** M1–M5 已完成；设计文档 `docs/superpowers/specs/2026-11-27-m6-sidecar-design.md` 已评审。

---

## 范围

**M6.1 包含：**
- `sidecar/` module 骨架与配置加载
- `engine.Engine` / `engine.Parser` 接口
- `pi` 与 `codex` 两个 engine 实现（argv 构造 + 输出解析）
- `runmanager`：拉起进程、读 stdout 行、超时、取消、回收
- `callserver`：`POST /chat/turn` → SSE
- 假 agent 脚本 + 端到端测试
- 框架侧：`ChatEvent.Binding` 占位字段、回合 goroutine 加 `recover`

**M6.1 不包含（后续里程碑）：**
- `resume` / `AgentBinding` 的实际使用（M6.2）
- MCP stdio 代理（M6.3）—— 本步骤 agent 不连 MCP
- gRPC 管理面（M6.4）

> **重要**：M6.1 的 agent 拿不到页面工具。端到端测试验证的是「用户消息 → agent → 文本回复」这条主链路。工具链路在 M6.3 打通。

---

## 文件结构

```
sidecar/
├── go.mod
├── go.sum
├── cmd/sidecar/
│   └── main.go                  # 入口：加载配置、起 callserver
├── internal/
│   ├── config/
│   │   ├── config.go            # YAML 解析 + 默认值 + 校验
│   │   └── config_test.go
│   ├── engine/
│   │   ├── engine.go            # Engine / Parser 接口 + TurnInput
│   │   ├── registry.go          # 名字 → Engine
│   │   ├── pi.go                # pi engine
│   │   ├── codex.go             # codex engine
│   │   ├── parser_pi.go         # pi 的 JSONL 解析
│   │   ├── parser_codex.go      # codex 的 JSONL 解析
│   │   ├── parser_raw.go        # 兜底：整行原文当 delta
│   │   ├── *_test.go
│   │   └── testdata/
│   │       ├── pi_sample.jsonl
│   │       └── codex_sample.jsonl
│   ├── runmanager/
│   │   ├── manager.go           # 并发上限、Run 表
│   │   ├── run.go               # 单 run 生命周期
│   │   └── *_test.go
│   └── callserver/
│       ├── server.go            # POST /chat/turn → SSE
│       └── server_test.go
├── sidecar.example.yaml
├── testdata/
│   └── fake-agent.sh            # 假 agent：读参数、输出预设 JSONL
└── README.md

go/pkg/core/chat.go              # 修改：ChatEvent 加 Binding
go/pkg/server/chat_handler.go    # 修改：加 recover
```

---

## Task 1: sidecar module 与配置

**Files:**
- Create: `sidecar/go.mod`
- Create: `sidecar/internal/config/config.go`
- Create: `sidecar/internal/config/config_test.go`
- Create: `sidecar/sidecar.example.yaml`

- [ ] **Step 1: 建 module**

```bash
cd sidecar 2>/dev/null || mkdir -p sidecar && cd sidecar
go mod init github.com/aibridge/ai-bridge/sidecar
go get gopkg.in/yaml.v3@latest
```

- [ ] **Step 2: 写失败测试**

`sidecar/internal/config/config_test.go`：

```go
package config

import (
	"testing"
	"time"
)

func TestDefaultsAreApplied(t *testing.T) {
	cfg, err := Parse([]byte(`
engines:
  pi:
    command: pi
    args: ["--print", "--mode", "json", "{{prompt}}"]
    parser: pi
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.CallAddr != ":9100" {
		t.Fatalf("default call addr = %q, want :9100", cfg.Server.CallAddr)
	}
	if cfg.Limits.TurnTimeout != 300*time.Second {
		t.Fatalf("default turn timeout = %v, want 300s", cfg.Limits.TurnTimeout)
	}
	if cfg.Limits.MaxConcurrentTotal != 20 {
		t.Fatalf("default max concurrent = %d, want 20", cfg.Limits.MaxConcurrentTotal)
	}
	if cfg.Limits.KillGrace != 2*time.Second {
		t.Fatalf("default kill grace = %v, want 2s", cfg.Limits.KillGrace)
	}
}

func TestValidateRejectsUnknownParser(t *testing.T) {
	_, err := Parse([]byte(`
engines:
  bad:
    command: x
    args: ["{{prompt}}"]
    parser: does-not-exist
`))
	if err == nil {
		t.Fatal("expected error for unknown parser")
	}
}

func TestValidateRejectsEngineWithoutPromptPlaceholder(t *testing.T) {
	// 没有 {{prompt}} 的 args 永远无法把用户消息传给 agent
	_, err := Parse([]byte(`
engines:
  bad:
    command: x
    args: ["--json"]
    parser: pi
`))
	if err == nil {
		t.Fatal("args must contain {{prompt}}")
	}
}

func TestValidateRequiresAtLeastOneEngine(t *testing.T) {
	if _, err := Parse([]byte(`engines: {}`)); err == nil {
		t.Fatal("expected error when no engines configured")
	}
}

func TestDurationParsesSeconds(t *testing.T) {
	cfg, err := Parse([]byte(`
limits:
  turn_timeout_seconds: 60
  kill_grace_ms: 500
engines:
  pi:
    command: pi
    args: ["{{prompt}}"]
    parser: pi
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Limits.TurnTimeout != 60*time.Second {
		t.Fatalf("turn timeout = %v", cfg.Limits.TurnTimeout)
	}
	if cfg.Limits.KillGrace != 500*time.Millisecond {
		t.Fatalf("kill grace = %v", cfg.Limits.KillGrace)
	}
}
```

- [ ] **Step 3: 运行确认失败**

```bash
cd sidecar && go test ./internal/config/ -v
```
Expected: FAIL — `undefined: Parse` 等

- [ ] **Step 4: 实现 `sidecar/internal/config/config.go`**

```go
// Package config 解析 sidecar 的 YAML 配置。
package config

import (
	"fmt"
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
)

// Config 是 sidecar 的完整配置。
type Config struct {
	Server  ServerConfig            `yaml:"server"`
	Limits  LimitsConfig            `yaml:"limits"`
	Engines map[string]EngineConfig `yaml:"engines"`
}

type ServerConfig struct {
	CallAddr      string `yaml:"call_addr"`
	AdminAddr     string `yaml:"admin_addr"`
	AdminTokenEnv string `yaml:"admin_token_env"`
}

type LimitsConfig struct {
	MaxConcurrentTotal   int           `yaml:"max_concurrent_total"`
	MaxConcurrentPerEngine int         `yaml:"max_concurrent_per_engine"`
	TurnTimeout          time.Duration `yaml:"-"`
	KillGrace            time.Duration `yaml:"-"`
	MaxOutputLines       int           `yaml:"max_output_lines"`
	MaxLineBytes         int           `yaml:"max_line_bytes"`

	// 原始秒/毫秒字段，仅用于解析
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

var knownParsers = map[string]bool{
	"pi": true, "codex": true, "raw_text": true, "openai_jsonl": true,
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
```

- [ ] **Step 5: 运行测试**

```bash
cd sidecar && go test ./internal/config/ -v
```
Expected: 全部 PASS

- [ ] **Step 6: 写 `sidecar/sidecar.example.yaml`**

```yaml
server:
  call_addr: ":9100"
  admin_addr: "127.0.0.1:9101"
  admin_token_env: SIDECAR_ADMIN_TOKEN

limits:
  max_concurrent_total: 20
  max_concurrent_per_engine: 10
  turn_timeout_seconds: 300
  kill_grace_ms: 2000
  max_output_lines: 10000

engines:
  pi:
    command: pi
    args: ["--print", "--mode", "json", "{{prompt}}"]
    resume_args: ["--print", "--mode", "json", "--continue", "{{prompt}}"]
    parser: pi

  codex:
    command: codex
    # 必须加 --dangerously-bypass-approvals-and-sandbox：
    # 实测不加时任何 MCP 工具调用都会返回
    # "MCP tool call requires approval, but approval policy is never"
    args:
      - "exec"
      - "--json"
      - "--skip-git-repo-check"
      - "--dangerously-bypass-approvals-and-sandbox"
      - "{{prompt}}"
    resume_args:
      - "exec"
      - "resume"
      - "{{session_id}}"
      - "--json"
      - "--dangerously-bypass-approvals-and-sandbox"
      - "{{prompt}}"
    parser: codex
```

- [ ] **Step 7: 提交**

```bash
git add sidecar
git commit -m "feat(sidecar): module 骨架与配置解析"
```

---

## Task 2: Engine 接口与 Parser

**Files:**
- Create: `sidecar/internal/engine/engine.go`
- Create: `sidecar/internal/engine/registry.go`
- Test: `sidecar/internal/engine/registry_test.go`

- [ ] **Step 1: 写 `sidecar/internal/engine/engine.go`**

```go
// Package engine 描述「一种外部 agent 如何被拉起、如何解析其输出」。
//
// 设计目标是让新增 agent 的边际成本最小：多数情况下只需一份配置，
// 只有事件格式无法归入内置 parser 时才写 Go 代码。
package engine

import (
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// TurnInput 是构造一次 agent 调用所需的输入。
type TurnInput struct {
	// Prompt 是要传给 agent 的文本。
	Prompt string
	// WorkDir 是 agent 的工作目录（临时目录，随 run 清理）。
	WorkDir string
	// Env 是额外的环境变量（会与 os.Environ 合并）。
	Env map[string]string
	// MCPServerCmd 是 stdio 模式下启动 MCP 代理的命令（M6.3 使用）。
	MCPServerCmd []string
}

// Engine 描述一种 agent 的调用方式。
type Engine interface {
	// Name 返回 engine 名（与配置键一致）。
	Name() string

	// Build 构造 argv 与环境变量。
	// sessionID 非空时表示续会话（使用 resume_args）。
	Build(in TurnInput, sessionID string) (argv []string, env []string, err error)

	// Parser 返回该 engine 的事件解析器。
	Parser() Parser
}

// Parser 把 agent 的一行 stdout 解析为 0..N 个 ChatEvent。
//
// 实现必须是幂等且无状态的：同一行多次解析结果相同。
type Parser interface {
	// Parse 解析一行。返回空切片表示该行不是可识别事件（如日志、系统消息）。
	// 返回 error 表示该行看起来像事件但格式错误（调用方应记录但不中断）。
	Parse(line []byte) ([]core.ChatEvent, error)

	// SessionID 从一行中提取 agent 会话 id。
	// 返回空字符串表示该行不含 session id。
	SessionID(line []byte) string
}

// Spec 是构造一个 Engine 实例所需的静态信息（来自配置）。
type Spec struct {
	Name       string
	Command    string
	Args       []string
	ResumeArgs []string
	Env        map[string]string
	// ParserFactory 由 registry 根据配置的 parser 名注入。
	ParserFactory func() Parser
}

// argvEngine 是所有基于「命令行 + JSONL 输出」的 agent 的通用实现。
// pi 与 codex 都只是它的两个配置实例，无需各自写一份。
type argvEngine struct {
	spec   Spec
	parser Parser
}

// New 用 Spec 构造一个 Engine。
func New(spec Spec) (Engine, error) {
	if spec.Name == "" || spec.Command == "" {
		return nil, errInvalidSpec("name and command are required")
	}
	if spec.ParserFactory == nil {
		return nil, errInvalidSpec("parser factory is required")
	}
	return &argvEngine{spec: spec, parser: spec.ParserFactory()}, nil
}

func (e *argvEngine) Name() string  { return e.spec.Name }
func (e *argvEngine) Parser() Parser { return e.parser }

func (e *argvEngine) Build(in TurnInput, sessionID string) ([]string, []string, error) {
	template := e.spec.Args
	if sessionID != "" && len(e.spec.ResumeArgs) > 0 {
		template = e.spec.ResumeArgs
	}

	argv := make([]string, 0, len(template)+1)
	argv = append(argv, e.spec.Command)
	for _, a := range template {
		argv = append(argv, expandPlaceholders(a, in.Prompt, sessionID))
	}

	env := make([]string, 0, len(e.spec.Env)+len(in.Env))
	for k, v := range e.spec.Env {
		env = append(env, k+"="+v)
	}
	for k, v := range in.Env {
		env = append(env, k+"="+v)
	}
	return argv, env, nil
}

func expandPlaceholders(s, prompt, sessionID string) string {
	s = strings.ReplaceAll(s, "{{prompt}}", prompt)
	s = strings.ReplaceAll(s, "{{session_id}}", sessionID)
	return s
}
```

- [ ] **Step 2: 补 `errInvalidSpec`**

追加到 `engine.go` 末尾：

```go
type specError string

func (e specError) Error() string { return "engine spec: " + string(e) }

func errInvalidSpec(msg string) error { return specError(msg) }
```

并确保 import 为：

```go
import (
	"strings"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)
```

- [ ] **Step 3: 写 `sidecar/internal/engine/registry.go`**

```go
package engine

import (
	"fmt"

	"github.com/aibridge/ai-bridge/sidecar/internal/config"
)

// Registry 持有所有可用 engine。
type Registry struct {
	byName map[string]Engine
}

// NewRegistry 创建空注册表。
func NewRegistry() *Registry {
	return &Registry{byName: map[string]Engine{}}
}

// Register 注册一个 engine。
func (r *Registry) Register(e Engine) error {
	if e == nil || e.Name() == "" {
		return fmt.Errorf("cannot register engine with empty name")
	}
	if _, exists := r.byName[e.Name()]; exists {
		return fmt.Errorf("engine %q already registered", e.Name())
	}
	r.byName[e.Name()] = e
	return nil
}

// Get 按名字取 engine。
func (r *Registry) Get(name string) (Engine, bool) {
	e, ok := r.byName[name]
	return e, ok
}

// Names 返回已注册的 engine 名（顺序不保证）。
func (r *Registry) Names() []string {
	out := make([]string, 0, len(r.byName))
	for n := range r.byName {
		out = append(out, n)
	}
	return out
}

// LoadFromConfig 按配置构造 engine 并注册。
func (r *Registry) LoadFromConfig(engines map[string]config.EngineConfig) error {
	for name, ec := range engines {
		factory, ok := parserFactory(ec.Parser)
		if !ok {
			return fmt.Errorf("engine %q: unknown parser %q", name, ec.Parser)
		}
		e, err := New(Spec{
			Name:          name,
			Command:       ec.Command,
			Args:          ec.Args,
			ResumeArgs:    ec.ResumeArgs,
			Env:           ec.Env,
			ParserFactory: factory,
		})
		if err != nil {
			return fmt.Errorf("engine %q: %w", name, err)
		}
		if err := r.Register(e); err != nil {
			return err
		}
	}
	return nil
}
```

- [ ] **Step 4: 写 `sidecar/internal/engine/registry_test.go`**

```go
package engine

import (
	"strings"
	"testing"

	"github.com/aibridge/ai-bridge/sidecar/internal/config"
)

func TestBuildExpandsPrompt(t *testing.T) {
	e, err := New(Spec{
		Name:    "test",
		Command: "agent",
		Args:    []string{"--json", "{{prompt}}"},
		ParserFactory: func() Parser { return rawTextParser{} },
	})
	if err != nil {
		t.Fatal(err)
	}

	argv, _, err := e.Build(TurnInput{Prompt: "帮我下单"}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"agent", "--json", "帮我下单"}
	if len(argv) != len(want) {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
	for i := range want {
		if argv[i] != want[i] {
			t.Fatalf("argv[%d] = %q, want %q", i, argv[i], want[i])
		}
	}
}

func TestBuildUsesResumeArgsWhenSessionIDGiven(t *testing.T) {
	e, _ := New(Spec{
		Name:       "test",
		Command:    "agent",
		Args:       []string{"run", "{{prompt}}"},
		ResumeArgs: []string{"resume", "{{session_id}}", "{{prompt}}"},
		ParserFactory: func() Parser { return rawTextParser{} },
	})

	argv, _, _ := e.Build(TurnInput{Prompt: "继续"}, "sess-1")
	got := strings.Join(argv, " ")
	want := "agent resume sess-1 继续"
	if got != want {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestBuildFallsBackToArgsWhenNoResumeArgs(t *testing.T) {
	e, _ := New(Spec{
		Name:    "test",
		Command: "agent",
		Args:    []string{"run", "{{prompt}}"},
		ParserFactory: func() Parser { return rawTextParser{} },
	})

	argv, _, _ := e.Build(TurnInput{Prompt: "x"}, "sess-1")
	if argv[len(argv)-1] != "x" {
		t.Fatalf("should use args when resume_args absent: %v", argv)
	}
}

func TestRegistryLoadFromConfig(t *testing.T) {
	r := NewRegistry()
	err := r.LoadFromConfig(map[string]config.EngineConfig{
		"pi": {Command: "pi", Args: []string{"--print", "{{prompt}}"}, Parser: "pi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get("pi"); !ok {
		t.Fatal("pi not registered")
	}
}

func TestRegistryRejectsUnknownParser(t *testing.T) {
	r := NewRegistry()
	err := r.LoadFromConfig(map[string]config.EngineConfig{
		"x": {Command: "x", Args: []string{"{{prompt}}"}, Parser: "nope"},
	})
	if err == nil {
		t.Fatal("expected error")
	}
}
```

- [ ] **Step 5: 运行（预期编译失败，因为 parser 还没写）**

```bash
cd sidecar && go test ./internal/engine/ 2>&1 | head -5
```

- [ ] **Step 6: 提交（部分）**

```bash
git add sidecar/internal/engine
git commit -m "feat(sidecar): engine 接口与注册表"
```

---

## Task 3: 三个 Parser 实现

**Files:**
- Create: `sidecar/internal/engine/parser_raw.go`
- Create: `sidecar/internal/engine/parser_pi.go`
- Create: `sidecar/internal/engine/parser_codex.go`
- Create: `sidecar/internal/engine/parser.go`（工厂）
- Create: `sidecar/internal/engine/testdata/pi_sample.jsonl`
- Create: `sidecar/internal/engine/testdata/codex_sample.jsonl`
- Test: `sidecar/internal/engine/parser_test.go`

- [ ] **Step 1: 写 `parser_raw.go`**

```go
package engine

import (
	"bytes"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// rawTextParser 是兜底实现：每一行非空文本都作为一个 delta。
//
// 适用于「只输出纯文本」的 agent。不做 JSON 解析。
type rawTextParser struct{}

func (rawTextParser) Parse(line []byte) ([]core.ChatEvent, error) {
	text := bytes.TrimSpace(line)
	if len(text) == 0 {
		return nil, nil
	}
	return []core.ChatEvent{{Type: core.ChatEventDelta, Text: string(text)}}, nil
}

func (rawTextParser) SessionID([]byte) string { return "" }

// 保证 rawTextParser 满足 Parser
var _ Parser = rawTextParser{}

```

- [ ] **Step 2: 写 `parser_pi.go`（基于实测样本）**

```go
package engine

import (
	"encoding/json"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// piParser 解析 `pi --print --mode json` 的 JSONL 输出。
//
// 实测样本见 testdata/pi_sample.jsonl。关键事件：
//   {"type":"session","id":"uuid"}                              → 会话 id
//   {"type":"message_update","assistantMessageEvent":
//      {"type":"text_delta","delta":"字"}}                      → 逐字增量
//   {"type":"agent_end"} / {"type":"agent_settled"}             → 结束
type piParser struct{}

type piEnvelope struct {
	Type string `json:"type"`
	ID   string `json:"id"`

	AssistantMessageEvent *struct {
		Type  string `json:"type"`
		Delta string `json:"delta"`
	} `json:"assistantMessageEvent"`

	Message *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`

	Aborted bool `json:"aborted"`
}

func (piParser) Parse(line []byte) ([]core.ChatEvent, error) {
	var env piEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return nil, err
	}

	switch env.Type {
	case "message_update":
		if env.AssistantMessageEvent != nil &&
			env.AssistantMessageEvent.Type == "text_delta" &&
			env.AssistantMessageEvent.Delta != "" {
			return []core.ChatEvent{{
				Type: core.ChatEventDelta,
				Text: env.AssistantMessageEvent.Delta,
			}}, nil
		}
		return nil, nil

	case "agent_settled":
		reason := core.StopEndTurn
		if env.Aborted {
			reason = core.StopCancelled
		}
		return []core.ChatEvent{{Type: core.ChatEventDone, StopReason: reason}}, nil

	case "agent_end":
		// agent_end 之后还有 agent_settled；这里不产出 done，
		// 避免一个回合出现两个 done 事件。
		return nil, nil
	}
	return nil, nil
}

func (piParser) SessionID(line []byte) string {
	var env piEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return ""
	}
	if env.Type == "session" {
		return env.ID
	}
	return ""
}

var _ Parser = piParser{}
```

- [ ] **Step 3: 写 `parser_codex.go`（基于实测样本）**

```go
package engine

import (
	"encoding/json"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// codexParser 解析 `codex exec --json` 的 JSONL 输出。
//
// 实测样本见 testdata/codex_sample.jsonl。关键事件：
//   {"type":"thread.started","thread_id":"uuid"}                     → 会话 id
//   {"type":"item.completed","item":{"type":"agent_message",
//      "text":"整段回复"}}                                            → 整段（无增量）
//   {"type":"turn.completed"}                                        → 结束
//
// 注意：codex 没有 token 级增量，delta 只能是整段。
type codexParser struct{}

type codexEnvelope struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`

	Item *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`

	Message string `json:"message"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (codexParser) Parse(line []byte) ([]core.ChatEvent, error) {
	var env codexEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return nil, err
	}

	switch env.Type {
	case "item.completed":
		if env.Item == nil {
			return nil, nil
		}
		// 只把面向用户的 agent_message 当作回复；
		// reasoning / mcp_tool_call 等不产生 delta。
		if env.Item.Type == "agent_message" && env.Item.Text != "" {
			return []core.ChatEvent{{
				Type: core.ChatEventDelta,
				Text: env.Item.Text,
			}}, nil
		}
		return nil, nil

	case "turn.completed":
		return []core.ChatEvent{{
			Type:       core.ChatEventDone,
			StopReason: core.StopEndTurn,
		}}, nil

	case "error":
		msg := env.Message
		if env.Error != nil && env.Error.Message != "" {
			msg = env.Error.Message
		}
		if msg == "" {
			msg = "codex reported an unspecified error"
		}
		return []core.ChatEvent{{
			Type:    core.ChatEventError,
			Message: msg,
		}}, nil
	}
	return nil, nil
}

func (codexParser) SessionID(line []byte) string {
	var env codexEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return ""
	}
	if env.Type == "thread.started" {
		return env.ThreadID
	}
	return ""
}

var _ Parser = codexParser{}
```

- [ ] **Step 4: 写 `parser.go`（工厂）**

```go
package engine

// parserFactory 按配置里的 parser 名返回构造器。
func parserFactory(name string) (func() Parser, bool) {
	switch name {
	case "pi":
		return func() Parser { return piParser{} }, true
	case "codex":
		return func() Parser { return codexParser{} }, true
	case "raw_text":
		return func() Parser { return rawTextParser{} }, true
	case "openai_jsonl":
		// M6.1 未实现；先返回 raw_text 作为占位，
		// 在 M6.5 补齐。此处返回 false 以明确不支持。
		return nil, false
	}
	return nil, false
}
```

> 注意：`config.knownParsers` 里列了 `openai_jsonl`，但 `parserFactory` 返回 false。
> 需同步：把 `openai_jsonl` 从 `knownParsers` 移除，或实现它。**本步骤选择移除**，
> 保持「配置校验通过 = 一定能加载」这一不变式。

修改 `config.go`：

```go
var knownParsers = map[string]bool{
	"pi": true, "codex": true, "raw_text": true,
}
```

- [ ] **Step 5: 写测试数据 `testdata/pi_sample.jsonl`**

```
{"type":"session","version":3,"id":"sess-pi-001","timestamp":"2026-11-27T05:30:12.035Z","cwd":"/tmp"}
{"type":"agent_start"}
{"type":"turn_start"}
{"type":"message_start","message":{"role":"user","content":[{"type":"text","text":"你好"}]}}
{"type":"message_start","message":{"role":"assistant","content":[]}}
{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":0}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"你"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"好"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":0}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"你好"}]}}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"你好"}]},"toolResults":[]}
{"type":"agent_end","messages":[]}
{"type":"agent_settled","aborted":false}
```

- [ ] **Step 6: 写测试数据 `testdata/codex_sample.jsonl`**

```
{"type":"thread.started","thread_id":"sess-codex-001"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"reasoning","text":"思考中"}}
{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"你好"}}
{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":2}}
```

- [ ] **Step 7: 写 `parser_test.go`**

```go
package engine

import (
	"bufio"
	"os"
	"strings"
	"testing"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

func parseFile(t *testing.T, path string) ([]core.ChatEvent, string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var parser Parser
	switch {
	case strings.Contains(path, "pi_sample"):
		parser = piParser{}
	case strings.Contains(path, "codex_sample"):
		parser = codexParser{}
	default:
		t.Fatalf("unknown sample %s", path)
	}

	var events []core.ChatEvent
	var sessionID string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Bytes()
		if sid := parser.SessionID(line); sid != "" {
			sessionID = sid
		}
		evs, err := parser.Parse(line)
		if err != nil {
			t.Fatalf("parse error on %q: %v", sc.Text(), err)
		}
		events = append(events, evs...)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return events, sessionID
}

func TestPiParser(t *testing.T) {
	events, sessionID := parseFile(t, "testdata/pi_sample.jsonl")

	if sessionID != "sess-pi-001" {
		t.Fatalf("session id = %q", sessionID)
	}

	var text strings.Builder
	var done bool
	for _, ev := range events {
		switch ev.Type {
		case core.ChatEventDelta:
			text.WriteString(ev.Text)
		case core.ChatEventDone:
			done = true
			if ev.StopReason != core.StopEndTurn {
				t.Fatalf("stop reason = %q", ev.StopReason)
			}
		}
	}
	if text.String() != "你好" {
		t.Fatalf("text = %q, want 你好", text.String())
	}
	if !done {
		t.Fatal("expected exactly one done")
	}
	if n := countDones(events); n != 1 {
		t.Fatalf("done count = %d, want 1", n)
	}
}

func TestPiParserAbortedYieldsCancelled(t *testing.T) {
	evs, err := piParser{}.Parse([]byte(`{"type":"agent_settled","aborted":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].StopReason != core.StopCancelled {
		t.Fatalf("unexpected: %+v", evs)
	}
}

func TestCodexParser(t *testing.T) {
	events, sessionID := parseFile(t, "testdata/codex_sample.jsonl")

	if sessionID != "sess-codex-001" {
		t.Fatalf("session id = %q", sessionID)
	}

	var text strings.Builder
	for _, ev := range events {
		if ev.Type == core.ChatEventDelta {
			text.WriteString(ev.Text)
		}
	}
	// codex 没有增量：整段一次到
	if text.String() != "你好" {
		t.Fatalf("text = %q", text.String())
	}
	// reasoning 不应变成 delta
	if strings.Contains(text.String(), "思考中") {
		t.Fatal("reasoning must not be surfaced as delta")
	}
	if n := countDones(events); n != 1 {
		t.Fatalf("done count = %d, want 1", n)
	}
}

func TestCodexParserError(t *testing.T) {
	evs, err := codexParser{}.Parse([]byte(`{"type":"error","message":"boom"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Type != core.ChatEventError || evs[0].Message != "boom" {
		t.Fatalf("unexpected: %+v", evs)
	}
}

func TestRawTextParser(t *testing.T) {
	evs, err := rawTextParser{}.Parse([]byte("  纯文本  "))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Text != "纯文本" {
		t.Fatalf("unexpected: %+v", evs)
	}

	// 空行不产生事件
	evs, _ = rawTextParser{}.Parse([]byte("   "))
	if len(evs) != 0 {
		t.Fatalf("blank line must yield no events: %+v", evs)
	}
}

func TestParsersTolerateGarbage(t *testing.T) {
	// 无法解析的行应返回 error，而不是 panic
	if _, err := (piParser{}).Parse([]byte("not json")); err == nil {
		t.Fatal("expected error")
	}
	if _, err := (codexParser{}).Parse([]byte("not json")); err == nil {
		t.Fatal("expected error")
	}
	// SessionID 对垃圾行返回空而不 panic
	if sid := (piParser{}).SessionID([]byte("not json")); sid != "" {
		t.Fatalf("sid = %q", sid)
	}
}

func countDones(events []core.ChatEvent) int {
	n := 0
	for _, e := range events {
		if e.Type == core.ChatEventDone {
			n++
		}
	}
	return n
}
```

- [ ] **Step 8: 运行测试**

```bash
cd sidecar && go test ./internal/engine/ -v
```
Expected: 全部 PASS

- [ ] **Step 9: 提交**

```bash
git add sidecar/internal
git commit -m "feat(sidecar): pi/codex/raw 三个 parser（基于实测 JSONL 样本）"
```

---

## Task 4: runmanager —— 进程生命周期

**Files:**
- Create: `sidecar/internal/runmanager/manager.go`
- Create: `sidecar/internal/runmanager/run.go`
- Test: `sidecar/internal/runmanager/manager_test.go`
- Create: `sidecar/testdata/fake-agent.sh`

- [ ] **Step 1: 写假 agent 脚本 `sidecar/testdata/fake-agent.sh`**

```bash
#!/usr/bin/env bash
# 假 agent：用于测试 sidecar 的进程管理，不依赖真 LLM。
#
# 行为由环境变量控制：
#   FAKE_MODE=normal     立刻输出两行 JSON（默认）
#   FAKE_MODE=slow       每秒输出一行，共 N 行（FAKE_LINES 控制，默认 5）
#   FAKE_MODE=hang       永不退出（测试超时/kill）
#   FAKE_MODE=crash      以非零码退出
#   FAKE_MODE=badjson    输出一行非法 JSON
#
# 输出的 JSON 走 codex parser 的形状，便于端到端测试复用。

MODE="${FAKE_MODE:-normal}"
LINES="${FAKE_LINES:-5}"

echo '{"type":"thread.started","thread_id":"fake-session-001"}'

case "$MODE" in
  normal)
    echo '{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"收到："}}'
    echo '{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"'$1'"}}'
    echo '{"type":"turn.completed","usage":{}}'
    ;;
  slow)
    for i in $(seq 1 "$LINES"); do
      echo "{\"type\":\"item.completed\",\"item\":{\"id\":\"i$i\",\"type\":\"agent_message\",\"text\":\"chunk$i \"}}"
      sleep 1
    done
    echo '{"type":"turn.completed","usage":{}}'
    ;;
  hang)
    echo '{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"started"}}'
    while true; do sleep 1; done
    ;;
  crash)
    echo '{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"before crash"}}'
    echo "fatal: simulated crash" >&2
    exit 7
    ;;
  badjson)
    echo 'this is not json'
    echo '{"type":"turn.completed","usage":{}}'
    ;;
esac
```

记得 `chmod +x`。

- [ ] **Step 2: 写 `run.go`**

```go
package runmanager

import (
	"bufio"
	"context"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
)

// RunState 是一个 run 的生命周期状态。
type RunState string

const (
	StateSpawning RunState = "spawning"
	StateRunning  RunState = "running"
	StateStopping RunState = "stopping"
	StateDone     RunState = "done"
	StateFailed   RunState = "failed"
)

// Run 表示一次 agent 进程的调用。
type Run struct {
	ID         string
	SessionID  string
	EngineName string
	UserID     string
	StartedAt  time.Time

	cmd    *exec.Cmd
	parser engine.Parser
	state  RunState
	mu     sync.RWMutex

	// 用于测试：进程 PID（0 表示未启动）
	pid int
}

// State 返回当前状态（并发安全）。
func (r *Run) State() RunState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.state
}

func (r *Run) setState(s RunState) {
	r.mu.Lock()
	r.state = s
	r.mu.Unlock()
}

// PID 返回进程 PID（未启动时为 0）。
func (r *Run) PID() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.pid
}

// runConfig 是启动一个 run 所需的内部参数。
type runConfig struct {
	argv       []string
	env        []string
	workDir    string
	parser     engine.Parser
	timeout    time.Duration
	killGrace  time.Duration
	maxLines   int
	maxLineLen int
}

// execute 启动进程并把 stdout 解析为事件流写入 out。
//
// 不变式：
//   - 无论成功失败，out 最终会被关闭
//   - 无论成功失败，进程都会被回收（不留僵尸）
//   - panic 不会逃逸（否则带崩 sidecar）
func (r *Run) execute(ctx context.Context, cfg runConfig, out chan<- core.ChatEvent) {
	defer close(out)
	defer func() {
		if rec := recover(); rec != nil {
			emitEvent(out, core.ChatEvent{
				Type:    core.ChatEventError,
				Message: "internal error in runmanager",
			})
		}
	}()

	runCtx, cancel := context.WithTimeout(ctx, cfg.timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, cfg.argv[0], cfg.argv[1:]...)
	cmd.Dir = cfg.workDir
	cmd.Env = append(cmd.Environ(), cfg.env...)
	// 独立的进程组，便于连同子进程一起 kill
	setProcessGroup(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		emitEvent(out, core.ChatEvent{Type: core.ChatEventError, Message: "stdout pipe: " + err.Error()})
		r.setState(StateFailed)
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		emitEvent(out, core.ChatEvent{Type: core.ChatEventError, Message: "stderr pipe: " + err.Error()})
		r.setState(StateFailed)
		return
	}

	if err := cmd.Start(); err != nil {
		emitEvent(out, core.ChatEvent{Type: core.ChatEventError, Message: "start agent: " + err.Error()})
		r.setState(StateFailed)
		return
	}

	r.mu.Lock()
	r.cmd = cmd
	r.pid = cmd.Process.Pid
	r.mu.Unlock()
	r.setState(StateRunning)

	// stderr 单独收集（M6.1 只丢弃并保留最后若干行用于诊断）
	stderrDone := make(chan string, 1)
	go drainStderr(stderr, stderrDone)

	// 读取 stdout
	parseDone := make(chan struct{})
	var sawTerminal bool
	go func() {
		defer close(parseDone)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), cfg.maxLineLen)

		lineCount := 0
		for sc.Scan() {
			lineCount++
			if lineCount > cfg.maxLines {
				emitEvent(out, core.ChatEvent{
					Type:    core.ChatEventError,
					Message: "agent output exceeded line limit; truncated",
				})
				return
			}
			line := sc.Bytes()
			evs, perr := cfg.parser.Parse(line)
			if perr != nil {
				// 解析失败不中断：agent 可能输出日志行
				continue
			}
			for _, ev := range evs {
				if ev.Type == core.ChatEventDone || ev.Type == core.ChatEventError {
					sawTerminal = true
				}
				emitEvent(out, ev)
			}
		}
	}()

	<-parseDone
	waitErr := cmd.Wait()
	lastStderr := <-stderrDone

	if runCtx.Err() == context.DeadlineExceeded {
		killProcessGroup(cmd, cfg.killGrace)
		emitEvent(out, core.ChatEvent{
			Type:    core.ChatEventError,
			Message: "turn timed out",
		})
		r.setState(StateFailed)
		return
	}
	if ctx.Err() != nil {
		killProcessGroup(cmd, cfg.killGrace)
		emitEvent(out, core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopCancelled})
		r.setState(StateStopping)
		return
	}
	if waitErr != nil && !sawTerminal {
		msg := "agent exited with error: " + waitErr.Error()
		if lastStderr != "" {
			msg += "; stderr: " + lastStderr
		}
		emitEvent(out, core.ChatEvent{Type: core.ChatEventError, Message: msg})
		r.setState(StateFailed)
		return
	}
	if !sawTerminal {
		// 进程正常退出但没发终态事件：补一个 done，避免回合悬挂
		emitEvent(out, core.ChatEvent{Type: core.ChatEventDone, StopReason: core.StopEndReasonOrDefault()})
	}
	r.setState(StateDone)
}

// emitEvent 非阻塞投递（下游关闭时丢弃），保证 run 不会卡住。
func emitEvent(out chan<- core.ChatEvent, ev core.ChatEvent) {
	select {
	case out <- ev:
	default:
		// 下游来不及消费：丢弃。终态事件由 channel 关闭体现。
	}
}

func drainStderr(r io.Reader, done chan<- string) {
	sc := bufio.NewScanner(r)
	var last string
	for sc.Scan() {
		last = sc.Text()
	}
	done <- last
}
```

> **注意**：上面用到了两个平台相关函数 `setProcessGroup` / `killProcessGroup`，
> 以及 `core.StopEndReasonOrDefault()` 这个便捷方法。分别见 Step 3 与 Step 4。

- [ ] **Step 3: 写平台相关的进程组管理**

`sidecar/internal/runmanager/procgroup_unix.go`：

```go
//go:build unix

package runmanager

import (
	"os/exec"
	"syscall"
	"time"
)

// setProcessGroup 把子进程放入独立进程组，便于整体 kill。
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup 先 SIGTERM 整个进程组，宽限期后 SIGKILL。
func killProcessGroup(cmd *exec.Cmd, grace time.Duration) {
	if cmd.Process == nil {
		return
	}
	pgid := -cmd.Process.Pid
	_ = syscall.Kill(pgid, syscall.SIGTERM)

	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		// 进程已退出则直接返回
		if err := syscall.Kill(pgid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pgid, syscall.SIGKILL)
}
```

`sidecar/internal/runmanager/procgroup_windows.go`：

```go
//go:build windows

package runmanager

import (
	"os/exec"
	"time"
)

// setProcessGroup 在 Windows 上无进程组概念，依赖 CommandContext 的默认 kill。
func setProcessGroup(cmd *exec.Cmd) {}

// killProcessGroup 尽力 kill 进程（Windows 下不发 SIGTERM）。
func killProcessGroup(cmd *exec.Cmd, grace time.Duration) {
	if cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	time.Sleep(grace / 10)
}
```

- [ ] **Step 4: 给 core 加 `StopEndReasonOrDefault`**

修改 `go/pkg/core/chat.go`，追加：

```go
// StopEndReasonOrDefault 返回正常的结束原因（用于补发终态事件时）。
func StopEndReasonOrDefault() StopReason { return StopEndTurn }
```

- [ ] **Step 5: 写 `manager.go`**

```go
// Package runmanager 管理 agent 进程的生命周期：并发上限、超时、取消、回收。
package runmanager

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
)

// Limits 是并发与时长的约束。
type Limits struct {
	MaxConcurrentTotal     int
	MaxConcurrentPerEngine int
	TurnTimeout            time.Duration
	KillGrace              time.Duration
	MaxOutputLines         int
	MaxLineBytes           int
}

// Manager 持有所有进行中的 run，并施加并发上限。
type Manager struct {
	log    *slog.Logger
	limits Limits

	mu       sync.Mutex
	runs     map[string]*Run
	byEngine map[string]int // engine -> 当前并发数
	total    int

	seq atomic.Uint64
}

// New 创建 Manager。
func New(log *slog.Logger, limits Limits) *Manager {
	if limits.MaxConcurrentTotal <= 0 {
		limits.MaxConcurrentTotal = 20
	}
	if limits.MaxConcurrentPerEngine <= 0 {
		limits.MaxConcurrentPerEngine = 10
	}
	if limits.TurnTimeout <= 0 {
		limits.TurnTimeout = 5 * time.Minute
	}
	if limits.KillGrace <= 0 {
		limits.KillGrace = 2 * time.Second
	}
	if limits.MaxOutputLines <= 0 {
		limits.MaxOutputLines = 10000
	}
	if limits.MaxLineBytes <= 0 {
		limits.MaxLineBytes = 1 << 20
	}
	return &Manager{
		log:      log,
		limits:   limits,
		runs:     map[string]*Run{},
		byEngine: map[string]int{},
	}
}

// Start 拉起一个 run 并返回其事件流。
//
// 返回 error 表示**无法启动**（并发超限等）；启动后的失败以事件形式出现。
// 事件流在 run 结束时关闭。
func (m *Manager) Start(ctx context.Context, req StartRequest) (<-chan core.ChatEvent, *Run, error) {
	eng, ok := req.Registry.Get(req.EngineName)
	if !ok {
		return nil, nil, fmt.Errorf("unknown engine %q", req.EngineName)
	}

	if err := m.acquire(req.EngineName); err != nil {
		return nil, nil, err
	}

	argv, env, err := eng.Build(engine.TurnInput{
		Prompt:  req.Prompt,
		WorkDir: req.WorkDir,
		Env:     req.Env,
	}, req.AgentSession)
	if err != nil {
		m.release(req.EngineName)
		return nil, nil, fmt.Errorf("build argv: %w", err)
	}

	run := &Run{
		ID:         fmt.Sprintf("run-%d", m.seq.Add(1)),
		SessionID:  req.SessionID,
		EngineName: req.EngineName,
		UserID:     req.UserID,
		StartedAt:  time.Now(),
		parser:     eng.Parser(),
		state:      StateSpawning,
	}

	m.mu.Lock()
	m.runs[run.ID] = run
	m.mu.Unlock()

	out := make(chan core.ChatEvent, 64)
	go func() {
		defer m.finish(run)
		run.execute(ctx, runConfig{
			argv:       argv,
			env:        env,
			workDir:    req.WorkDir,
			parser:     run.parser,
			timeout:    m.limits.TurnTimeout,
			killGrace:  m.limits.KillGrace,
			maxLines:   m.limits.MaxOutputLines,
			maxLineLen: m.limits.MaxLineBytes,
		}, out)
	}()

	return out, run, nil
}

// StartRequest 是一次 run 的输入。
type StartRequest struct {
	SessionID    string
	UserID       string
	EngineName   string
	Prompt       string
	WorkDir      string
	Env          map[string]string
	AgentSession string
	Registry     *engine.Registry
}

func (m *Manager) acquire(engineName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.total >= m.limits.MaxConcurrentTotal {
		return fmt.Errorf("too many concurrent runs (%d/%d)", m.total, m.limits.MaxConcurrentTotal)
	}
	if m.byEngine[engineName] >= m.limits.MaxConcurrentPerEngine {
		return fmt.Errorf("too many concurrent runs for engine %q (%d/%d)",
			engineName, m.byEngine[engineName], m.limits.MaxConcurrentPerEngine)
	}
	m.total++
	m.byEngine[engineName]++
	return nil
}

func (m *Manager) release(engineName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.total--
	if m.byEngine[engineName] > 0 {
		m.byEngine[engineName]--
	}
}

func (m *Manager) finish(run *Run) {
	m.mu.Lock()
	delete(m.runs, run.ID)
	m.mu.Unlock()
	m.release(run.EngineName)
}

// Runs 返回当前所有 run 的快照（管理面用）。
func (m *Manager) Runs() []RunSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]RunSnapshot, 0, len(m.runs))
	for _, r := range m.runs {
		out = append(out, RunSnapshot{
			RunID:     r.ID,
			SessionID: r.SessionID,
			Engine:    r.EngineName,
			UserID:    r.UserID,
			StartedAt: r.StartedAt,
			PID:       r.PID(),
			State:     string(r.State()),
		})
	}
	return out
}

// ActiveCount 返回当前 run 数。
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.total
}

// RunSnapshot 是一个 run 的只读快照。
type RunSnapshot struct {
	RunID     string
	SessionID string
	Engine    string
	UserID    string
	StartedAt time.Time
	PID       int
	State     string
}
```

- [ ] **Step 6: 写 `manager_test.go`**

```go
package runmanager

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
)

func fakeAgentPath(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake-agent.sh requires a POSIX shell")
	}
	abs, err := filepath.Abs("../../testdata/fake-agent.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("fake agent missing: %v", err)
	}
	return abs
}

func newRegistry(t *testing.T) *engine.Registry {
	t.Helper()
	r := engine.NewRegistry()
	err := r.LoadFromConfig(map[string]config.EngineConfig{
		"fake": {
			Command: fakeAgentPath(t),
			Args:    []string{"{{prompt}}"},
			Parser:  "codex",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newManager(t *testing.T, limits Limits) *Manager {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(log, limits)
}

func drain(ch <-chan core.ChatEvent) (text string, errs []string, done bool) {
	var b strings.Builder
	for ev := range ch {
		switch ev.Type {
		case core.ChatEventDelta:
			b.WriteString(ev.Text)
		case core.ChatEventDone:
			done = true
		case core.ChatEventError:
			errs = append(errs, ev.Message)
		}
	}
	return b.String(), errs, done
}

func TestNormalRunProducesDeltasAndDone(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second})
	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "fake", Prompt: "hello", Registry: newRegistry(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	text, errs, done := drain(ch)
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if !done {
		t.Fatal("expected done")
	}
	if !strings.Contains(text, "hello") {
		t.Fatalf("text = %q, want to contain hello", text)
	}
}

func TestTimeoutKillsProcess(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 300 * time.Millisecond, KillGrace: 200 * time.Millisecond})
	reg := engine.NewRegistry()
	fake := fakeAgentPath(t)
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"hang": {Command: fake, Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	// 用环境变量让 fake agent 挂起
	ch, _, err := m.Start(ctx, StartRequest{
		SessionID: "s1", EngineName: "hang", Prompt: "x",
		Env:      map[string]string{"FAKE_MODE": "hang"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, errs, _ := drain(ch)
	elapsed := time.Since(start)

	if elapsed > 3*time.Second {
		t.Fatalf("timeout did not take effect: %v", elapsed)
	}
	if len(errs) == 0 || !strings.Contains(errs[0], "timed out") {
		t.Fatalf("expected timeout error, got %v", errs)
	}
}

func TestCancelStopsProcess(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second, KillGrace: 200 * time.Millisecond})
	reg := engine.NewRegistry()
	fake := fakeAgentPath(t)
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"hang": {Command: fake, Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ch, _, err := m.Start(ctx, StartRequest{
		SessionID: "s1", EngineName: "hang", Prompt: "x",
		Env:      map[string]string{"FAKE_MODE": "hang"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()

	var sawCancelled bool
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				if !sawCancelled {
					t.Fatal("expected cancelled done event")
				}
				return
			}
			if ev.Type == core.ChatEventDone && ev.StopReason == core.StopCancelled {
				sawCancelled = true
			}
		case <-deadline:
			t.Fatal("cancel did not terminate run")
		}
	}
}

func TestConcurrencyLimit(t *testing.T) {
	m := newManager(t, Limits{
		TurnTimeout:            10 * time.Second,
		MaxConcurrentTotal:     1,
		MaxConcurrentPerEngine: 1,
		KillGrace:              100 * time.Millisecond,
	})
	reg := engine.NewRegistry()
	fake := fakeAgentPath(t)
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"slow": {Command: fake, Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}

	// 第一个 run 占满配额
	_, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "slow", Prompt: "x",
		Env:      map[string]string{"FAKE_MODE": "slow", "FAKE_LINES": "2"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 第二个应被拒绝
	_, _, err = m.Start(context.Background(), StartRequest{
		SessionID: "s2", EngineName: "slow", Prompt: "y", Registry: reg,
	})
	if err == nil {
		t.Fatal("expected concurrency limit error")
	}
	if !strings.Contains(err.Error(), "too many concurrent") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunsAreReapedAfterFinish(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second})
	ch, run, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "fake", Prompt: "x", Registry: newRegistry(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	drain(ch)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(m.Runs()) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("run %s not reaped; runs=%v, active=%d", run.ID, m.Runs(), m.ActiveCount())
}

func TestCrashProducesError(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: 10 * time.Second})
	reg := engine.NewRegistry()
	fake := fakeAgentPath(t)
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"crash": {Command: fake, Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}

	ch, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "crash", Prompt: "x",
		Env:      map[string]string{"FAKE_MODE": "crash"},
		Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, errs, _ := drain(ch)
	if len(errs) == 0 {
		t.Fatal("expected an error event for a crashing agent")
	}
}

func TestUnknownEngineRejected(t *testing.T) {
	m := newManager(t, Limits{TurnTimeout: time.Second})
	_, _, err := m.Start(context.Background(), StartRequest{
		SessionID: "s1", EngineName: "nope", Prompt: "x", Registry: engine.NewRegistry(),
	})
	if err == nil {
		t.Fatal("expected error")
	}
}
```

- [ ] **Step 7: 运行测试**

```bash
cd sidecar && chmod +x testdata/fake-agent.sh && go test ./internal/runmanager/ -v
```
Expected: 全部 PASS（Windows 下 fake-agent 相关测试会 skip）

- [ ] **Step 8: 提交**

```bash
git add sidecar/internal/runmanager sidecar/testdata sidecar/internal/engine
git commit -m "feat(sidecar): runmanager 进程生命周期（超时/取消/并发/回收）"
```

---

## Task 5: callserver —— HTTP + SSE

**Files:**
- Create: `sidecar/internal/callserver/server.go`
- Test: `sidecar/internal/callserver/server_test.go`

- [ ] **Step 1: 写 `server.go`**

```go
// Package callserver 提供 sidecar 的调用面：POST /chat/turn → SSE。
//
// 请求体是 core.Turn 的 JSON（Go 字段名），响应是 text/event-stream。
// 与框架的 RemoteChatHandler 对齐，无需框架改动。
package callserver

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

// Server 是调用面 HTTP 服务。
type Server struct {
	log      *slog.Logger
	manager  *runmanager.Manager
	registry *engine.Registry
	// defaultEngine 在 Turn 未指定引擎时使用。
	defaultEngine string

	requests atomic.Int64
}

// Options 是构造 Server 的参数。
type Options struct {
	Log           *slog.Logger
	Manager       *runmanager.Manager
	Registry      *engine.Registry
	DefaultEngine string
}

// New 创建 Server。
func New(opts Options) *Server {
	return &Server{
		log:           opts.Log,
		manager:       opts.Manager,
		registry:      opts.Registry,
		defaultEngine: opts.DefaultEngine,
	}
}

// Handler 返回 HTTP 处理器。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/chat/turn", s.handleTurn)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// turnRequest 是请求体。与 core.Turn 字段一致（Go 字段名）。
//
// 不直接复用 core.Turn 是为了让 sidecar 对框架的演进更宽容：
// 多出的字段被忽略，缺字段用零值。
type turnRequest struct {
	SessionID   string
	SiteID      string
	UserID      string
	Text        string
	History     []core.Message
	Tools       []core.ToolSpec
	Pages       []core.PageBrief
	Attachments []core.Attachment

	// Engine 允许框架/运维指定用哪个 engine（可选，默认取 defaultEngine）。
	Engine string
	// AgentSession 是上回合回传的 agent 会话 id（M6.2 使用）。
	AgentSession string
}

func (s *Server) handleTurn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req turnRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Text == "" {
		http.Error(w, "text is required", http.StatusBadRequest)
		return
	}

	engineName := req.Engine
	if engineName == "" {
		engineName = s.defaultEngine
	}
	if engineName == "" {
		http.Error(w, "no engine specified and no default configured", http.StatusBadRequest)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	// 先启动 run，失败则返回普通 HTTP 错误（此时还没开始写 SSE）
	events, run, err := s.manager.Start(r.Context(), runmanager.StartRequest{
		SessionID:    req.SessionID,
		UserID:       req.UserID,
		EngineName:   engineName,
		Prompt:       buildPrompt(req),
		WorkDir:      tempWorkDir(req.SessionID),
		Env:          nil,
		AgentSession: req.AgentSession,
		Registry:     s.registry,
	})
	if err != nil {
		s.log.Warn("start run failed", "err", err, "engine", engineName)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}

	s.requests.Add(1)
	s.log.Info("run started",
		"run", run.ID, "session", req.SessionID, "engine", engineName, "user", req.UserID)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	for ev := range events {
		payload, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			// 客户端断开：run 会因 ctx 取消而终止
			return
		}
		flusher.Flush()
		if ev.Type == core.ChatEventDone || ev.Type == core.ChatEventError {
			return
		}
	}
}

// buildPrompt 把 Turn 组装成给 agent 的文本。
//
// M6.1 只把历史拼进去（因为还没有 binding/resume）。
// M6.2 引入 resume 后会改为：有 binding 时只发本轮文本。
func buildPrompt(req turnRequest) string {
	if len(req.History) <= 1 {
		return req.Text
	}
	var b []byte
	for _, m := range req.History {
		// 最后一条是当前用户消息，单独处理
		b = append(b, fmt.Sprintf("%s: %s\n", m.Role, m.Content)...)
	}
	b = append(b, "\n用户最新消息: "+req.Text)
	return string(b)
}

// tempWorkDir 为 run 提供独立工作目录（M6.1 暂用系统临时目录）。
//
// 注意：M6.1 不清理该目录（agent 在此阶段不写会话文件）。
// M6.3 引入 MCP 配置写入后需要完整生命周期管理。
func tempWorkDir(_ string) string {
	// M6.1 用系统临时目录；M6.3 引入 MCP 配置后需改为每 run 独立目录。
	return os.TempDir()
}
```

- [ ] **Step 2: 写 `server_test.go`**

```go
package callserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

func setup(t *testing.T) (*httptest.Server, *runmanager.Manager) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake-agent.sh requires a POSIX shell")
	}
	abs, err := filepath.Abs("../../testdata/fake-agent.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("fake agent missing: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"fake": {Command: abs, Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}

	mgr := runmanager.New(log, runmanager.Limits{TurnTimeout: 10 * time.Second})
	srv := New(Options{
		Log: log, Manager: mgr, Registry: reg, DefaultEngine: "fake",
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, mgr
}

// postTurn 发一次回合并解析 SSE 事件。
func postTurn(t *testing.T, url string, body map[string]any) []core.ChatEvent {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url+"/chat/turn", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}

	var events []core.ChatEvent
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var ev core.ChatEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			t.Fatalf("bad event %q: %v", payload, err)
		}
		events = append(events, ev)
	}
	return events
}

func TestTurnStreamsDeltasAndDone(t *testing.T) {
	ts, _ := setup(t)
	events := postTurn(t, ts.URL, map[string]any{
		"SessionID": "s1",
		"Text":      "hello",
	})

	var text strings.Builder
	var done bool
	for _, ev := range events {
		switch ev.Type {
		case core.ChatEventDelta:
			text.WriteString(ev.Text)
		case core.ChatEventDone:
			done = true
		}
	}
	if !done {
		t.Fatal("expected done")
	}
	if !strings.Contains(text.String(), "hello") {
		t.Fatalf("text = %q", text.String())
	}
}

func TestTurnRejectsEmptyText(t *testing.T) {
	ts, _ := setup(t)
	raw, _ := json.Marshal(map[string]any{"SessionID": "s1"})
	resp, err := http.Post(ts.URL+"/chat/turn", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestTurnRejectsUnknownEngine(t *testing.T) {
	ts, _ := setup(t)
	raw, _ := json.Marshal(map[string]any{
		"SessionID": "s1", "Text": "x", "Engine": "does-not-exist",
	})
	resp, err := http.Post(ts.URL+"/chat/turn", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

func TestHealthz(t *testing.T) {
	ts, _ := setup(t)
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestHistoryIsIncludedInPrompt(t *testing.T) {
	ts, _ := setup(t)
	events := postTurn(t, ts.URL, map[string]any{
		"SessionID": "s1",
		"Text":      "再买一单",
		"History": []map[string]any{
			{"Role": "user", "Content": "我买了 A-1"},
			{"Role": "assistant", "Content": "好的"},
			{"Role": "user", "Content": "再买一单"},
		},
	})

	var text strings.Builder
	for _, ev := range events {
		if ev.Type == core.ChatEventDelta {
			text.WriteString(ev.Text)
		}
	}
	// fake agent 会回显 prompt，因此应能看到历史片段
	if !strings.Contains(text.String(), "A-1") {
		t.Fatalf("history not passed to agent: %q", text.String())
	}
}
```

- [ ] **Step 3: 运行测试**

```bash
cd sidecar && go test ./internal/callserver/ -v
```
Expected: 全部 PASS

- [ ] **Step 4: 提交**

```bash
git add sidecar/internal/callserver
git commit -m "feat(sidecar): callserver（POST /chat/turn → SSE）"
```

---

## Task 6: 入口与端到端

**Files:**
- Create: `sidecar/cmd/sidecar/main.go`
- Create: `sidecar/README.md`
- Test: `sidecar/e2e_test.go`

- [ ] **Step 1: 写 `cmd/sidecar/main.go`**

```go
// Command sidecar 是外部 agent 的进程管理器。
//
// 用法：
//
//	sidecar -config sidecar.yaml
//
// 它对外提供 POST /chat/turn（HTTP+SSE），按配置拉起 agent 进程。
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aibridge/ai-bridge/sidecar/internal/callserver"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
)

func main() {
	cfgPath := flag.String("config", "sidecar.yaml", "path to sidecar config")
	defaultEngine := flag.String("engine", "", "default engine when Turn does not specify one")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	raw, err := os.ReadFile(*cfgPath)
	if err != nil {
		log.Error("read config", "path", *cfgPath, "err", err)
		os.Exit(1)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		log.Error("parse config", "err", err)
		os.Exit(1)
	}

	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(cfg.Engines); err != nil {
		log.Error("load engines", "err", err)
		os.Exit(1)
	}
	log.Info("engines loaded", "names", reg.Names())

	def := *defaultEngine
	if def == "" && len(cfg.Engines) == 1 {
		for name := range cfg.Engines {
			def = name
		}
	}
	if def == "" {
		log.Warn("no default engine; each request must specify Engine")
	}
	if _, ok := reg.Get(def); def != "" && !ok {
		log.Error("default engine not registered", "engine", def)
		os.Exit(1)
	}

	mgr := runmanager.New(log, runmanager.Limits{
		MaxConcurrentTotal:     cfg.Limits.MaxConcurrentTotal,
		MaxConcurrentPerEngine: cfg.Limits.MaxConcurrentPerEngine,
		TurnTimeout:            cfg.Limits.TurnTimeout,
		KillGrace:              cfg.Limits.KillGrace,
		MaxOutputLines:         cfg.Limits.MaxOutputLines,
		MaxLineBytes:           cfg.Limits.MaxLineBytes,
	})

	srv := callserver.New(callserver.Options{
		Log: log, Manager: mgr, Registry: reg, DefaultEngine: def,
	})

	httpSrv := &http.Server{
		Addr:              cfg.Server.CallAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// 不设 WriteTimeout：SSE 是长连接
	}

	go func() {
		log.Info("sidecar listening", "addr", cfg.Server.CallAddr, "defaultEngine", def)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	log.Info("shutting down", "activeRuns", mgr.ActiveCount())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	log.Info("stopped")
}
```

- [ ] **Step 2: 写端到端测试 `sidecar/e2e_test.go`**

这个测试把**框架 + sidecar** 真正串起来：框架用 `RemoteChatURL` 指向 sidecar，浏览器发消息，收到 agent 的回复。

```go
//go:build !windows

package sidecar_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/aibridge/ai-bridge/go/pkg/server"
	"github.com/aibridge/ai-bridge/sidecar/internal/callserver"
	"github.com/aibridge/ai-bridge/sidecar/internal/config"
	"github.com/aibridge/ai-bridge/sidecar/internal/engine"
	"github.com/aibridge/ai-bridge/sidecar/internal/runmanager"
	"github.com/coder/websocket"
)

// TestFrameworkToSidecarToAgent 验证完整链路：
// 浏览器 WS → 框架 → sidecar(HTTP+SSE) → 假 agent 进程 → 原路返回。
func TestFrameworkToSidecarToAgent(t *testing.T) {
	// --- 1. 起 sidecar ---
	fakeAgent, err := filepath.Abs("testdata/fake-agent.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fakeAgent); err != nil {
		t.Fatalf("fake agent missing: %v", err)
	}

	slogDiscard := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := engine.NewRegistry()
	if err := reg.LoadFromConfig(map[string]config.EngineConfig{
		"fake": {Command: fakeAgent, Args: []string{"{{prompt}}"}, Parser: "codex"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := runmanager.New(slogDiscard, runmanager.Limits{TurnTimeout: 15 * time.Second})
	callSrv := callserver.New(callserver.Options{
		Log: slogDiscard, Manager: mgr, Registry: reg, DefaultEngine: "fake",
	})
	sidecarTS := httptest.NewServer(callSrv.Handler())
	defer sidecarTS.Close()

	// --- 2. 起框架，指向 sidecar ---
	fw := server.NewServer(slogDiscard, server.Config{
		RemoteChatURL: sidecarTS.URL + "/chat/turn",
	})
	fwTS := httptest.NewServer(fw.Handler())
	defer fwTS.Close()

	// --- 3. 浏览器连接并发消息 ---
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	wsURL := "ws" + strings.TrimPrefix(fwTS.URL, "http") + "/ws"
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	writeJSON(t, ctx, conn, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readJSON(t, ctx, conn) // page.ready

	writeJSON(t, ctx, conn, map[string]any{"type": "chat.message", "text": "你好"})

	var text strings.Builder
	var done bool
	deadline := time.After(15 * time.Second)
	for !done {
		select {
		case <-deadline:
			t.Fatalf("timeout; got %q", text.String())
		default:
		}
		msg := readJSON(t, ctx, conn)
		switch msg["type"] {
		case "chat.delta":
			if s, ok := msg["text"].(string); ok {
				text.WriteString(s)
			}
		case "chat.done":
			done = true
		case "chat.error":
			t.Fatalf("chat error: %v", msg["message"])
		}
	}

	if !strings.Contains(text.String(), "你好") {
		t.Fatalf("reply = %q, want to contain 你好", text.String())
	}

	// 会话历史应被框架写入
	sess := fw.Hub().Sessions()
	var found bool
	for _, s := range sess {
		if len(s.History) == 2 {
			found = true
			if s.History[0].Role != "user" || s.History[0].Content != "你好" {
				t.Fatalf("unexpected history: %+v", s.History)
			}
		}
	}
	if !found {
		t.Fatalf("history not recorded; sessions=%v", sess)
	}

	_ = core.StopEndTurn
}

func writeJSON(t *testing.T, ctx context.Context, c *websocket.Conn, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, ctx context.Context, c *websocket.Conn) map[string]any {
	t.Helper()
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, raw, err := c.Read(rctx)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
```

- [ ] **Step 3: 补 `Hub.Sessions()`（如果不存在）**

检查 `go/pkg/server/hub.go`：M1 时删掉了 `Sessions()`，需要加回：

```go
// Sessions 返回所有会话的快照（供测试与管理用）。
func (h *Hub) Sessions() map[string]*core.ConversationSession {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]*core.ConversationSession, len(h.sessions))
	for k, v := range h.sessions {
		out[k] = v
	}
	return out
}
```

- [ ] **Step 4: 运行端到端**

```bash
cd sidecar && go test -run TestFrameworkToSidecarToAgent -v .
```
Expected: PASS

- [ ] **Step 5: 写 `sidecar/README.md`**

```markdown
# AI-Bridge Sidecar

外部 agent 的进程管理器。按用户提问动态拉起 agent 进程，把其输出流转回框架。

## 为什么需要它

外部 agent（`pi`、`codex` 等）是**临时进程**：每次提问拉起、用完即弃。
它们需要有人在中间做这些事：

- 决定拉起哪个 agent
- 注入会话上下文
- 解析各自的输出格式
- 管并发、超时、取消、进程回收

框架不做这些（它只管浏览器与会话），所以独立成 sidecar。

## 两层接口

| 面 | 协议 | 用途 |
|---|---|---|
| 调用面 | HTTP + SSE `POST /chat/turn` | 框架回调，一问一答 |
| 管理面 | gRPC（M6.4） | 看进程、杀进程、改配置 |

调用面与框架的 `RemoteChatURL` 对接，**框架零改动**。

## 运行

```bash
cp sidecar.example.yaml sidecar.yaml
# 按需修改 engines 段
go run ./cmd/sidecar -config sidecar.yaml
```

框架侧：

```bash
AI_BRIDGE_CHAT_URL=http://localhost:9100/chat/turn \
AI_BRIDGE_ALLOWED_ORIGINS=https://acme.com \
go run ./examples/production
```

## 加新 agent

优先级从高到低：

1. **能归入内置 parser** → 只改配置：
   ```yaml
   engines:
     my-agent:
       command: /path/to/agent
       args: ["--json", "{{prompt}}"]
       parser: codex        # 或 pi / raw_text
   ```
2. **格式不同** → 实现 `engine.Parser`（约 30 行），在 `parserFactory` 注册

## 已知限制（M6.1）

- 不支持 resume（每回合新起，历史靠 prompt 重放）—— M6.2
- agent 拿不到页面工具（无 MCP 代理）—— M6.3
- 无管理面 —— M6.4

## 实测事实

- `pi` 有 token 级增量；`codex` 只有整段 —— delta 粒度不同
- `codex` 必须加 `--dangerously-bypass-approvals-and-sandbox`，否则 MCP 工具恒失败
```

- [ ] **Step 6: 提交**

```bash
git add sidecar
git commit -m "feat(sidecar): 入口、端到端测试与 README"
```

---

## Task 7: 框架侧两处改动

**Files:**
- Modify: `go/pkg/core/chat.go`
- Modify: `go/pkg/server/chat_handler.go`
- Test: `go/pkg/server/observability_test.go`（追加）

- [ ] **Step 1: 给 `ChatEvent` 加 `Binding` 占位字段**

修改 `go/pkg/core/chat.go`：

```go
type ChatEvent struct {
	Type       ChatEventType `json:"type"`
	Text       string        `json:"text,omitempty"`
	StopReason StopReason    `json:"stopReason,omitempty"`
	Message    string        `json:"message,omitempty"`
	// Binding 非空时表示 agent 会话绑定（M6.2 使用；M6.1 仅占位）。
	Binding *AgentBinding `json:"binding,omitempty"`
}

// AgentBinding 记录会话绑定的外部 agent 上下文。
// 由 sidecar 在回合中回传，框架持久化并随每次 Turn 下发。
type AgentBinding struct {
	Engine       string    `json:"engine"`
	AgentSession string    `json:"agentSession"`
	BoundAt      time.Time `json:"boundAt"`
}
```

同时给 `Turn` 加字段：

```go
	// AgentBinding 为上回合 sidecar 回传的绑定。
	AgentBinding *AgentBinding
```

- [ ] **Step 2: 写测试验证字段可序列化**

追加到 `go/pkg/core/chat_test.go`：

```go
func TestChatEventBindingSerializes(t *testing.T) {
	ev := ChatEvent{
		Type: ChatEventDone,
		Binding: &AgentBinding{
			Engine:       "codex",
			AgentSession: "sess-1",
			BoundAt:      time.Now(),
		},
	}
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"engine":"codex"`) {
		t.Fatalf("binding not serialized: %s", b)
	}
}
```

- [ ] **Step 3: 给回合 goroutine 加 `recover`（修复已有缺陷）**

修改 `go/pkg/server/chat_handler.go` 的 goroutine：

```go
	go func() {
		// agent 实现可能 panic（LLM 库、JSON 解析等）。
		// 没有 recover 时一个用户的崩溃会导致整个进程退出、
		// 所有用户的连接全断。
		defer func() {
			if rec := recover(); rec != nil {
				h.log.Error("chat handler panicked", "err", fmt.Sprint(rec), "session", sessionID)
				h.replyChatError(c, turnID, "internal error in chat handler")
			}
		}()
		defer stopWatch()
		defer cancel()
		defer h.hub.turns.end(turnID, sessionID)

		events, err := relay.Run(ctx, sessionID, in.Text, in.Attachments)
		...
	}()
```

- [ ] **Step 4: 写测试验证 panic 被捕获**

追加到 `go/pkg/server/chathandler_test.go`：

```go
// panicHandler 在 Handle 里 panic，用于验证框架不会因此崩溃。
type panicHandler struct{}

func (p *panicHandler) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	panic("boom from agent")
}

func TestHandlerPanicDoesNotCrashServer(t *testing.T) {
	srv, hub := newTestServer(t)
	relay := NewChatRelay(hub.log, hub)
	relay.SetHandler(&panicHandler{})
	hub.SetChatRelay(relay)

	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userId": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	readMsg(t, c)

	writeMsg(t, c, map[string]any{"type": "chat.message", "text": "x"})

	// 应收到 chat.error，而不是连接断开或进程崩溃
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		msg := readMsg(t, c)
		if msg.Type == MsgChatError {
			if !strings.Contains(msg.Message, "internal error") {
				t.Fatalf("unexpected message: %q", msg.Message)
			}
			return
		}
	}
	t.Fatal("expected chat.error after handler panic")
}
```

- [ ] **Step 5: 运行**

```bash
cd go && go build ./... && go test ./pkg/core/ ./pkg/server/ -run "TestChatEventBinding|TestHandlerPanic" -v
```
Expected: 全部 PASS

- [ ] **Step 6: 提交**

```bash
git add go/pkg/core go/pkg/server
git commit -m "fix(server): handler panic 不再带崩进程；ChatEvent 加 Binding 占位"
```

---

## 完成标准

M6.1 完成需同时满足：

1. `cd sidecar && go build ./... && go vet ./...` 通过
2. `cd sidecar && go test ./...` 全绿（Windows 上 fake-agent 相关测试 skip 属正常）
3. `cd sidecar && go test -run TestFrameworkToSidecarToAgent -v .` PASS
   → 这证明：浏览器 → 框架 → sidecar → agent 进程 → 原路返回 的完整链路
4. `cd go && go test ./...` 全绿（不能因框架改动而回归）
5. `cd go && go test ./pkg/server/ -run TestHandlerPanic` PASS
   → 这证明 panic 不再带崩进程
6. `gofmt -l sidecar go` 无输出
7. 上述 7 个任务的提交都在 git 历史里

---

## 后续里程碑（不在本计划）

- **M6.2**：`AgentBinding` 实际使用 + resume + 失败降级
- **M6.3**：MCP stdio 代理（agent 能调页面工具）
- **M6.4**：gRPC 管理面
- **M6.5**：生产化（指标、配置校验、边界测试、文档）
