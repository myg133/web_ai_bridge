// Package engine 描述「一种外部 agent 如何被拉起、如何解析其输出」。
//
// 设计目标是让新增 agent 的边际成本最小：多数情况下只需一份配置，
// 只有事件格式无法归入内置 parser 时才写 Go 代码。
package engine

import (
	"strings"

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

	// CanResume 报告该 engine 是否支持「按会话 id 恢复」。
	//
	// 支持时 sidecar 只发送本轮文本（历史由 agent 自己维护）；
	// 不支持时把完整历史拼进 prompt 重放。
	CanResume() bool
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

// argvEngine 是所有基于「命令行 + 逐行输出」的 agent 的通用实现。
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
	if len(spec.Args) == 0 {
		return nil, errInvalidSpec("args are required")
	}
	if spec.ParserFactory == nil {
		return nil, errInvalidSpec("parser factory is required")
	}
	return &argvEngine{spec: spec, parser: spec.ParserFactory()}, nil
}

func (e *argvEngine) Name() string   { return e.spec.Name }
func (e *argvEngine) Parser() Parser { return e.parser }

// CanResume 在配置了 resume_args 时为真。
func (e *argvEngine) CanResume() bool { return len(e.spec.ResumeArgs) > 0 }

// Build 构造 argv 与环境变量。
//
// argv[0] 是配置里的 command；其后的每个 args 元素做占位符替换。
// 每个 args 元素整体作为一个参数传递（不拼接、不 split），
// 因此 prompt 里的空格与引号不会破坏参数边界。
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
	if strings.Contains(s, "{{prompt}}") {
		s = strings.ReplaceAll(s, "{{prompt}}", prompt)
	}
	if sessionID != "" && strings.Contains(s, "{{session_id}}") {
		s = strings.ReplaceAll(s, "{{session_id}}", sessionID)
	}
	return s
}

// specError 是构造 Engine 时的参数错误。
type specError string

func (e specError) Error() string { return "engine spec: " + string(e) }

func errInvalidSpec(msg string) error { return specError(msg) }
