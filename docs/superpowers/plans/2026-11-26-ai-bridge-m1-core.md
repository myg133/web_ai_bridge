# AI-Bridge M1 内核 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 交付 AI-Bridge 的最小可用内核 —— 一个 Go 服务，浏览器通过 WebSocket 连接并注册"页面工具"，后端 Agent 通过 MCP 端点发现并调用这些工具，调用被下发到浏览器执行并把结果回传给 Agent。

**Architecture:** 三个 Go 包。`pkg/core` 是纯逻辑层（ToolSpec / ToolResult / Registry / Catalog / Executor），零外部依赖、零 IO，可完整单测；`pkg/server` 是 IO 层（SessionHub 管 WS 连接与会话、Executor 落地、MCP Bridge 把工具暴露成 MCP 协议）；`pkg/agent` 是 Agent 侧 SDK（一个最小 MCP 客户端 + `AgentBridge`）。浏览器侧 `js/packages/core` 提供 WS 客户端与 ToolHost。

**Tech Stack:** Go 1.25（`github.com/coder/websocket`）、TypeScript 5 + Vitest + pnpm workspace、MCP Streamable HTTP（JSON-RPC 2.0，protocolVersion `2025-06-18`）

---

## 范围

**本计划只做 M1。** M2（DOM 挂载/老项目）、M3（对话回路 + 多页面会话）、M4（外链嵌入）、M5（生态与文档）各自独立成后续计划。

M1 **包含**：
- 站点隔离（Site）、对话会话（ConversationSession）、页面连接（PageConnection）三者的数据模型
- 服务端工具 + 页面工具的统一抽象、同名消歧、目标页解析
- WebSocket 协议：`page.hello` / `page.ready` / `tool.register` / `tool.invoke` / `tool.result` / `ping`
- MCP 端点：`initialize` / `tools/list` / `tools/call` / `notifications/tools/list_changed`
- 端到端：Agent 经 MCP 调用浏览器里的页面工具

M1 **不包含**（明确排除，避免范围蔓延）：
- `chat.*` 消息与 Chat Relay（M3）
- DOM 扫描 / handle / 原子原语（M2）——M1 的页面工具由测试代码手工注册
- 凭证刷新、iframe 嵌入、React 组件（M4/M5）

---

## 文件结构

M1 完成后仓库布局（**每个文件一个明确职责**）：

```
protocol/
  tool.schema.json            # ToolSpec / ToolResult / ToolError / UIPayload 的 JSON Schema（跨语言契约的机器可读形式）
  ws-messages.md              # WS 上下行消息表（人读契约）

go/
  go.mod
  pkg/core/
    doc.go                   # 包说明
    tool.go                  # ToolSpec / Scope / Annotations / Handler / ToolCtx
    result.go                # ToolResult / ToolError / UIPayload / Fail() / 错误码常量
    site.go                  # Site / NormalizeOrigin()
    session.go               # ConversationSession / PageConnection / Binding / Credentials / PageInfo / Message
    registry.go              # Registry：注册/注销服务端工具与页面工具
    catalog.go               # Catalog.Expose()：把注册表渲染成"暴露给模型的工具表"，含同名消歧
    executor.go              # Executor.Invoke()：路由 + 超时 + 取消 + 结果投递
    transport.go             # Transport 接口 + InvokeRequest
    *_test.go
  pkg/server/
    wsmsg.go                 # WS 上下行消息结构体 + 编解码
    hub.go                   # SessionHub：连接管理、会话跟随、工具注册、结果投递
    wshandler.go             # /ws 端点处理
    mcp.go                   # /mcp/{sessionId}：Streamable HTTP + JSON-RPC 2.0
    mcptools.go              # tools/list 与 tools/call 的 MCP 形态转换
    server.go                # Server 组装 + 路由
    *_test.go
  pkg/agent/
    mcpclient.go             # 最小 MCP 客户端（HTTP POST JSON-RPC）
    bridge.go                # AgentBridge：工具表 + callTool
  cmd/ai-bridge/
    main.go                  # 独立进程入口
  examples/fake-agent/
    main.go                  # 离线可跑的示例 Agent（脚本化"LLM"）

js/
  pnpm-workspace.yaml
  packages/core/
    package.json
    tsconfig.json
    vitest.config.ts
    src/protocol.ts           # 与 protocol/tool.schema.json 对应的 TS 类型
    src/ws.ts                # AiClient：WS 连接 + 重连 + 消息分发
    src/host.ts              # ToolHost：注册本地工具 + 执行 tool.invoke
    src/index.ts
    test/ws.test.ts
    test/host.test.ts
```

---

## Task 1: 仓库骨架与协议契约

**Files:**
- Create: `protocol/tool.schema.json`
- Create: `protocol/ws-messages.md`
- Create: `go/go.mod`
- Create: `go/pkg/core/doc.go`

- [ ] **Step 1: 建立 Go module**

```bash
mkdir -p go/pkg/core go/pkg/server go/pkg/agent go/cmd/ai-bridge go/examples/fake-agent protocol js/packages/core/src js/packages/core/test
cd go && go mod init github.com/aibridge/ai-bridge/go
```

预期输出：`go: creating new go.mod: go.mod`

- [ ] **Step 2: 添加 WebSocket 依赖**

```bash
cd go && go get github.com/coder/websocket@latest && go mod tidy
```

- [ ] **Step 3: 写 `protocol/tool.schema.json`**

这是跨语言契约的机器可读形式，Go 与 TS 两侧的类型都必须与它一致。

```json
{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://ai-bridge.dev/protocol/tool.schema.json",
  "title": "AI-Bridge Tool Contract",
  "definitions": {
    "Scope": {
      "type": "string",
      "enum": ["server", "page"]
    },
    "Annotations": {
      "type": "object",
      "properties": {
        "readOnlyHint": { "type": "boolean" },
        "destructiveHint": { "type": "boolean" },
        "idempotentHint": { "type": "boolean" }
      },
      "additionalProperties": false
    },
    "ToolSpec": {
      "type": "object",
      "required": ["name", "description", "scope", "inputSchema"],
      "properties": {
        "name": { "type": "string", "pattern": "^[a-zA-Z0-9_.\\-]+$" },
        "title": { "type": "string" },
        "description": { "type": "string" },
        "scope": { "$ref": "#/definitions/Scope" },
        "inputSchema": { "type": "object" },
        "annotations": { "$ref": "#/definitions/Annotations" },
        "timeoutMs": { "type": "integer", "minimum": 0 }
      },
      "additionalProperties": false
    },
    "ToolError": {
      "type": "object",
      "required": ["code", "message", "retriable"],
      "properties": {
        "code": { "type": "string" },
        "message": { "type": "string" },
        "retriable": { "type": "boolean" }
      },
      "additionalProperties": false
    },
    "UIPayload": {
      "type": "object",
      "required": ["kind"],
      "properties": {
        "kind": { "type": "string", "enum": ["form", "confirm", "table", "text"] },
        "payload": {}
      },
      "additionalProperties": false
    },
    "ToolResult": {
      "type": "object",
      "required": ["ok"],
      "properties": {
        "ok": { "type": "boolean" },
        "data": {},
        "error": { "$ref": "#/definitions/ToolError" },
        "ui": { "$ref": "#/definitions/UIPayload" }
      },
      "additionalProperties": false
    }
  }
}
```

- [ ] **Step 4: 写 `protocol/ws-messages.md`**

```markdown
# AI-Bridge WebSocket 协议

端点：`GET /ws`（升级为 WebSocket）。所有帧为 JSON 文本。

## 上行（浏览器 → 框架）

| type | payload | 说明 |
|---|---|---|
| `page.hello` | `{ clientId, sessionId?, userToken?, credentialType?, capabilities: string[], page: { route, title, url, origin } }` | 建连后首帧。`sessionId` 为空则新建/加入该用户的活动会话 |
| `tool.register` | `{ tools: ToolSpec[] }` | 注册本页面提供的工具 |
| `tool.unregister` | `{ names: string[] }` | 移除工具 |
| `tool.result` | `{ invokeId, result: ToolResult, snapshotRev?: number }` | 工具执行结果 |
| `snapshot.update` | `{ snapshot: object }` | 页面结构变化上报（M2 使用） |
| `chat.message` | `{ text, attachments? }` | 用户输入（M3） |
| `chat.cancel` | `{ turnId }` | 取消回合（M3） |
| `ping` | `{ ts: number }` | 心跳 |

## 下行（框架 → 浏览器）

| type | payload | 说明 |
|---|---|---|
| `page.ready` | `{ clientId, pageId, sessionId, userId }` | 建连确认 |
| `tool.invoke` | `{ invokeId, pageId, name, args: object, credentials?, timeoutMs? }` | 下发工具调用 |
| `tool.revoke` | `{ names: string[] }` | 框架摘除工具 |
| `conversation.switched` | `{ sessionId, reason }` | 会话切换（M3） |
| `snapshot.request` | `{ reason }` | 请求重推快照（M2） |
| `chat.delta` | `{ turnId, text }` | 流式增量（M3） |
| `chat.done` | `{ turnId, stopReason }` | 回合结束（M3） |
| `chat.error` | `{ turnId, message }` | 回合异常（M3） |
| `ping` | `{ ts: number }` | 心跳 |

## 凭证

`userToken` 与 `credentialType`（`bearer` | `cookie` | `header`）在 `page.hello` 中声明。
`credentials` 在 `tool.invoke` 中回传给浏览器 SDK，由 SDK 落到 HTTP 请求上。

## 心跳与重连

服务端 30s 未收到 `ping` 判定断连。客户端指数退避重连（1s 起，上限 30s），
重连时重发 `page.hello`（携带原 `clientId`）与 `tool.register`。
```

- [ ] **Step 5: 写 `go/pkg/core/doc.go`**

```go
// Package core 定义 AI-Bridge 的核心抽象：工具、会话、页面连接与工具执行器。
//
// 本包是纯逻辑层：不引入任何外部依赖，不做 IO，不感知 WebSocket 与 MCP。
// 所有 IO 边界通过本包定义的接口（Transport、PageIndex、SessionStore）倒置，
// 使核心逻辑可被完整单元测试覆盖。
package core
```

- [ ] **Step 6: 验证构建通过**

Run: `cd go && go build ./... && go vet ./...`
Expected: 无输出，退出码 0

- [ ] **Step 7: 提交**

```bash
git add protocol go
git commit -m "chore: 初始化仓库骨架与协议契约"
```

---

## Task 2: 核心类型 —— 工具、结果、站点

**Files:**
- Create: `go/pkg/core/tool.go`
- Create: `go/pkg/core/result.go`
- Create: `go/pkg/core/site.go`
- Create: `go/pkg/core/credentials.go`
- Test: `go/pkg/core/tool_test.go`
- Test: `go/pkg/core/result_test.go`
- Test: `go/pkg/core/site_test.go`

> 注：`Credentials` 虽然概念上属于会话，但被 `ToolCtx` 引用，因此**定义顺序上必须先于 tool.go 可用**。单独放在 `credentials.go`。

- [ ] **Step 1: 写 `go/pkg/core/credentials.go`**

```go
package core

// Credentials 是宿主透传给框架的用户凭证。
// 框架不解析、不持久化、不记录日志，仅在会话内存态中持有并透传给工具执行侧。
type Credentials struct {
	Type    string            `json:"type"` // bearer | cookie | header
	Value   string            `json:"value,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}
```

- [ ] **Step 2: 写 `go/pkg/core/tool.go`**

```go
package core

import (
	"context"
	"encoding/json"
)

// Scope 决定工具在哪个执行域内执行。
type Scope string

const (
	// ScopeServer 工具在 Agent 应用所在的服务端进程内执行。
	ScopeServer Scope = "server"
	// ScopePage 工具在某个浏览器页面的 PageConnection 内执行。
	ScopePage Scope = "page"
)

// Annotations 是 MCP 工具注解，向模型提示副作用。
type Annotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint,omitempty"`
	DestructiveHint bool `json:"destructiveHint,omitempty"`
	IdempotentHint  bool `json:"idempotentHint,omitempty"`
}

// ToolSpec 是工具的统一描述。服务端工具与页面工具共用此结构，
// 对模型完全同构；差别仅在于 Handler 是否为 nil。
type ToolSpec struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	Scope       Scope          `json:"scope"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations *Annotations   `json:"annotations,omitempty"`
	// TimeoutMs 覆盖该工具的默认执行超时（毫秒）。0 表示使用框架默认值。
	TimeoutMs int `json:"timeoutMs,omitempty"`

	// Handler 仅 ScopeServer 使用；ScopePage 为 nil，由浏览器执行。
	Handler Handler `json:"-"`
}

// Handler 是服务端工具的执行函数。
type Handler func(ctx context.Context, args json.RawMessage, tc *ToolCtx) ToolResult

// ToolCtx 是服务端工具执行时的上下文。
type ToolCtx struct {
	SessionID   string
	SiteID      string
	UserID      string
	PageID      string
	Credentials *Credentials
}

// Clone 返回一份不共享底层数组的副本，供 Catalog 安全地附加字段。
func (s *ToolSpec) Clone() *ToolSpec {
	if s == nil {
		return nil
	}
	c := *s
	if s.Annotations != nil {
		a := *s.Annotations
		c.Annotations = &a
	}
	return &c
}
```

- [ ] **Step 3: 写 `go/pkg/core/result.go`**

```go
package core

import (
	"encoding/json"
	"errors"
)

// 错误码。retriable 表示模型重试同一调用有可能成功。
const (
	ErrInvalidTool   = "INVALID_TOOL"
	ErrInvalidArgs   = "INVALID_ARGS"
	ErrPageGone      = "PAGE_GONE"
	ErrTimeout       = "TIMEOUT"
	ErrUserCancelled = "USER_CANCELLED"
	ErrInvalidHandle = "INVALID_HANDLE"
	ErrToolError     = "TOOL_ERROR"
	ErrNoTargetPage  = "NO_TARGET_PAGE"
)

// Go 侧的哨兵错误（用于返回 error，而非作为 ToolError.Code 字符串）。
var (
	// ErrDuplicateTool 表示重复注册同名服务端工具。
	ErrDuplicateTool = errors.New("tool already registered")
	// ErrInvalidToolSpec 表示工具定义不合法。
	ErrInvalidToolSpec = errors.New("invalid tool spec")
)

// ToolError 是工具失败的归一化描述。
type ToolError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retriable bool   `json:"retriable"`
}

// UIPayload 是可选的、面向前端而非模型的载荷。
type UIPayload struct {
	Kind    string `json:"kind"`
	Payload any    `json:"payload,omitempty"`
}

// ToolResult 是所有工具执行路径的统一返回类型。
// 工具失败永远表达为 OK=false 的 ToolResult，而不是 error，
// 以便直接映射为 MCP 的 isError 响应而不中断 Agent 回合。
type ToolResult struct {
	OK    bool       `json:"ok"`
	Data  any        `json:"data,omitempty"`
	Error *ToolError `json:"error,omitempty"`
	UI    *UIPayload `json:"ui,omitempty"`
}

// OKResult 构造一个成功结果。
func OKResult(data any) ToolResult {
	return ToolResult{OK: true, Data: data}
}

// Fail 构造一个失败结果。
func Fail(code, message string, retriable bool) ToolResult {
	return ToolResult{OK: false, Error: &ToolError{Code: code, Message: message, Retriable: retriable}}
}

// WithUI 返回附带 UI 载荷的副本。
func (r ToolResult) WithUI(kind string, payload any) ToolResult {
	r.UI = &UIPayload{Kind: kind, Payload: payload}
	return r
}

// MarshalJSON 保证 data 中出现的 json.RawMessage 被原样内联，
// 而不是被再次编码成 base64 字符串。
func (r ToolResult) MarshalJSON() ([]byte, error) {
	type alias struct {
		OK    bool       `json:"ok"`
		Data  any        `json:"data,omitempty"`
		Error *ToolError `json:"error,omitempty"`
		UI    *UIPayload `json:"ui,omitempty"`
	}
	aux := alias{OK: r.OK, Error: r.Error, UI: r.UI}
	if raw, ok := r.Data.(json.RawMessage); ok {
		aux.Data = raw
	} else {
		aux.Data = r.Data
	}
	return json.Marshal(aux)
}
```

- [ ] **Step 4: 写 `go/pkg/core/site.go`**

```go
package core

import (
	"net/url"
	"strings"
)

// Site 是一个租户站点，以宿主页面的 host 为唯一标识。
// 它是工具命名空间与数据隔离边界。
type Site struct {
	ID       string // 归一化后的 host，如 "acme.com"
	Origin   string // 原始 origin
	TenantID string
}

// NormalizeOrigin 把任意来源的 origin/host 归一化为 Site ID。
// 接受 "https://acme.com/path"、"acme.com"、"https://ACME.com:8443" 等形式，
// 统一返回小写的 host（含非默认端口）。
func NormalizeOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Host)
	if host == "" {
		return ""
	}
	return host
}
```

- [ ] **Step 5: 写测试 `go/pkg/core/site_test.go`**

```go
package core

import "testing"

func TestNormalizeOrigin(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://acme.com", "acme.com"},
		{"https://acme.com/", "acme.com"},
		{"https://acme.com/orders/1024", "acme.com"},
		{"acme.com", "acme.com"},
		{"https://ACME.com", "acme.com"},
		{"https://acme.com:8443", "acme.com:8443"},
		{"http://localhost:3000", "localhost:3000"},
		{"", ""},
		{"://bad", ""},
	}
	for _, c := range cases {
		if got := NormalizeOrigin(c.in); got != c.want {
			t.Errorf("NormalizeOrigin(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
```

- [ ] **Step 6: 写测试 `go/pkg/core/result_test.go`**

```go
package core

import (
	"encoding/json"
	"testing"
)

func TestFailProducesRetriableFlag(t *testing.T) {
	r := Fail(ErrTimeout, "boom", true)
	if r.OK {
		t.Fatal("Fail must produce OK=false")
	}
	if r.Error == nil || r.Error.Code != ErrTimeout || !r.Error.Retriable {
		t.Fatalf("unexpected error payload: %+v", r.Error)
	}
}

func TestToolResultJSONShape(t *testing.T) {
	b, err := json.Marshal(OKResult(map[string]any{"id": 7}))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ok":true,"data":{"id":7}}`
	if string(b) != want {
		t.Fatalf("got %s, want %s", b, want)
	}
}

func TestToolResultDataRawMessageNotEscaped(t *testing.T) {
	b, err := json.Marshal(OKResult(json.RawMessage(`{"a":1}`)))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"ok":true,"data":{"a":1}}`
	if string(b) != want {
		t.Fatalf("got %s, want %s", b, want)
	}
}

func TestWithUIDoesNotMutateOriginal(t *testing.T) {
	base := OKResult("x")
	withUI := base.WithUI("confirm", map[string]any{"q": "?"})
	if base.UI != nil {
		t.Fatal("WithUI must not mutate the receiver")
	}
	if withUI.UI == nil || withUI.UI.Kind != "confirm" {
		t.Fatalf("unexpected ui payload: %+v", withUI.UI)
	}
}
```

- [ ] **Step 7: 写测试 `go/pkg/core/tool_test.go`**

```go
package core

import "testing"

func TestToolSpecCloneIsDeepForAnnotations(t *testing.T) {
	s := &ToolSpec{Name: "a.b", Annotations: &Annotations{ReadOnlyHint: true}}
	c := s.Clone()
	c.Annotations.ReadOnlyHint = false
	if !s.Annotations.ReadOnlyHint {
		t.Fatal("Clone must not share the Annotations pointer")
	}
}

func TestToolSpecCloneNil(t *testing.T) {
	if (*ToolSpec)(nil).Clone() != nil {
		t.Fatal("Clone of nil must be nil")
	}
}
```

- [ ] **Step 8: 运行测试**

Run: `cd go && go test ./pkg/core/ -v`
Expected: 所有测试 PASS

- [ ] **Step 9: 提交**

```bash
git add go/pkg/core
git commit -m "feat(core): 工具、结果、站点核心类型"
```

---

## Task 3: 会话模型与注册表

**Files:**
- Create: `go/pkg/core/session.go`
- Create: `go/pkg/core/registry.go`
- Test: `go/pkg/core/session_test.go`
- Test: `go/pkg/core/registry_test.go`

- [ ] **Step 1: 写 `go/pkg/core/session.go`**

```go
package core

import (
	"sync"
	"time"
)

// Credentials 是宿主透传给框架的用户凭证。框架不解析、不持久化、不记录日志。
type Credentials struct {
	Type    string            `json:"type"` // bearer | cookie | header
	Value   string            `json:"value"`
	Headers map[string]string `json:"headers,omitempty"`
}

// PageInfo 描述一个浏览器页面。
type PageInfo struct {
	Route  string `json:"route,omitempty"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	Origin string `json:"origin,omitempty"`
}

// Message 是会话历史中的一条消息。
type Message struct {
	Role    string    `json:"role"` // user | assistant | system
	Content string    `json:"content"`
	At      time.Time `json:"at"`
}

// Binding 是一个页面注册的工具。
type Binding struct {
	Spec   *ToolSpec
	PageID string
}

// ConversationSession 是一次对话会话。跨页面、跨标签、跨浏览器共享。
// 会话历史由框架持有，是唯一权威。
type ConversationSession struct {
	ID          string
	SiteID      string
	UserID      string
	Credentials *Credentials
	History     []Message
	PageIDs     []string
	ActivePage  string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// AppendHistory 追加一条历史消息并更新时间戳。
func (s *ConversationSession) AppendHistory(role, content string) {
	s.History = append(s.History, Message{Role: role, Content: content, At: time.Now()})
	s.UpdatedAt = time.Now()
}

// PageConnection 是一个物理浏览器页面的连接态。
type PageConnection struct {
	ID           string
	ClientID     string
	SessionID    string
	SiteID       string
	UserID       string
	Page         PageInfo
	ConnectedAt  time.Time
	Capabilities []string
	Bindings     map[string]*Binding
}

// Registry 保存服务端工具与页面工具。
type Registry struct {
	mu     sync.RWMutex
	server map[string]*ToolSpec
	pages  map[string]map[string]*ToolSpec // pageID -> name -> spec
}

// NewRegistry 创建空注册表。
func NewRegistry() *Registry {
	return &Registry{
		server: map[string]*ToolSpec{},
		pages:  map[string]map[string]*ToolSpec{},
	}
}

// RegisterServerTool 注册一个服务端工具。重复注册同名工具会报错。
func (r *Registry) RegisterServerTool(spec *ToolSpec) error {
	if spec == nil || spec.Name == "" {
		return ErrInvalidToolSpec
	}
	if spec.Scope != ScopeServer {
		spec.Scope = ScopeServer
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.server[spec.Name]; exists {
		return ErrDuplicateTool
	}
	r.server[spec.Name] = spec.Clone()
	return nil
}

// RegisterPageTool 在页面上注册（或覆盖）一个工具。
func (r *Registry) RegisterPageTool(pageID string, spec *ToolSpec) error {
	if spec == nil || spec.Name == "" || pageID == "" {
		return ErrInvalidToolSpec
	}
	spec.Scope = ScopePage
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.pages[pageID]; !ok {
		r.pages[pageID] = map[string]*ToolSpec{}
	}
	r.pages[pageID][spec.Name] = spec.Clone()
	return nil
}

// UnregisterPageTool 从页面上移除若干工具，返回实际移除的名字。
func (r *Registry) UnregisterPageTool(pageID string, names []string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	pageTools, ok := r.pages[pageID]
	if !ok {
		return nil
	}
	var removed []string
	for _, n := range names {
		if _, exists := pageTools[n]; exists {
			delete(pageTools, n)
			removed = append(removed, n)
		}
	}
	return removed
}

// RemovePage 移除页面的全部工具。
func (r *Registry) RemovePage(pageID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pages, pageID)
}

// ServerTools 返回全部服务端工具，按名字排序。
func (r *Registry) ServerTools() []*ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*ToolSpec, 0, len(r.server))
	for _, s := range r.server {
		out = append(out, s)
	}
	sortByName(out)
	return out
}

// PageTools 返回某页面注册的工具，按名字排序。
func (r *Registry) PageTools(pageID string) []*ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	pageTools, ok := r.pages[pageID]
	if !ok {
		return nil
	}
	out := make([]*ToolSpec, 0, len(pageTools))
	for _, s := range pageTools {
		out = append(out, s)
	}
	sortByName(out)
	return out
}

// HasServerTool 判断是否存在同名服务端工具。
func (r *Registry) HasServerTool(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.server[name]
	return ok
}

func sortByName(specs []*ToolSpec) {
	for i := 1; i < len(specs); i++ {
		for j := i; j > 0 && specs[j].Name < specs[j-1].Name; j-- {
			specs[j], specs[j-1] = specs[j-1], specs[j]
		}
	}
}
```

- [ ] **Step 2: 写测试 `go/pkg/core/registry_test.go`**

```go
package core

import "testing"

func TestRegisterServerToolRejectsDuplicate(t *testing.T) {
	r := NewRegistry()
	spec := &ToolSpec{Name: "a.b", Description: "d", InputSchema: map[string]any{}}
	if err := r.RegisterServerTool(spec); err != nil {
		t.Fatalf("first register failed: %v", err)
	}
	if err := r.RegisterServerTool(&ToolSpec{Name: "a.b"}); err == nil {
		t.Fatal("duplicate register must fail")
	}
}

func TestRegisterPageToolScopesToPage(t *testing.T) {
	r := NewRegistry()
	spec := &ToolSpec{Name: "x.y"}
	if err := r.RegisterPageTool("p1", spec); err != nil {
		t.Fatal(err)
	}
	if spec.Scope != ScopePage {
		t.Fatalf("scope = %q, want %q", spec.Scope, ScopePage)
	}
	got := r.PageTools("p1")
	if len(got) != 1 || got[0].Name != "x.y" {
		t.Fatalf("unexpected page tools: %+v", got)
	}
	if len(r.PageTools("p2")) != 0 {
		t.Fatal("p2 must have no tools")
	}
}

func TestRegisterPageToolClonesSpec(t *testing.T) {
	r := NewRegistry()
	spec := &ToolSpec{Name: "x.y", Description: "before"}
	_ = r.RegisterPageTool("p1", spec)
	spec.Description = "after"
	got := r.PageTools("p1")
	if got[0].Description != "before" {
		t.Fatalf("registry must hold a clone, got %q", got[0].Description)
	}
}

func TestUnregisterAndRemovePage(t *testing.T) {
	r := NewRegistry()
	_ = r.RegisterPageTool("p1", &ToolSpec{Name: "a.b"})
	_ = r.RegisterPageTool("p1", &ToolSpec{Name: "c.d"})
	removed := r.UnregisterPageTool("p1", []string{"a.b", "missing"})
	if len(removed) != 1 || removed[0] != "a.b" {
		t.Fatalf("unexpected removed: %+v", removed)
	}
	r.RemovePage("p1")
	if len(r.PageTools("p1")) != 0 {
		t.Fatal("RemovePage must drop all tools")
	}
}

func TestServerToolsSortedByName(t *testing.T) {
	r := NewRegistry()
	_ = r.RegisterServerTool(&ToolSpec{Name: "z.z"})
	_ = r.RegisterServerTool(&ToolSpec{Name: "a.a"})
	got := r.ServerTools()
	if len(got) != 2 || got[0].Name != "a.a" || got[1].Name != "z.z" {
		t.Fatalf("unexpected order: %+v", got)
	}
}
```

- [ ] **Step 3: 写测试 `go/pkg/core/session_test.go`**

```go
package core

import (
	"testing"
	"time"
)

func TestAppendHistory(t *testing.T) {
	s := &ConversationSession{ID: "s1"}
	before := time.Now()
	s.AppendHistory("user", "hello")
	if len(s.History) != 1 || s.History[0].Role != "user" || s.History[0].Content != "hello" {
		t.Fatalf("unexpected history: %+v", s.History)
	}
	if s.History[0].At.Before(before) {
		t.Fatal("timestamp not set")
	}
	if !s.UpdatedAt.After(before) && !s.UpdatedAt.Equal(before) {
		t.Fatalf("UpdatedAt not refreshed: %v", s.UpdatedAt)
	}
}
```

- [ ] **Step 4: 运行测试**

Run: `cd go && go test ./pkg/core/ -v`
Expected: 全部 PASS

- [ ] **Step 5: 提交**

```bash
git add go/pkg/core
git commit -m "feat(core): 会话模型与工具注册表"
```

---

## Task 4: 工具表渲染与同名消歧

**Files:**
- Create: `go/pkg/core/catalog.go`
- Test: `go/pkg/core/catalog_test.go`

- [ ] **Step 1: 写 `go/pkg/core/catalog.go`**

```go
package core

import "fmt"

// PageIndex 提供页面相关查询，由 server 层的 SessionHub 实现。
type PageIndex interface {
	// PagesOfSession 返回会话内的页面 ID 列表，顺序稳定。
	PagesOfSession(sessionID string) []string
	// ActivePageOfSession 返回会话内最近活跃的页面 ID。
	ActivePageOfSession(sessionID string) string
	// LabelOfPage 返回页面的可读标签（标题或路由）。
	LabelOfPage(pageID string) string
}

// ExposedTool 是"暴露给模型"的一个工具，已完成消歧与描述增强。
type ExposedTool struct {
	Spec        *ToolSpec
	ToolName    string // 模型可见的工具名（消歧后）
	Description string // 模型可见的描述（已追加执行页面信息）
	Scope       Scope
	PageID      string // 服务端工具为空
	PageLabel   string
	Active      bool
	SiteID      string
	UserID      string
	Credentials *Credentials
}

// Catalog 把注册表渲染成暴露给模型的工具表。
type Catalog struct {
	reg   *Registry
	pages PageIndex
}

// NewCatalog 创建工具表渲染器。
func NewCatalog(reg *Registry, pages PageIndex) *Catalog {
	return &Catalog{reg: reg, pages: pages}
}

// Expose 渲染某个会话当前可见的工具表。
//
// 消歧规则（确定性）：
//   - 服务端工具保持原名；
//   - 页面工具按基础名分组；
//   - 组内仅一个且不与服务端工具重名 → 用基础名；
//   - 否则该组全部使用 "基础名@pageId"。
func (c *Catalog) Expose(sess *ConversationSession) []ExposedTool {
	if sess == nil {
		return nil
	}
	out := make([]ExposedTool, 0)

	serverNames := make(map[string]bool)
	for _, s := range c.reg.ServerTools() {
		serverNames[s.Name] = true
		out = append(out, ExposedTool{
			Spec:        s,
			ToolName:    s.Name,
			Description: s.Description,
			Scope:       ScopeServer,
			SiteID:      sess.SiteID,
			UserID:      sess.UserID,
			Credentials: sess.Credentials,
		})
	}

	type group struct {
		base string
		tools []ExposedTool
	}
	var groups []*group
	index := map[string]*group{}
	for _, pid := range c.pages.PagesOfSession(sess.ID) {
		label := c.pages.LabelOfPage(pid)
		active := pid == c.pages.ActivePageOfSession(sess.ID)
		for _, s := range c.reg.PageTools(pid) {
			et := ExposedTool{
				Spec:        s,
				ToolName:    s.Name,
				Description: s.Description,
				Scope:       ScopePage,
				PageID:      pid,
				PageLabel:   label,
				Active:      active,
				SiteID:      sess.SiteID,
				UserID:      sess.UserID,
				Credentials: sess.Credentials,
			}
			g, ok := index[s.Name]
			if !ok {
				g = &group{base: s.Name}
				index[s.Name] = g
				groups = append(groups, g)
			}
			g.tools = append(g.tools, et)
		}
	}

	for _, g := range groups {
		suffixAll := len(g.tools) > 1 || serverNames[g.base]
		for _, et := range g.tools {
			if suffixAll {
				et.ToolName = fmt.Sprintf("%s@%s", g.base, et.PageID)
			}
			pageRef := et.PageID
			if et.Active {
				pageRef += "，当前页面"
			}
			et.Description = fmt.Sprintf("%s【执行页面：%s (%s)】", et.Description, et.PageLabel, pageRef)
			out = append(out, et)
		}
	}
	return out
}
```

- [ ] **Step 2: 写测试 `go/pkg/core/catalog_test.go`**

```go
package core

import "testing"

type fakePages struct {
	pages  map[string][]string
	active map[string]string
	labels map[string]string
}

func (f *fakePages) PagesOfSession(sessionID string) []string { return f.pages[sessionID] }
func (f *fakePages) ActivePageOfSession(sessionID string) string { return f.active[sessionID] }
func (f *fakePages) LabelOfPage(pageID string) string        { return f.labels[pageID] }

func findTool(tools []ExposedTool, name string) *ExposedTool {
	for i := range tools {
		if tools[i].ToolName == name {
			return &tools[i]
		}
	}
	return nil
}

func TestExposeServerToolKeepsName(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterServerTool(&ToolSpec{Name: "order.submit", Description: "提交订单"})
	c := NewCatalog(reg, &fakePages{})
	sess := &ConversationSession{ID: "s1"}
	tools := c.Expose(sess)
	if len(tools) != 1 || tools[0].ToolName != "order.submit" {
		t.Fatalf("unexpected tools: %+v", tools)
	}
	if tools[0].Description != "提交订单" {
		t.Fatalf("server tool description must not be annotated: %q", tools[0].Description)
	}
}

func TestExposeSinglePageToolUsesBaseName(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "order.submit", Description: "提交订单"})
	pages := &fakePages{pages: map[string][]string{"s1": {"p1"}}, labels: map[string]string{"p1": "订单详情"}}
	c := NewCatalog(reg, pages)
	tools := c.Expose(&ConversationSession{ID: "s1"})
	got := findTool(tools, "order.submit")
	if got == nil {
		t.Fatalf("base name expected, got %+v", tools)
	}
	if got.Description != "提交订单【执行页面：订单详情 (p1)】" {
		t.Fatalf("unexpected description: %q", got.Description)
	}
}

func TestExposeDuplicatePageToolsGetSuffix(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "order.submit", Description: "提交订单"})
	_ = reg.RegisterPageTool("p2", &ToolSpec{Name: "order.submit", Description: "提交订单"})
	pages := &fakePages{
		pages:  map[string][]string{"s1": {"p1", "p2"}},
		active: map[string]string{"s1": "p2"},
		labels: map[string]string{"p1": "订单A", "p2": "订单B"},
	}
	c := NewCatalog(reg, pages)
	tools := c.Expose(&ConversationSession{ID: "s1"})
	if findTool(tools, "order.submit") != nil {
		t.Fatal("base name must be disambiguated when duplicated")
	}
	a := findTool(tools, "order.submit@p1")
	b := findTool(tools, "order.submit@p2")
	if a == nil || b == nil {
		t.Fatalf("expected suffixed tools, got %+v", tools)
	}
	if b.Description != "提交订单【执行页面：订单B (p2，当前页面)】" {
		t.Fatalf("active page must be marked: %q", b.Description)
	}
	if a.Description != "提交订单【执行页面：订单A (p1)】" {
		t.Fatalf("unexpected description: %q", a.Description)
	}
}

func TestExposePageToolCollidingWithServerToolGetsSuffix(t *testing.T) {
	reg := NewRegistry()
	_ = reg.RegisterServerTool(&ToolSpec{Name: "order.submit", Description: "服务端提交"})
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "order.submit", Description: "页面提交"})
	pages := &fakePages{pages: map[string][]string{"s1": {"p1"}}, labels: map[string]string{"p1": "订单详情"}}
	c := NewCatalog(reg, pages)
	tools := c.Expose(&ConversationSession{ID: "s1"})
	if findTool(tools, "order.submit") == nil {
		t.Fatal("server tool must keep base name")
	}
	if findTool(tools, "order.submit@p1") == nil {
		t.Fatalf("page tool must be suffixed, got %+v", tools)
	}
}

func TestExposeNilSession(t *testing.T) {
	reg := NewRegistry()
	c := NewCatalog(reg, &fakePages{})
	if got := c.Expose(nil); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
}
```

- [ ] **Step 3: 运行测试**

Run: `cd go && go test ./pkg/core/ -run TestExpose -v`
Expected: 全部 PASS

- [ ] **Step 4: 提交**

```bash
git add go/pkg/core
git commit -m "feat(core): 工具表渲染与同名消歧"
```

---

## Task 5: 执行器 —— 路由、超时、取消

**Files:**
- Create: `go/pkg/core/transport.go`
- Create: `go/pkg/core/executor.go`
- Test: `go/pkg/core/executor_test.go`

- [ ] **Step 1: 写 `go/pkg/core/transport.go`**

```go
package core

import "encoding/json"

// InvokeRequest 是一次页面工具调用的下发载荷。
type InvokeRequest struct {
	InvokeID    string
	PageID      string
	Name        string
	Args        json.RawMessage
	Credentials *Credentials
	TimeoutMs   int
}

// Transport 把工具调用下发到目标页面。由 server 层实现（WebSocket）。
type Transport interface {
	Send(pageID string, req InvokeRequest) error
}
```

- [ ] **Step 2: 写 `go/pkg/core/executor.go`**

```go
package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"
)

// DefaultTimeout 是页面工具的默认执行超时。
const DefaultTimeout = 30 * time.Second

// SessionStore 提供会话查询。由 server 层实现。
type SessionStore interface {
	Session(sessionID string) (*ConversationSession, bool)
}

// Executor 是唯一的工具执行入口。它不认识 MCP、不认识 WebSocket。
type Executor struct {
	catalog *Catalog
	store   SessionStore
	tr      Transport
	timeout time.Duration

	mu      sync.Mutex
	pending map[string]chan ToolResult
}

// NewExecutor 创建执行器。
func NewExecutor(catalog *Catalog, store SessionStore, tr Transport, timeout time.Duration) *Executor {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return &Executor{
		catalog: catalog,
		store:   store,
		tr:      tr,
		timeout: timeout,
		pending: map[string]chan ToolResult{},
	}
}

// InvokeOptions 是调用的可选参数。
type InvokeOptions struct {
	// PageID 指定目标页面；为空时由暴露的工具表唯一确定。
	PageID string
}

// Invoke 执行一次工具调用。无论成功失败都返回 ToolResult，绝不返回 error。
func (e *Executor) Invoke(ctx context.Context, sessionID, exposedName string, args json.RawMessage, opt InvokeOptions) ToolResult {
	sess, ok := e.store.Session(sessionID)
	if !ok {
		return Fail(ErrPageGone, "session not found: "+sessionID, true)
	}
	tools := e.catalog.Expose(sess)

	var target *ExposedTool
	for i := range tools {
		if tools[i].ToolName == exposedName {
			target = &tools[i]
			break
		}
	}
	if target == nil {
		return Fail(ErrInvalidTool, "tool not found: "+exposedName, false)
	}

	if target.Scope == ScopeServer {
		tc := &ToolCtx{
			SessionID:   sessionID,
			SiteID:      target.SiteID,
			UserID:      target.UserID,
			PageID:      target.PageID,
			Credentials: target.Credentials,
		}
		return target.Spec.Handler(ctx, args, tc)
	}

	pageID := target.PageID
	if opt.PageID != "" && opt.PageID != pageID {
		return Fail(ErrInvalidTool, "tool "+exposedName+" is not available on page "+opt.PageID, false)
	}

	timeout := e.timeout
	if target.Spec.TimeoutMs > 0 {
		timeout = time.Duration(target.Spec.TimeoutMs) * time.Millisecond
	}

	ch := make(chan ToolResult, 1)
	invokeID := newID()
	e.mu.Lock()
	e.pending[invokeID] = ch
	e.mu.Unlock()

	err := e.tr.Send(pageID, InvokeRequest{
		InvokeID:    invokeID,
		PageID:      pageID,
		Name:        target.Spec.Name,
		Args:        args,
		Credentials: target.Credentials,
		TimeoutMs:   int(timeout / time.Millisecond),
	})
	if err != nil {
		e.removePending(invokeID)
		return Fail(ErrPageGone, "failed to dispatch tool call: "+err.Error(), true)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res
	case <-timer.C:
		e.removePending(invokeID)
		return Fail(ErrTimeout, "tool call timed out after "+timeout.String(), true)
	case <-ctx.Done():
		e.removePending(invokeID)
		return Fail(ErrUserCancelled, "tool call cancelled", false)
	}
}

// Deliver 投递浏览器回传的工具执行结果。返回 false 表示该调用已超时或已取消。
func (e *Executor) Deliver(invokeID string, res ToolResult) bool {
	e.mu.Lock()
	ch, ok := e.pending[invokeID]
	if ok {
		delete(e.pending, invokeID)
	}
	e.mu.Unlock()
	if !ok {
		return false
	}
	ch <- res
	return true
}

func (e *Executor) removePending(invokeID string) {
	e.mu.Lock()
	delete(e.pending, invokeID)
	e.mu.Unlock()
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(b)
}
```

- [ ] **Step 3: 写测试 `go/pkg/core/executor_test.go`**

```go
package core

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// fakeTransport 记录下发过的调用。内部加锁，因为 Send 由主 goroutine 调用，
// 而测试的后台 goroutine 会读取 sent 来投递结果（需 -race 干净）。
type fakeTransport struct {
	mu   sync.Mutex
	sent []InvokeRequest
	fail bool
}

func (f *fakeTransport) Send(pageID string, req InvokeRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errFakeTransport
	}
	f.sent = append(f.sent, req)
	return nil
}

// last 返回已下发调用的副本。
func (f *fakeTransport) last() (InvokeRequest, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return InvokeRequest{}, false
	}
	return f.sent[len(f.sent)-1], true
}

// count 返回已下发调用数。
func (f *fakeTransport) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

// waitForSend 阻塞直到至少下发一次，返回该调用。
func (f *fakeTransport) waitForSend(t *testing.T) InvokeRequest {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if req, ok := f.last(); ok {
			return req
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("transport never sent a request")
	return InvokeRequest{}
}

var errFakeTransport = &fakeError{"dispatch failed"}

type fakeError struct{ msg string }

func (e *fakeError) Error() string { return e.msg }

type fakeStore struct{ sess *ConversationSession }

func (f *fakeStore) Session(id string) (*ConversationSession, bool) {
	if f.sess == nil || f.sess.ID != id {
		return nil, false
	}
	return f.sess, true
}

func newTestExecutor(t *testing.T) (*Executor, *Registry, *fakeTransport, *fakePages) {
	t.Helper()
	reg := NewRegistry()
	pages := &fakePages{
		pages:  map[string][]string{"s1": {"p1"}},
		active: map[string]string{"s1": "p1"},
		labels: map[string]string{"p1": "订单详情"},
	}
	cat := NewCatalog(reg, pages)
	tr := &fakeTransport{}
	store := &fakeStore{sess: &ConversationSession{ID: "s1", SiteID: "acme.com", UserID: "u1"}}
	return NewExecutor(cat, store, tr, 50*time.Millisecond), reg, tr, pages
}

func TestInvokeServerToolCallsHandler(t *testing.T) {
	ex, reg, _, _ := newTestExecutor(t)
	called := false
	_ = reg.RegisterServerTool(&ToolSpec{
		Name: "a.b", Description: "d", InputSchema: map[string]any{},
		Handler: func(ctx context.Context, args json.RawMessage, tc *ToolCtx) ToolResult {
			called = true
			if tc.UserID != "u1" || tc.SiteID != "acme.com" {
				t.Fatalf("unexpected tool ctx: %+v", tc)
			}
			return OKResult("done")
		},
	})
	res := ex.Invoke(context.Background(), "s1", "a.b", json.RawMessage(`{}`), InvokeOptions{})
	if !res.OK || res.Data != "done" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !called {
		t.Fatal("handler must be called")
	}
}

func TestInvokeUnknownTool(t *testing.T) {
	ex, _, _, _ := newTestExecutor(t)
	res := ex.Invoke(context.Background(), "s1", "nope", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrInvalidTool {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestInvokeUnknownSession(t *testing.T) {
	ex, _, _, _ := newTestExecutor(t)
	res := ex.Invoke(context.Background(), "missing", "a.b", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrPageGone {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestInvokePageToolDispatchesAndDelivers(t *testing.T) {
	ex, reg, tr, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	go func() {
		req := tr.waitForSend(t)
		ex.Deliver(req.InvokeID, OKResult(map[string]any{"v": 1}))
	}()
	res := ex.Invoke(context.Background(), "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{})
	if !res.OK {
		t.Fatalf("unexpected result: %+v", res)
	}
	req, ok := tr.last()
	if !ok || req.PageID != "p1" || req.Name != "x.y" {
		t.Fatalf("unexpected dispatch: %+v", req)
	}
	if got := tr.count(); got != 1 {
		t.Fatalf("expected 1 dispatch, got %d", got)
	}
}

func TestInvokePageToolTimeout(t *testing.T) {
	ex, reg, _, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	res := ex.Invoke(context.Background(), "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrTimeout || !res.Error.Retriable {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestInvokePageToolDispatchFailure(t *testing.T) {
	ex, reg, tr, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	tr.fail = true
	res := ex.Invoke(context.Background(), "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrPageGone {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestInvokeCancelledByContext(t *testing.T) {
	ex, reg, _, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(5 * time.Millisecond); cancel() }()
	res := ex.Invoke(ctx, "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{})
	if res.OK || res.Error.Code != ErrUserCancelled {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestDeliverUnknownInvokeID(t *testing.T) {
	ex, _, _, _ := newTestExecutor(t)
	if ex.Deliver("nope", OKResult(nil)) {
		t.Fatal("delivering to unknown invoke id must return false")
	}
}

func TestInvokeRejectsWrongExplicitPage(t *testing.T) {
	ex, reg, _, _ := newTestExecutor(t)
	_ = reg.RegisterPageTool("p1", &ToolSpec{Name: "x.y", Description: "d"})
	res := ex.Invoke(context.Background(), "s1", "x.y", json.RawMessage(`{}`), InvokeOptions{PageID: "p9"})
	if res.OK || res.Error.Code != ErrInvalidTool {
		t.Fatalf("unexpected result: %+v", res)
	}
}
```

- [ ] **Step 4: 运行测试**

Run: `cd go && go test ./pkg/core/ -v`
Expected: 全部 PASS

- [ ] **Step 5: 提交**

```bash
git add go/pkg/core
git commit -m "feat(core): 工具执行器（路由、超时、取消、结果投递）"
```

---

## Task 6: WebSocket 消息编解码

**Files:**
- Create: `go/pkg/server/wsmsg.go`
- Test: `go/pkg/server/wsmsg_test.go`

- [ ] **Step 1: 写 `go/pkg/server/wsmsg.go`**

```go
package server

import (
	"encoding/json"
	"fmt"
)

// 上行消息类型
const (
	MsgPageHello         = "page.hello"
	MsgToolRegister      = "tool.register"
	MsgToolUnregister    = "tool.unregister"
	MsgToolResult        = "tool.result"
	MsgSnapshotUpdate    = "snapshot.update"
	MsgChatMessage       = "chat.message"
	MsgChatCancel        = "chat.cancel"
	MsgPing              = "ping"
)

// 下行消息类型
const (
	MsgPageReady            = "page.ready"
	MsgToolInvoke           = "tool.invoke"
	MsgToolRevoke           = "tool.revoke"
	MsgConversationSwitched = "conversation.switched"
	MsgSnapshotRequest      = "snapshot.request"
	MsgChatDelta            = "chat.delta"
	MsgChatDone             = "chat.done"
	MsgChatError            = "chat.error"
	MsgError                = "error"
)

// Inbound 是浏览器 → 框架的统一信封。
type Inbound struct {
	Type string `json:"type"`
	// page.hello
	ClientID      string            `json:"clientId,omitempty"`
	SessionID     string            `json:"sessionId,omitempty"`
	UserToken     string            `json:"userToken,omitempty"`
	CredentialType string           `json:"credentialType,omitempty"`
	Capabilities  []string          `json:"capabilities,omitempty"`
	Page          *PagePayload      `json:"page,omitempty"`
	// tool.register / tool.unregister
	Tools []ToolSpecPayload `json:"tools,omitempty"`
	Names []string          `json:"names,omitempty"`
	// tool.result
	InvokeID   string           `json:"invokeId,omitempty"`
	Result     *ToolResultWire  `json:"result,omitempty"`
	SnapshotRev *int            `json:"snapshotRev,omitempty"`
	// chat.message
	Text string `json:"text,omitempty"`
	// ping
	Ts int64 `json:"ts,omitempty"`
}

// Outbound 是框架 → 浏览器的统一信封。
type Outbound struct {
	Type string `json:"type"`
	// page.ready
	ClientID  string `json:"clientId,omitempty"`
	PageID    string `json:"pageId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	UserID    string `json:"userId,omitempty"`
	// tool.invoke
	InvokeID    string          `json:"invokeId,omitempty"`
	PageID      string          `json:"pageId,omitempty"`
	Name        string          `json:"name,omitempty"`
	Args        json.RawMessage `json:"args,omitempty"`
	Credentials *CredentialsWire `json:"credentials,omitempty"`
	TimeoutMs   int             `json:"timeoutMs,omitempty"`
	// tool.revoke
	Names []string `json:"names,omitempty"`
	// snapshot.request
	Reason string `json:"reason,omitempty"`
	// chat.delta / chat.done / chat.error
	TurnID     string `json:"turnId,omitempty"`
	Text       string `json:"text,omitempty"`
	StopReason string `json:"stopReason,omitempty"`
	Message    string `json:"message,omitempty"`
	// ping
	Ts int64 `json:"ts,omitempty"`
}

// PagePayload 描述页面信息。
type PagePayload struct {
	Route  string `json:"route,omitempty"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	Origin string `json:"origin,omitempty"`
}

// ToolSpecPayload 是浏览器注册的工具描述。
type ToolSpecPayload struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations *AnnotationsWire `json:"annotations,omitempty"`
}

// ToolResultWire 是浏览器回传的结果。
type ToolResultWire struct {
	OK    bool             `json:"ok"`
	Data  json.RawMessage  `json:"data,omitempty"`
	Error *ToolErrorWire   `json:"error,omitempty"`
	UI    *UIPayloadWire   `json:"ui,omitempty"`
}

// ToolErrorWire 是错误描述。
type ToolErrorWire struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retriable bool   `json:"retriable"`
}

// UIPayloadWire 是面向前端的载荷。
type UIPayloadWire struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// AnnotationsWire 是 MCP 注解。
type AnnotationsWire struct {
	ReadOnlyHint    bool `json:"readOnlyHint,omitempty"`
	DestructiveHint bool `json:"destructiveHint,omitempty"`
	IdempotentHint  bool `json:"idempotentHint,omitempty"`
}

// CredentialsWire 是下发给浏览器的凭证。
type CredentialsWire struct {
	Type    string            `json:"type"`
	Value   string            `json:"value,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// DecodeInbound 解析一帧上行消息。
func DecodeInbound(raw []byte) (*Inbound, error) {
	var in Inbound
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("decode inbound: %w", err)
	}
	if in.Type == "" {
		return nil, fmt.Errorf("inbound message missing type")
	}
	return &in, nil
}

// EncodeOutbound 序列化一帧下行消息。
func EncodeOutbound(out Outbound) ([]byte, error) {
	return json.Marshal(out)
}
```

- [ ] **Step 2: 写测试 `go/pkg/server/wsmsg_test.go`**

```go
package server

import (
	"encoding/json"
	"testing"
)

func TestDecodeInboundRejectsMissingType(t *testing.T) {
	if _, err := DecodeInbound([]byte(`{"foo":1}`)); err == nil {
		t.Fatal("expected error for missing type")
	}
}

func TestDecodeInboundPageHello(t *testing.T) {
	in, err := DecodeInbound([]byte(`{"type":"page.hello","clientId":"c1","sessionId":"s1","userToken":"tk","capabilities":["ui"],"page":{"route":"/orders","title":"订单"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.Type != MsgPageHello || in.ClientID != "c1" || in.SessionID != "s1" || in.UserToken != "tk" {
		t.Fatalf("unexpected inbound: %+v", in)
	}
	if in.Page == nil || in.Page.Route != "/orders" {
		t.Fatalf("unexpected page: %+v", in.Page)
	}
}

func TestDecodeInboundToolResult(t *testing.T) {
	in, err := DecodeInbound([]byte(`{"type":"tool.result","invokeId":"i1","result":{"ok":true,"data":{"x":1}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if in.InvokeID != "i1" || in.Result == nil || !in.Result.OK {
		t.Fatalf("unexpected inbound: %+v", in)
	}
	if string(in.Result.Data) != `{"x":1}` {
		t.Fatalf("unexpected data: %s", in.Result.Data)
	}
}

func TestEncodeOutboundToolInvoke(t *testing.T) {
	out := Outbound{
		Type:      MsgToolInvoke,
		InvokeID:  "i1",
		PageID:    "p1",
		Name:      "x.y",
		Args:      json.RawMessage(`{"a":1}`),
		TimeoutMs: 30000,
	}
	raw, err := EncodeOutbound(out)
	if err != nil {
		t.Fatal(err)
	}
	var back Outbound
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Type != MsgToolInvoke || back.InvokeID != "i1" || string(back.Args) != `{"a":1}` {
		t.Fatalf("round trip mismatch: %+v", back)
	}
}
```

- [ ] **Step 3: 运行测试**

Run: `cd go && go test ./pkg/server/ -v`
Expected: 全部 PASS

- [ ] **Step 4: 提交**

```bash
git add go/pkg/server
git commit -m "feat(server): WebSocket 消息协议编解码"
```

---

## Task 7: SessionHub —— 连接管理、会话跟随、工具注册

**Files:**
- Create: `go/pkg/server/hub.go`
- Create: `go/pkg/server/wshandler.go`
- Test: `go/pkg/server/hub_test.go`

- [ ] **Step 1: 写 `go/pkg/server/hub.go`**

```go
package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

// Hub 管理所有浏览器连接、会话与页面工具注册。
type Hub struct {
	log *slog.Logger

	mu       sync.RWMutex
	conns    map[string]*conn // clientID -> conn
	pages    map[string]*core.PageConnection
	sessions map[string]*core.ConversationSession
	active   map[string]string // "siteID|userID" -> sessionID
	pageSeq  map[string]int    // sessionID -> 下一个 page 序号

	reg      *core.Registry
	exec     *core.Executor
	catalog  *core.Catalog
	notifier ToolSetNotifier
}

// ToolSetNotifier 在工具表变化时通知 MCP 连接推送 list_changed。
type ToolSetNotifier interface {
	NotifyToolSetChanged(sessionID string)
}

type conn struct {
	clientID  string
	sessionID string
	pageID    string
	siteID    string
	userID    string
	// fallbackSite 是当页面未声明 origin 时使用的站点标识（取自请求 Host）。
	fallbackSite string
	ws           *websocket.Conn
	send         chan []byte
	closeOnce    sync.Once
}

// NewHub 创建 Hub。
func NewHub(log *slog.Logger, reg *core.Registry, notifier ToolSetNotifier) *Hub {
	h := &Hub{
		log:      log,
		conns:    map[string]*conn{},
		pages:    map[string]*core.PageConnection{},
		sessions: map[string]*core.ConversationSession{},
		active:   map[string]string{},
		pageSeq:  map[string]int{},
		reg:      reg,
		notifier: notifier,
	}
	h.catalog = core.NewCatalog(reg, h)
	h.exec = core.NewExecutor(h.catalog, h, h, core.DefaultTimeout)
	return h
}

// Executor 暴露执行器，供 MCP 层调用。
func (h *Hub) Executor() *core.Executor { return h.exec }

// Registry 暴露注册表。
func (h *Hub) Registry() *core.Registry { return h.reg }

// Sessions 返回会话快照。
func (h *Hub) Sessions() map[string]*core.ConversationSession {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]*core.ConversationSession, len(h.sessions))
	for k, v := range h.sessions {
		out[k] = v
	}
	return out
}

// Session 实现 core.SessionStore。
func (h *Hub) Session(sessionID string) (*core.ConversationSession, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, ok := h.sessions[sessionID]
	return s, ok
}

// PagesOfSession 实现 core.PageIndex。
func (h *Hub) PagesOfSession(sessionID string) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, ok := h.sessions[sessionID]
	if !ok {
		return nil
	}
	out := make([]string, len(s.PageIDs))
	copy(out, s.PageIDs)
	return out
}

// ActivePageOfSession 实现 core.PageIndex。
func (h *Hub) ActivePageOfSession(sessionID string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, ok := h.sessions[sessionID]
	if !ok {
		return ""
	}
	return s.ActivePage
}

// LabelOfPage 实现 core.PageIndex。
func (h *Hub) LabelOfPage(pageID string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	p, ok := h.pages[pageID]
	if !ok {
		return pageID
	}
	if p.Page.Title != "" {
		return p.Page.Title
	}
	if p.Page.Route != "" {
		return p.Page.Route
	}
	return pageID
}

// Send 实现 core.Transport。
func (h *Hub) Send(pageID string, req core.InvokeRequest) error {
	h.mu.RLock()
	c, ok := h.conns[clientIDForPage(h.pages, pageID)]
	h.mu.RUnlock()
	if !ok {
		return fmt.Errorf("page %s has no live connection", pageID)
	}
	out := Outbound{
		Type:        MsgToolInvoke,
		InvokeID:    req.InvokeID,
		PageID:      req.PageID,
		Name:        req.Name,
		Args:        req.Args,
		Credentials: credentialsToWire(req.Credentials),
		TimeoutMs:   req.TimeoutMs,
	}
	raw, err := EncodeOutbound(out)
	if err != nil {
		return err
	}
	return c.enqueue(raw)
}

func clientIDForPage(pages map[string]*core.PageConnection, pageID string) string {
	if p, ok := pages[pageID]; ok {
		return p.ClientID
	}
	return ""
}

// --- 会话管理 ---

// resolveSessionLocked 决定页面加入哪个会话：显式 sessionId 优先，否则该用户的活动会话，否则新建。
// 调用方必须已持有 h.mu。
func (h *Hub) resolveSessionLocked(siteID, userID, requested string) *core.ConversationSession {
	if requested != "" {
		if s, ok := h.sessions[requested]; ok {
			return s
		}
	}
	key := siteID + "|" + userID
	if id, ok := h.active[key]; ok {
		if s, ok := h.sessions[id]; ok {
			return s
		}
	}
	s := &core.ConversationSession{
		ID:        newID(),
		SiteID:    siteID,
		UserID:    userID,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	h.sessions[s.ID] = s
	h.active[key] = s.ID
	return s
}

// attachPage 把页面加入会话并分配 pageId。
func (h *Hub) attachPage(c *conn, page core.PageInfo, userID string, caps []string) *core.PageConnection {
	h.mu.Lock()
	defer h.mu.Unlock()
	sess := h.resolveSessionLocked(c.siteID, userID, c.sessionID)
	seq := h.pageSeq[sess.ID] + 1
	h.pageSeq[sess.ID] = seq
	pageID := fmt.Sprintf("p%d", seq)
	pc := &core.PageConnection{
		ID:           pageID,
		ClientID:     c.clientID,
		SessionID:    sess.ID,
		SiteID:       c.siteID,
		UserID:       userID,
		Page:         page,
		ConnectedAt:  time.Now(),
		Capabilities: caps,
		Bindings:     map[string]*core.Binding{},
	}
	h.pages[pageID] = pc
	sess.PageIDs = append(sess.PageIDs, pageID)
	sess.ActivePage = pageID
	c.sessionID = sess.ID
	c.pageID = pageID
	c.userID = userID
	return pc
}

// detachPage 移除页面与其工具。
func (h *Hub) detachPage(clientID string) {
	h.mu.Lock()
	c, ok := h.conns[clientID]
	if !ok {
		h.mu.Unlock()
		return
	}
	pageID := c.pageID
	delete(h.conns, clientID)
	if pageID != "" {
		delete(h.pages, pageID)
		if s, ok := h.sessions[c.sessionID]; ok {
			s.PageIDs = removeString(s.PageIDs, pageID)
			if s.ActivePage == pageID {
				s.ActivePage = ""
				if len(s.PageIDs) > 0 {
					s.ActivePage = s.PageIDs[len(s.PageIDs)-1]
				}
			}
		}
	}
	sessionID := c.sessionID
	h.mu.Unlock()

	if pageID != "" {
		h.reg.RemovePage(pageID)
		if h.notifier != nil && sessionID != "" {
			h.notifier.NotifyToolSetChanged(sessionID)
		}
	}
}

// registerPageTools 注册页面工具并通知 MCP 侧刷新。
func (h *Hub) registerPageTools(pageID string, specs []ToolSpecPayload) {
	names := make([]string, 0, len(specs))
	for _, sp := range specs {
		spec := &core.ToolSpec{
			Name:        sp.Name,
			Title:       sp.Title,
			Description: sp.Description,
			Scope:       core.ScopePage,
			InputSchema: sp.InputSchema,
		}
		if sp.Annotations != nil {
			spec.Annotations = &core.Annotations{
				ReadOnlyHint:    sp.Annotations.ReadOnlyHint,
				DestructiveHint: sp.Annotations.DestructiveHint,
				IdempotentHint:  sp.Annotations.IdempotentHint,
			}
		}
		if err := h.reg.RegisterPageTool(pageID, spec); err != nil {
			h.log.Warn("register page tool failed", "tool", sp.Name, "err", err)
			continue
		}
		names = append(names, sp.Name)
	}
	if len(names) > 0 && h.notifier != nil {
		h.mu.RLock()
		sessionID := ""
		if p, ok := h.pages[pageID]; ok {
			sessionID = p.SessionID
		}
		h.mu.RUnlock()
		if sessionID != "" {
			h.notifier.NotifyToolSetChanged(sessionID)
		}
	}
}

// unregisterPageTools 移除页面工具。
func (h *Hub) unregisterPageTools(pageID string, names []string) {
	removed := h.reg.UnregisterPageTool(pageID, names)
	if len(removed) == 0 || h.notifier == nil {
		return
	}
	h.mu.RLock()
	sessionID := ""
	if p, ok := h.pages[pageID]; ok {
		sessionID = p.SessionID
	}
	h.mu.RUnlock()
	if sessionID != "" {
		h.notifier.NotifyToolSetChanged(sessionID)
	}
}

// deliverResult 把浏览器回传的结果投递给执行器。
func (h *Hub) deliverResult(invokeID string, res *ToolResultWire) {
	if res == nil {
		h.exec.Deliver(invokeID, core.Fail(core.ErrToolError, "empty result", false))
		return
	}
	out := core.ToolResult{OK: res.OK}
	if res.Error != nil {
		out.Error = &core.ToolError{
			Code:      res.Error.Code,
			Message:   res.Error.Message,
			Retriable: res.Error.Retriable,
		}
	}
	if len(res.Data) > 0 {
		out.Data = json.RawMessage(res.Data)
	}
	if res.UI != nil {
		out.UI = &core.UIPayload{Kind: res.UI.Kind}
		if len(res.UI.Payload) > 0 {
			out.UI.Payload = json.RawMessage(res.UI.Payload)
		}
	}
	h.exec.Deliver(invokeID, out)
}

// --- 连接 ---

func (c *conn) enqueue(raw []byte) error {
	select {
	case c.send <- raw:
		return nil
	default:
		return fmt.Errorf("send queue full for client %s", c.clientID)
	}
}

func (c *conn) close() {
	c.closeOnce.Do(func() {
		close(c.send)
		_ = c.ws.Close(websocket.StatusNormalClosure, "bye")
	})
}

func removeString(list []string, v string) []string {
	out := list[:0]
	for _, s := range list {
		if s != v {
			out = append(out, s)
		}
	}
	return out
}

func credentialsToWire(c *core.Credentials) *CredentialsWire {
	if c == nil {
		return nil
	}
	return &CredentialsWire{Type: c.Type, Value: c.Value, Headers: c.Headers}
}
```

- [ ] **Step 2: 写 `go/pkg/server/wshandler.go`**

```go
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

// WSHandler 处理 /ws 端点。
type WSHandler struct {
	log *slog.Logger
	hub *Hub
}

// NewWSHandler 创建 WS 处理器。
func NewWSHandler(log *slog.Logger, hub *Hub) *WSHandler {
	return &WSHandler{log: log, hub: hub}
}

const (
	writeWait  = 10 * time.Second
	pongWait   = 60 * time.Second
	pingPeriod = 25 * time.Second
)

// ServeHTTP 升级连接并进入消息循环。
func (h *WSHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"*"},
	})
	if err != nil {
		h.log.Debug("websocket accept failed", "err", err)
		return
	}
	c := &conn{ws: ws, send: make(chan []byte, 64), fallbackSite: core.NormalizeOrigin(r.Host)}
	ctx := r.Context()

	// 写循环
	go func() {
		ticker := time.NewTicker(pingPeriod)
		defer ticker.Stop()
		for {
			select {
			case raw, ok := <-c.send:
				if !ok {
					return
				}
				wctx, cancel := context.WithTimeout(ctx, writeWait)
				err := ws.Write(wctx, websocket.MessageText, raw)
				cancel()
				if err != nil {
					return
				}
			case <-ticker.C:
				raw, _ := EncodeOutbound(Outbound{Type: MsgPing, Ts: time.Now().UnixMilli()})
				wctx, cancel := context.WithTimeout(ctx, writeWait)
				err := ws.Write(wctx, websocket.MessageText, raw)
				cancel()
				if err != nil {
					return
				}
			}
		}
	}()

	defer func() {
		h.hub.detachPage(c.clientID)
		c.close()
	}()

	for {
		typ, raw, err := ws.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		in, err := DecodeInbound(raw)
		if err != nil {
			h.log.Debug("bad inbound message", "err", err)
			continue
		}
		if !h.handle(ctx, c, in) {
			return
		}
	}
}

// handle 处理一条上行消息。返回 false 表示连接应结束。
func (h *WSHandler) handle(ctx context.Context, c *conn, in *Inbound) bool {
	switch in.Type {
	case MsgPageHello:
		if c.clientID == "" {
			c.clientID = in.ClientID
		}
		if c.clientID == "" {
			c.clientID = newID()
		}
		c.sessionID = in.SessionID
		origin := ""
		if in.Page != nil {
			origin = in.Page.Origin
		}
		siteID := core.NormalizeOrigin(origin)
		if siteID == "" {
			siteID = c.fallbackSite
		}
		c.siteID = siteID
		page := core.PageInfo{}
		if in.Page != nil {
			page = core.PageInfo{Route: in.Page.Route, Title: in.Page.Title, URL: in.Page.URL, Origin: in.Page.Origin}
		}
		userID := in.UserToken
		if userID == "" {
			userID = "anonymous"
		}
		pc := h.hub.attachPage(c, page, userID, in.Capabilities)

		// 登记凭证到会话
		if in.UserToken != "" {
			h.hub.mu.Lock()
			if s, ok := h.hub.sessions[pc.SessionID]; ok {
				s.Credentials = &core.Credentials{Type: in.CredentialType, Value: in.UserToken}
			}
			h.hub.mu.Unlock()
		}

		h.hub.mu.Lock()
		h.hub.conns[c.clientID] = c
		h.hub.mu.Unlock()

		out, _ := EncodeOutbound(Outbound{
			Type:      MsgPageReady,
			ClientID:  c.clientID,
			PageID:    pc.ID,
			SessionID: pc.SessionID,
			UserID:    userID,
		})
		return c.enqueue(out) == nil

	case MsgToolRegister:
		if c.pageID == "" {
			return true
		}
		h.hub.registerPageTools(c.pageID, in.Tools)
		return true

	case MsgToolUnregister:
		if c.pageID == "" {
			return true
		}
		h.hub.unregisterPageTools(c.pageID, in.Names)
		return true

	case MsgToolResult:
		h.hub.deliverResult(in.InvokeID, in.Result)
		return true

	case MsgPing:
		out, _ := EncodeOutbound(Outbound{Type: MsgPing, Ts: in.Ts})
		_ = c.enqueue(out)
		return true

	default:
		// M1 不实现 chat.* / snapshot.*；显式忽略而不断开连接。
		h.log.Debug("unhandled inbound type", "type", in.Type)
		return true
	}
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return time.Now().UTC().Format("20060102150405.000000000")
	}
	return hex.EncodeToString(b)
}
```

> 实现注意（已落实到上方代码）：`handle` 不持有 `*http.Request`，因此站点标识在 `ServeHTTP` 中由 `r.Host` 预先算好并存入 `conn.fallbackSite`；页面若声明了 `page.origin` 则以它为准。另外 `in.Page` 是指针，读取 `Origin` 前必须判空。

- [ ] **Step 3: 写测试 `go/pkg/server/hub_test.go`**

```go
package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

func newTestServer(t *testing.T) (*httptest.Server, *Hub) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(log, hub))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, hub
}

func dialWS(t *testing.T, srv *httptest.Server) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(websocket.StatusNormalClosure, "") })
	return c
}

func readMsg(t *testing.T, c *websocket.Conn) Outbound {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	msg, err := readMsgAsync(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// readMsgAsync 读取一帧下行消息。可在 goroutine 中使用（不调用 t.Fatal）。
func readMsgAsync(ctx context.Context, c *websocket.Conn) (Outbound, error) {
	_, raw, err := c.Read(ctx)
	if err != nil {
		return Outbound{}, err
	}
	var out Outbound
	if err := json.Unmarshal(raw, &out); err != nil {
		return Outbound{}, err
	}
	return out, nil
}

func writeMsg(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
}

func TestPageHelloAssignsPageAndSession(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": "c1", "userToken": "u1",
		"page": map[string]any{"route": "/orders", "title": "订单", "origin": "https://acme.com"},
	})
	out := readMsg(t, c)
	if out.Type != MsgPageReady {
		t.Fatalf("unexpected type %q", out.Type)
	}
	if out.PageID != "p1" {
		t.Fatalf("page id = %q, want p1", out.PageID)
	}
	if out.SessionID == "" {
		t.Fatal("session id must be assigned")
	}
	if out.UserID != "u1" {
		t.Fatalf("user id = %q", out.UserID)
	}
	if got := hub.PagesOfSession(out.SessionID); len(got) != 1 || got[0] != "p1" {
		t.Fatalf("unexpected pages %+v", got)
	}
}

func TestSecondPageJoinsSameSession(t *testing.T) {
	srv, hub := newTestServer(t)
	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{"type": "page.hello", "clientId": "c1", "userToken": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	o1 := readMsg(t, c1)

	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{"type": "page.hello", "clientId": "c2", "userToken": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	o2 := readMsg(t, c2)

	if o1.SessionID != o2.SessionID {
		t.Fatalf("pages must share the active session: %q vs %q", o1.SessionID, o2.SessionID)
	}
	if o2.PageID != "p2" {
		t.Fatalf("second page id = %q, want p2", o2.PageID)
	}
	if got := hub.PagesOfSession(o1.SessionID); len(got) != 2 {
		t.Fatalf("unexpected pages %+v", got)
	}
}

func TestDifferentUsersGetDifferentSessions(t *testing.T) {
	srv, _ := newTestServer(t)
	c1 := dialWS(t, srv)
	writeMsg(t, c1, map[string]any{"type": "page.hello", "clientId": "c1", "userToken": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	o1 := readMsg(t, c1)
	c2 := dialWS(t, srv)
	writeMsg(t, c2, map[string]any{"type": "page.hello", "clientId": "c2", "userToken": "u2", "page": map[string]any{"origin": "https://acme.com"}})
	o2 := readMsg(t, c2)
	if o1.SessionID == o2.SessionID {
		t.Fatal("different users must not share a session")
	}
}

func TestRegisterPageToolAppearsInCatalog(t *testing.T) {
	srv, hub := newTestServer(t)
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{"type": "page.hello", "clientId": "c1", "userToken": "u1", "page": map[string]any{"origin": "https://acme.com"}})
	ready := readMsg(t, c)

	writeMsg(t, c, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{"name": "order.submit", "description": "提交订单", "inputSchema": map[string]any{"type": "object"}},
		},
	})
	// 注册后工具应在 catalog 中可见
	deadline := time.Now().Add(2 * time.Second)
	var found bool
	for time.Now().Before(deadline) {
		sess, ok := hub.Session(ready.SessionID)
		if ok {
			for _, t := range hub.catalog.Expose(sess) {
				if t.ToolName == "order.submit" {
					found = true
				}
			}
		}
		if found {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !found {
		t.Fatal("registered tool must be exposed")
	}
}
```

> 注意：测试文件需要 `import "github.com/aibridge/ai-bridge/go/pkg/core"`，且 `newTestServer` 中 `hub` 变量需要能被访问 `hub.catalog`（同包测试，可直接访问未导出字段）。

- [ ] **Step 4: 运行测试**

Run: `cd go && go test ./pkg/server/ -v`
Expected: 全部 PASS。若 `w.Host()` 编译错误，按 Step 2 的说明改为在 `ServeHTTP` 中计算 `siteID` 并赋给 `c.siteID`。

- [ ] **Step 5: 提交**

```bash
git add go/pkg/server
git commit -m "feat(server): SessionHub 与 WebSocket 端点"
```

---

## Task 8: MCP 桥接 —— Streamable HTTP + JSON-RPC 2.0

**Files:**
- Create: `go/pkg/server/mcp.go`
- Create: `go/pkg/server/mcptools.go`
- Test: `go/pkg/server/mcp_test.go`

- [ ] **Step 1: 写 `go/pkg/server/mcptools.go`**

```go
package server

import (
	"encoding/json"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// MCPProtocolVersion 是本框架实现的 MCP 协议版本。
const MCPProtocolVersion = "2025-06-18"

// mcpTool 是 tools/list 中的一个工具。
type mcpTool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations *mcpAnnotations `json:"annotations,omitempty"`
}

type mcpAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint,omitempty"`
	DestructiveHint bool `json:"destructiveHint,omitempty"`
	IdempotentHint  bool `json:"idempotentHint,omitempty"`
}

// mcpContent 是 tools/call 返回的内容块。
type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// mcpCallResult 是 tools/call 的结果。
type mcpCallResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

// listPagesTool 是框架内置的会话级工具。
const listPagesToolName = "list_pages"

func toMCPTools(tools []core.ExposedTool) []mcpTool {
	out := make([]mcpTool, 0, len(tools))
	for _, t := range tools {
		mt := mcpTool{
			Name:        t.ToolName,
			Title:       t.Spec.Title,
			Description: t.Description,
			InputSchema: t.Spec.InputSchema,
		}
		if mt.InputSchema == nil {
			mt.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		if t.Spec.Annotations != nil {
			mt.Annotations = &mcpAnnotations{
				ReadOnlyHint:    t.Spec.Annotations.ReadOnlyHint,
				DestructiveHint: t.Spec.Annotations.DestructiveHint,
				IdempotentHint:  t.Spec.Annotations.IdempotentHint,
			}
		}
		out = append(out, mt)
	}
	return out
}

// toMCPResult 把内部 ToolResult 映射为 MCP 调用结果。
func toMCPResult(res core.ToolResult) mcpCallResult {
	if !res.OK {
		payload := map[string]any{}
		if res.Error != nil {
			payload["code"] = res.Error.Code
			payload["message"] = res.Error.Message
			payload["retriable"] = res.Error.Retriable
		}
		return mcpCallResult{
			IsError: true,
			Content: []mcpContent{{Type: "text", Text: mustJSON(payload)}},
		}
	}
	content := []mcpContent{{Type: "text", Text: mustJSON(res.Data)}}
	if res.UI != nil {
		content = append(content, mcpContent{Type: "text", Text: mustJSON(map[string]any{
			"ui": map[string]any{"kind": res.UI.Kind, "payload": res.UI.Payload},
		})})
	}
	return mcpCallResult{Content: content}
}

// listPagesResult 构造 list_pages 的返回数据。
func listPagesResult(hub *Hub, sessionID string) []map[string]any {
	if _, ok := hub.Session(sessionID); !ok {
		return nil
	}
	active := hub.ActivePageOfSession(sessionID)
	out := []map[string]any{}
	for _, pid := range hub.PagesOfSession(sessionID) {
		names := []string{}
		for _, spec := range hub.Registry().PageTools(pid) {
			names = append(names, spec.Name)
		}
		out = append(out, map[string]any{
			"pageId":    pid,
			"label":     hub.LabelOfPage(pid),
			"route":     pageRoute(hub, pid),
			"active":    pid == active,
			"toolNames": names,
		})
	}
	return out
}

func pageRoute(hub *Hub, pageID string) string {
	hub.mu.RLock()
	defer hub.mu.RUnlock()
	if p, ok := hub.pages[pageID]; ok {
		return p.Page.Route
	}
	return ""
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}
```

- [ ] **Step 2: 写 `go/pkg/server/mcp.go`**

```go
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// JSON-RPC 2.0
const (
	rpcVersion = "2.0"

	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// mcpStream 是一条与某个会话绑定的 SSE 通知通道。
type mcpStream struct {
	sessionID string
	ch        chan []byte
	closeOnce sync.Once
}

func (s *mcpStream) close() {
	s.closeOnce.Do(func() { close(s.ch) })
}

// MCPHandler 提供 /mcp/{sessionId} 端点。
type MCPHandler struct {
	hub *Hub

	mu      sync.Mutex
	streams map[string]*mcpStream
}

// NewMCPHandler 创建 MCP 处理器。
func NewMCPHandler(hub *Hub) *MCPHandler {
	h := &MCPHandler{hub: hub, streams: map[string]*mcpStream{}}
	hub.notifier = h
	return h
}

// NotifyToolSetChanged 实现 ToolSetNotifier。
func (h *MCPHandler) NotifyToolSetChanged(sessionID string) {
	h.mu.Lock()
	st, ok := h.streams[sessionID]
	h.mu.Unlock()
	if !ok {
		return
	}
	payload := mustJSON(map[string]any{
		"jsonrpc": rpcVersion,
		"method":  "notifications/tools/list_changed",
	})
	select {
	case st.ch <- []byte(payload):
	default:
	}
}

// ServeHTTP 处理 MCP 请求。路径形如 /mcp/{sessionId}。
func (h *MCPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimPrefix(r.URL.Path, "/mcp/")
	sessionID = strings.Trim(sessionID, "/")
	if sessionID == "" {
		writeRPCError(w, nil, rpcInvalidRequest, "missing session id")
		return
	}
	if _, ok := h.hub.Session(sessionID); !ok {
		writeRPCError(w, nil, rpcInvalidRequest, "unknown session: "+sessionID)
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.serveStream(w, r, sessionID)
	case http.MethodPost:
		h.servePost(w, r, sessionID)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *MCPHandler) servePost(w http.ResponseWriter, r *http.Request, sessionID string) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeRPCError(w, nil, rpcParseError, "read body: "+err.Error())
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPCError(w, nil, rpcParseError, err.Error())
		return
	}
	if req.JSONRPC != rpcVersion || req.Method == "" {
		writeRPCError(w, req.ID, rpcInvalidRequest, "invalid jsonrpc request")
		return
	}

	// 通知（无 id）不返回响应体
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	result, rpcErr := h.dispatch(r.Context(), sessionID, &req)
	if rpcErr != nil {
		writeRPCError(w, req.ID, rpcErr.Code, rpcErr.Message)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rpcResponse{JSONRPC: rpcVersion, ID: req.ID, Result: result})
}

func (h *MCPHandler) dispatch(ctx context.Context, sessionID string, req *rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": MCPProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": true}},
			"serverInfo":      map[string]any{"name": "ai-bridge", "version": "0.1.0"},
		}, nil

	case "tools/list":
		sess, ok := h.hub.Session(sessionID)
		if !ok {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "unknown session"}
		}
		tools := toMCPTools(h.hub.catalog.Expose(sess))
		tools = append(tools, mcpTool{
			Name:        listPagesToolName,
			Description: "列出当前会话中所有可被操作的页面及其可用工具。",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		})
		return map[string]any{"tools": tools}, nil

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return nil, &rpcError{Code: rpcInvalidParams, Message: err.Error()}
			}
		}
		if params.Name == "" {
			return nil, &rpcError{Code: rpcInvalidParams, Message: "missing tool name"}
		}
		if params.Arguments == nil {
			params.Arguments = json.RawMessage(`{}`)
		}
		if params.Name == listPagesToolName {
			return toMCPResult(core.OKResult(listPagesResult(h.hub, sessionID))), nil
		}
		res := h.hub.Executor().Invoke(ctx, sessionID, params.Name, params.Arguments, core.InvokeOptions{})
		return toMCPResult(res), nil

	default:
		return nil, &rpcError{Code: rpcMethodNotFound, Message: "method not found: " + req.Method}
	}
}

func (h *MCPHandler) serveStream(w http.ResponseWriter, r *http.Request, sessionID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	st := &mcpStream{sessionID: sessionID, ch: make(chan []byte, 16)}
	h.mu.Lock()
	if old, ok := h.streams[sessionID]; ok {
		old.close()
	}
	h.streams[sessionID] = st
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		if cur, ok := h.streams[sessionID]; ok && cur == st {
			delete(h.streams, sessionID)
		}
		h.mu.Unlock()
		st.close()
	}()

	for {
		select {
		case <-r.Context().Done():
			return
		case payload, ok := <-st.ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", payload)
			flusher.Flush()
		}
	}
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rpcResponse{
		JSONRPC: rpcVersion,
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	})
}
```

- [ ] **Step 3: 写测试 `go/pkg/server/mcp_test.go`**

```go
package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
	"github.com/coder/websocket"
)

func newTestMCP(t *testing.T) (*httptest.Server, *Hub) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	mcp := NewMCPHandler(hub)
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(log, hub))
	mux.Handle("/mcp/", mcp)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, hub
}

func rpcCall(t *testing.T, srv *httptest.Server, sessionID string, req map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	url := srv.URL + "/mcp/" + sessionID
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("bad response %s: %v", raw, err)
	}
	return out
}

func TestMCPInitialize(t *testing.T) {
	srv, hub := newTestMCP(t)
	sessionID := sessionOnlyViaWS(t, srv, "c1", "u1")
	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	})
	res, ok := out["result"].(map[string]any)
	if !ok {
		t.Fatalf("unexpected response: %+v", out)
	}
	if res["protocolVersion"] != MCPProtocolVersion {
		t.Fatalf("unexpected protocol version %v", res["protocolVersion"])
	}
	if _, ok := out["error"]; ok {
		t.Fatalf("unexpected error: %+v", out["error"])
	}
	_ = hub
}

func TestMCPToolsListIncludesPageTools(t *testing.T) {
	srv, _ := newTestMCP(t)
	sessionID := sessionWithToolViaWS(t, srv, "c1", "u1", map[string]any{
		"name": "order.submit", "description": "提交订单",
		"inputSchema": map[string]any{"type": "object"},
	})
	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list",
	})
	res := out["result"].(map[string]any)
	tools := res["tools"].([]any)
	names := map[string]bool{}
	for _, x := range tools {
		names[x.(map[string]any)["name"].(string)] = true
	}
	if !names["order.submit"] {
		t.Fatalf("page tool missing: %+v", names)
	}
	if !names[listPagesToolName] {
		t.Fatalf("list_pages missing: %+v", names)
	}
}

func TestMCPToolsCallUnknownSession(t *testing.T) {
	srv, _ := newTestMCP(t)
	out := rpcCall(t, srv, "nope", map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/list",
	})
	if _, ok := out["error"]; !ok {
		t.Fatalf("expected error: %+v", out)
	}
}

func TestMCPUnknownMethod(t *testing.T) {
	srv, _ := newTestMCP(t)
	sessionID := sessionOnlyViaWS(t, srv, "c1", "u1")
	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "no/such",
	})
	errObj, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected error: %+v", out)
	}
	if int(errObj["code"].(float64)) != rpcMethodNotFound {
		t.Fatalf("unexpected code: %+v", errObj)
	}
}

func TestMCPToolsCallInvalidParams(t *testing.T) {
	srv, _ := newTestMCP(t)
	sessionID := sessionOnlyViaWS(t, srv, "c1", "u1")
	out := rpcCall(t, srv, sessionID, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{},
	})
	if _, ok := out["error"]; !ok {
		t.Fatalf("expected error: %+v", out)
	}
}

func TestToMCPResultMapping(t *testing.T) {
	ok := toMCPResult(core.OKResult(map[string]any{"v": 1}))
	if ok.IsError || len(ok.Content) != 1 || ok.Content[0].Text != `{"v":1}` {
		t.Fatalf("unexpected ok mapping: %+v", ok)
	}
	bad := toMCPResult(core.Fail(core.ErrTimeout, "boom", true))
	if !bad.IsError || !strings.Contains(bad.Content[0].Text, "TIMEOUT") {
		t.Fatalf("unexpected error mapping: %+v", bad)
	}
}
```

> 辅助函数 `sessionWithToolViaWS` / `sessionOnlyViaWS` / `waitForTool` 放在 `mcp_test.go` 中，
> **在同一条连接上完成 hello + register**，避免工具注册到另一个页面导致名称带 `@pageN` 后缀：

```go
// sessionWithToolViaWS 建立一条浏览器连接，在本页面注册一个工具，返回所属会话 ID。
func sessionWithToolViaWS(t *testing.T, srv *httptest.Server, clientID, userToken string, tool map[string]any) string {
	t.Helper()
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": clientID, "userToken": userToken,
		"page": map[string]any{"origin": "https://acme.com", "title": "订单"},
	})
	out := readMsg(t, c)
	writeMsg(t, c, map[string]any{"type": "tool.register", "tools": []map[string]any{tool}})
	return out.SessionID
}

// sessionOnlyViaWS 建立一条浏览器连接但不注册工具，返回所属会话 ID。
func sessionOnlyViaWS(t *testing.T, srv *httptest.Server, clientID, userToken string) string {
	t.Helper()
	c := dialWS(t, srv)
	writeMsg(t, c, map[string]any{
		"type": "page.hello", "clientId": clientID, "userToken": userToken,
		"page": map[string]any{"origin": "https://acme.com", "title": "订单"},
	})
	out := readMsg(t, c)
	return out.SessionID
}

// waitForTool 轮询直到链表里出现指定工具。
func waitForTool(t *testing.T, hub *Hub, sessionID, toolName string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sess, ok := hub.Session(sessionID); ok {
			for _, et := range hub.Catalog().Expose(sess) {
				if et.ToolName == toolName {
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("tool %q never appeared in session %s", toolName, sessionID)
}
```

对应地，`TestMCPToolsListIncludesPageTools` 使用 `sessionWithToolViaWS` + `waitForTool`，断言工具名为 `order.submit`（同一页面内唯一，不会带后缀）。

- [ ] **Step 4: 运行测试**

Run: `cd go && go test ./pkg/server/ -v`
Expected: 全部 PASS

- [ ] **Step 5: 提交**

```bash
git add go/pkg/server
git commit -m "feat(server): MCP 桥接（Streamable HTTP + JSON-RPC 2.0）"
```

---

## Task 9: Agent 侧 MCP 客户端

**Files:**
- Create: `go/pkg/agent/mcpclient.go`
- Create: `go/pkg/agent/bridge.go`
- Test: `go/pkg/agent/mcpclient_test.go`

- [ ] **Step 1: 写 `go/pkg/agent/mcpclient.go`**

```go
// Package agent 提供后端 Agent 侧接入 AI-Bridge 的 SDK。
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Tool 是 MCP 侧看到的工具描述。
type Tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Content 是工具调用返回的一个内容块。
type Content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// CallResult 是工具调用结果。
type CallResult struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// Text 把内容块拼接为单个字符串。
func (r CallResult) Text() string {
	parts := make([]string, 0, len(r.Content))
	for _, c := range r.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n")
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Client 是一个最小 MCP 客户端，通过 Streamable HTTP 与 AI-Bridge 通信。
type Client struct {
	BaseURL   string
	SessionID string
	HTTP      *http.Client
	nextID    int
}

// NewClient 创建客户端。
func NewClient(baseURL, sessionID string) *Client {
	return &Client{
		BaseURL:   strings.TrimSuffix(baseURL, "/"),
		SessionID: sessionID,
		HTTP:      &http.Client{Timeout: 0},
	}
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	c.nextID++
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: c.nextID, Method: method, Params: params})
	if err != nil {
		return err
	}
	url := fmt.Sprintf("%s/mcp/%s", c.BaseURL, c.SessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var parsed rpcResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("decode rpc response: %w (body=%s)", err, string(raw))
	}
	if parsed.Error != nil {
		return fmt.Errorf("mcp error %d: %s", parsed.Error.Code, parsed.Error.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(parsed.Result, out)
}

// Initialize 完成 MCP 握手。
func (c *Client) Initialize(ctx context.Context) error {
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	return c.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "ai-bridge-agent", "version": "0.1.0"},
	}, &res)
}

// ListTools 返回当前可用工具。
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var res struct {
		Tools []Tool `json:"tools"`
	}
	if err := c.call(ctx, "tools/list", nil, &res); err != nil {
		return nil, err
	}
	return res.Tools, nil
}

// CallTool 调用一个工具。
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (CallResult, error) {
	var res CallResult
	if args == nil {
		args = map[string]any{}
	}
	if err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
		return res, err
	}
	return res, nil
}
```

- [ ] **Step 2: 写 `go/pkg/agent/bridge.go`**

```go
package agent

import (
	"context"
	"encoding/json"
)

// Bridge 是 Agent 应用接入 AI-Bridge 的入口。
type Bridge struct {
	client *Client
}

// NewBridge 创建 Bridge。
func NewBridge(client *Client) *Bridge {
	return &Bridge{client: client}
}

// Client 暴露底层 MCP 客户端。
func (b *Bridge) Client() *Client { return b.client }

// Tools 返回当前会话可见的工具列表。
func (b *Bridge) Tools(ctx context.Context) ([]Tool, error) {
	return b.client.ListTools(ctx)
}

// CallTool 调用工具并把结果解析为 JSON。
//
// 工具失败时返回 (nil, nil) 且 raw 携带 isError 语义由调用方决定；
// 推荐用法是检查 err == nil && raw.IsError == false。
func (b *Bridge) CallTool(ctx context.Context, name string, args map[string]any) (data any, raw CallResult, err error) {
	res, err := b.client.CallTool(ctx, name, args)
	if err != nil {
		return nil, res, err
	}
	if res.IsError {
		return nil, res, nil
	}
	if len(res.Content) == 0 {
		return nil, res, nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(res.Content[0].Text), &decoded); err != nil {
		return nil, res, nil
	}
	return decoded, res, nil
}
```

- [ ] **Step 3: 写测试 `go/pkg/agent/mcpclient_test.go`**

```go
package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientInitializeAndListTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		switch {
		case strings.Contains(string(body), "initialize"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`))
		case strings.Contains(string(body), "tools/list"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"a.b","description":"d"}]}}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "s1")
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	tools, err := c.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "a.b" {
		t.Fatalf("unexpected tools: %+v", tools)
	}
}

func TestClientSurfacesRPCError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"nope"}}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "s1")
	if err := c.Initialize(context.Background()); err == nil {
		t.Fatal("expected rpc error")
	}
}

func TestCallResultText(t *testing.T) {
	r := CallResult{Content: []Content{{Type: "text", Text: "a"}, {Type: "text", Text: "b"}}}
	if r.Text() != "a\nb" {
		t.Fatalf("unexpected text %q", r.Text())
	}
}
```

- [ ] **Step 4: 运行测试**

Run: `cd go && go test ./pkg/agent/ -v`
Expected: 全部 PASS

- [ ] **Step 5: 提交**

```bash
git add go/pkg/agent
git commit -m "feat(agent): 最小 MCP 客户端与 AgentBridge"
```

---

## Task 10: 服务组装与端到端集成测试

**Files:**
- Create: `go/pkg/server/server.go`
- Create: `go/pkg/server/e2e_test.go`
- Create: `go/cmd/ai-bridge/main.go`

- [ ] **Step 1: 写 `go/pkg/server/server.go`**

```go
// Package server 是 AI-Bridge 的 IO 层：WebSocket 接入、MCP 暴露与会话管理。
package server

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// Config 是 Server 的配置。
type Config struct {
	// ToolTimeout 是页面工具的默认执行超时。
	ToolTimeout time.Duration
}

// Server 组装所有 IO 组件。
type Server struct {
	log      *slog.Logger
	cfg      Config
	registry *core.Registry
	hub      *Hub
	mcp      *MCPHandler
	mux      *http.ServeMux
}

// NewServer 创建 Server。
func NewServer(log *slog.Logger, cfg Config) *Server {
	if cfg.ToolTimeout <= 0 {
		cfg.ToolTimeout = core.DefaultTimeout
	}
	reg := core.NewRegistry()
	hub := NewHub(log, reg, nil)
	mcp := NewMCPHandler(hub)
	mux := http.NewServeMux()
	mux.Handle("/ws", NewWSHandler(log, hub))
	mux.Handle("/mcp/", mcp)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return &Server{
		log:      log,
		cfg:      cfg,
		registry: reg,
		hub:      hub,
		mcp:      mcp,
		mux:      mux,
	}
}

// Registry 暴露工具注册表，供宿主注册服务端工具。
func (s *Server) Registry() *core.Registry { return s.registry }

// Hub 暴露会话中心。
func (s *Server) Hub() *Hub { return s.hub }

// Handler 返回 HTTP 处理器。
func (s *Server) Handler() http.Handler { return s.mux }
```

- [ ] **Step 2: 写 `go/pkg/server/e2e_test.go`**

这是 M1 的验收测试：Agent 经 MCP 调用一个注册在浏览器里的工具，浏览器执行后结果回传给 Agent。

```go
package server

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/agent"
	"github.com/coder/websocket"
)

func TestEndToEndAgentCallsBrowserTool(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1) 浏览器连接，注册一个页面工具
	wsURL := "ws" + ts.URL[4:]
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	browser, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, browser, map[string]any{
		"type": "page.hello", "clientId": "browser-1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com", "title": "订单详情", "route": "/orders/1"},
	})
	ready := readMsg(t, browser)
	if ready.Type != MsgPageReady {
		t.Fatalf("unexpected type %q", ready.Type)
	}

	writeMsg(t, browser, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{"name": "order.submit", "description": "提交订单", "inputSchema": map[string]any{"type": "object"}},
		},
	})
	time.Sleep(50 * time.Millisecond)

	// 2) Agent 侧通过 MCP 发现工具
	cli := agent.NewClient(ts.URL, ready.SessionID)
	if err := cli.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	tools, err := cli.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var toolName string
	for _, tool := range tools {
		if tool.Name == "order.submit" || strings.HasPrefix(tool.Name, "order.submit@") {
			toolName = tool.Name
		}
	}
	if toolName == "" {
		t.Fatalf("order.submit not exposed: %+v", tools)
	}

	// 3) Agent 调用工具 —— 浏览器侧收到 tool.invoke
	type invokeResult struct {
		invokeID string
		name     string
	}
	invokes := make(chan invokeResult, 1)
	invokeErr := make(chan error, 1)
	go func() {
		for {
			out, err := readMsgAsync(ctx, browser)
			if err != nil {
				invokeErr <- err
				return
			}
			if out.Type == MsgToolInvoke {
				invokes <- invokeResult{invokeID: out.InvokeID, name: out.Name}
				return
			}
		}
	}()

	callDone := make(chan agent.CallResult, 1)
	go func() {
		res, err := cli.CallTool(ctx, toolName, map[string]any{"sku": "A-1"})
		if err != nil {
			t.Errorf("call failed: %v", err)
		}
		callDone <- res
	}()

	select {
	case inv := <-invokes:
		if inv.name != "order.submit" {
			t.Fatalf("unexpected invoked tool %q", inv.name)
		}
		// 4) 浏览器执行并回传结果
		writeMsg(t, browser, map[string]any{
			"type": "tool.result",
			"invokeId": inv.invokeID,
			"result": map[string]any{
				"ok":   true,
				"data": map[string]any{"orderId": "ord-42"},
			},
		})
	case <-time.After(5 * time.Second):
		t.Fatal("browser did not receive tool.invoke")
	case err := <-invokeErr:
		t.Fatalf("browser read failed: %v", err)
	}

	select {
	case res := <-callDone:
		if res.IsError {
			t.Fatalf("unexpected error result: %+v", res)
		}
		if !strings.Contains(res.Text(), "ord-42") {
			t.Fatalf("unexpected result text: %q", res.Text())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("agent did not receive tool result")
	}
}

func TestEndToEndToolErrorBecomesIsError(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(log, Config{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	browser, _, err := websocket.Dial(ctx, "ws"+ts.URL[4:], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close(websocket.StatusNormalClosure, "")

	writeMsg(t, browser, map[string]any{
		"type": "page.hello", "clientId": "b1", "userToken": "u1",
		"page": map[string]any{"origin": "https://acme.com"},
	})
	ready := readMsg(t, browser)
	writeMsg(t, browser, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{{"name": "x.y", "description": "d", "inputSchema": map[string]any{"type": "object"}}},
	})
	time.Sleep(50 * time.Millisecond)

	cli := agent.NewClient(ts.URL, ready.SessionID)
	_ = cli.Initialize(ctx)

	go func() {
		for {
			out, err := readMsgAsync(ctx, browser)
			if err != nil {
				return
			}
			if out.Type == MsgToolInvoke {
				writeMsg(t, browser, map[string]any{
					"type":     "tool.result",
					"invokeId": out.InvokeID,
					"result": map[string]any{
						"ok":    false,
						"error": map[string]any{"code": "TOOL_ERROR", "message": "boom", "retriable": false},
					},
				})
				return
			}
		}
	}()

	res, err := cli.CallTool(ctx, "x.y", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatalf("expected isError: %+v", res)
	}
	if !strings.Contains(res.Text(), "TOOL_ERROR") {
		t.Fatalf("unexpected text: %q", res.Text())
	}
}
```

// 注意：测试文件已在上方 import 块中包含 "strings"，无需额外补充。

- [ ] **Step 3: 写 `go/cmd/ai-bridge/main.go`**

```go
// Command ai-bridge 以独立进程形态运行 AI-Bridge 服务端。
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/server"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	addr := os.Getenv("AI_BRIDGE_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	srv := server.NewServer(log, server.Config{})
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Info("ai-bridge listening", "addr", addr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			os.Exit(1)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	log.Info("ai-bridge stopped")
}
```

- [ ] **Step 4: 运行全部测试**

Run: `cd go && go build ./... && go vet ./... && go test ./... -v`
Expected: 全部 PASS

- [ ] **Step 5: 提交**

```bash
git add go
git commit -m "feat(server): 服务组装、CLI 入口与端到端集成测试"
```

---

## Task 11: 浏览器 SDK —— 协议类型、WS 客户端、ToolHost

**Files:**
- Create: `js/pnpm-workspace.yaml`
- Create: `js/packages/core/package.json`
- Create: `js/packages/core/tsconfig.json`
- Create: `js/packages/core/vitest.config.ts`
- Create: `js/packages/core/src/protocol.ts`
- Create: `js/packages/core/src/ws.ts`
- Create: `js/packages/core/src/host.ts`
- Create: `js/packages/core/src/index.ts`
- Test: `js/packages/core/test/ws.test.ts`
- Test: `js/packages/core/test/host.test.ts`

- [ ] **Step 1: 创建 workspace 与包配置**

`js/pnpm-workspace.yaml`：
```yaml
packages:
  - 'packages/*'
```

`js/packages/core/package.json`：
```json
{
  "name": "@ai-bridge/core",
  "version": "0.1.0",
  "private": true,
  "type": "module",
  "main": "./src/index.ts",
  "types": "./src/index.ts",
  "scripts": {
    "test": "vitest run",
    "typecheck": "tsc --noEmit"
  },
  "devDependencies": {
    "typescript": "^5.6.0",
    "vitest": "^2.1.0"
  }
}
```

`js/packages/core/tsconfig.json`：
```json
{
  "compilerOptions": {
    "target": "ES2022",
    "lib": ["ES2022", "DOM"],
    "module": "ESNext",
    "moduleResolution": "Bundler",
    "strict": true,
    "noUncheckedIndexedAccess": true,
    "skipLibCheck": true,
    "types": ["vitest/globals"],
    "noEmit": true
  },
  "include": ["src", "test"]
}
```

`js/packages/core/vitest.config.ts`：
```typescript
import { defineConfig } from 'vitest/config';

export default defineConfig({
  test: {
    globals: true,
    environment: 'node',
    include: ['test/**/*.test.ts'],
  },
});
```

- [ ] **Step 2: 写 `js/packages/core/src/protocol.ts`**

必须与 `protocol/tool.schema.json` 与 `protocol/ws-messages.md` 保持一致。

```typescript
export type Scope = 'server' | 'page';

export interface Annotations {
  readOnlyHint?: boolean;
  destructiveHint?: boolean;
  idempotentHint?: boolean;
}

export interface ToolSpec {
  name: string;
  title?: string;
  description: string;
  scope: Scope;
  inputSchema: Record<string, unknown>;
  annotations?: Annotations;
  timeoutMs?: number;
}

export interface ToolError {
  code: string;
  message: string;
  retriable: boolean;
}

export interface UIPayload {
  kind: 'form' | 'confirm' | 'table' | 'text';
  payload?: unknown;
}

export interface ToolResult {
  ok: boolean;
  data?: unknown;
  error?: ToolError;
  ui?: UIPayload;
}

export interface Credentials {
  type: 'bearer' | 'cookie' | 'header';
  value?: string;
  headers?: Record<string, string>;
}

export interface PageInfo {
  route?: string;
  title?: string;
  url?: string;
  origin?: string;
}

export interface InboundMessage {
  type: string;
  clientId?: string;
  sessionId?: string;
  userToken?: string;
  credentialType?: 'bearer' | 'cookie' | 'header';
  capabilities?: string[];
  page?: PageInfo;
  tools?: Array<Omit<ToolSpec, 'scope'>>;
  names?: string[];
  invokeId?: string;
  result?: ToolResult;
  snapshotRev?: number;
  text?: string;
  turnId?: string;
  ts?: number;
}

export interface OutboundMessage {
  type: string;
  clientId?: string;
  pageId?: string;
  sessionId?: string;
  userId?: string;
  invokeId?: string;
  name?: string;
  args?: unknown;
  credentials?: Credentials;
  timeoutMs?: number;
  names?: string[];
  reason?: string;
  turnId?: string;
  text?: string;
  stopReason?: string;
  message?: string;
  ts?: number;
}

export const MessageType = {
  PageHello: 'page.hello',
  ToolRegister: 'tool.register',
  ToolUnregister: 'tool.unregister',
  ToolResult: 'tool.result',
  SnapshotUpdate: 'snapshot.update',
  ChatMessage: 'chat.message',
  ChatCancel: 'chat.cancel',
  Ping: 'ping',
  PageReady: 'page.ready',
  ToolInvoke: 'tool.invoke',
  ToolRevoke: 'tool.revoke',
  ConversationSwitched: 'conversation.switched',
  SnapshotRequest: 'snapshot.request',
  ChatDelta: 'chat.delta',
  ChatDone: 'chat.done',
  ChatError: 'chat.error',
  Error: 'error',
} as const;
```

- [ ] **Step 3: 写 `js/packages/core/src/ws.ts`**

```typescript
import { InboundMessage, MessageType, OutboundMessage } from './protocol';

export interface WebSocketLike {
  send(data: string): void;
  close(code?: number, reason?: string): void;
  onopen: ((ev: unknown) => void) | null;
  onclose: ((ev: unknown) => void) | null;
  onerror: ((ev: unknown) => void) | null;
  onmessage: ((ev: { data: string }) => void) | null;
}

export type SocketFactory = (url: string) => WebSocketLike;

export interface AiClientOptions {
  url: string;
  clientId: string;
  sessionId?: string;
  userToken?: string;
  credentialType?: 'bearer' | 'cookie' | 'header';
  capabilities?: string[];
  page?: { route?: string; title?: string; url?: string; origin?: string };
  socketFactory?: SocketFactory;
  /** 重连初始退避（毫秒） */
  reconnectBaseMs?: number;
  /** 重连最大退避（毫秒） */
  reconnectMaxMs?: number;
}

export interface AiClientHandlers {
  onReady?: (msg: OutboundMessage) => void;
  onInvoke?: (msg: OutboundMessage) => void | Promise<void>;
  onMessage?: (msg: OutboundMessage) => void;
  onClose?: () => void;
}

const defaultSocketFactory: SocketFactory = (url) => new WebSocket(url) as unknown as WebSocketLike;

/** AiClient 维护到框架的 WebSocket 连接，负责心跳、重连与消息分发。 */
export class AiClient {
  private readonly opts: AiClientOptions;
  private readonly factory: SocketFactory;
  private socket: WebSocketLike | null = null;
  private closed = false;
  private attempt = 0;
  private pingTimer: ReturnType<typeof setInterval> | null = null;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  handlers: AiClientHandlers;

  constructor(options: AiClientOptions, handlers: AiClientHandlers = {}) {
    this.opts = options;
    this.factory = options.socketFactory ?? defaultSocketFactory;
    this.handlers = handlers;
  }

  /** connect 建立连接并发送 page.hello。 */
  connect(): void {
    if (this.closed) return;
    this.socket = this.factory(this.opts.url);
    const socket = this.socket;

    socket.onopen = () => {
      this.attempt = 0;
      this.send({
        type: MessageType.PageHello,
        clientId: this.opts.clientId,
        sessionId: this.opts.sessionId,
        userToken: this.opts.userToken,
        credentialType: this.opts.credentialType,
        capabilities: this.opts.capabilities ?? [],
        page: this.opts.page,
      });
      this.startPing();
    };

    socket.onmessage = (ev) => {
      let msg: OutboundMessage;
      try {
        msg = JSON.parse(ev.data) as OutboundMessage;
      } catch {
        return;
      }
      if (msg.type === MessageType.PageReady) {
        this.handlers.onReady?.(msg);
      } else if (msg.type === MessageType.ToolInvoke) {
        void this.handlers.onInvoke?.(msg);
      }
      this.handlers.onMessage?.(msg);
    };

    socket.onclose = () => {
      this.stopPing();
      this.handlers.onClose?.();
      if (!this.closed) this.scheduleReconnect();
    };

    socket.onerror = () => {
      // onclose 会紧随其后，重连逻辑统一在那里处理
    };
  }

  /** close 主动断开，不再重连。 */
  close(): void {
    this.closed = true;
    this.stopPing();
    if (this.reconnectTimer) clearTimeout(this.reconnectTimer);
    this.socket?.close();
  }

  /** send 发送一条上行消息。 */
  send(msg: InboundMessage): void {
    if (!this.socket) return;
    this.socket.send(JSON.stringify(msg));
  }

  private startPing(): void {
    this.stopPing();
    this.pingTimer = setInterval(() => {
      this.send({ type: MessageType.Ping, ts: Date.now() });
    }, 20_000);
  }

  private stopPing(): void {
    if (this.pingTimer) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
  }

  private scheduleReconnect(): void {
    const base = this.opts.reconnectBaseMs ?? 1000;
    const max = this.opts.reconnectMaxMs ?? 30_000;
    const delay = Math.min(base * 2 ** this.attempt, max);
    this.attempt += 1;
    this.reconnectTimer = setTimeout(() => this.connect(), delay);
  }
}
```

- [ ] **Step 4: 写 `js/packages/core/src/host.ts`**

```typescript
import { InboundMessage, MessageType, OutboundMessage, ToolResult, ToolSpec } from './protocol';
import { AiClient } from './ws';

export type ToolHandler = (args: Record<string, unknown>) => ToolResult | Promise<ToolResult>;

export interface ToolHostOptions {
  client: AiClient;
}

/**
 * ToolHost 在浏览器侧承载页面工具：注册本地处理器，响应框架下发的 tool.invoke。
 */
export class ToolHost {
  private readonly client: AiClient;
  private readonly handlers = new Map<string, ToolHandler>();
  private readonly specs = new Map<string, Omit<ToolSpec, 'scope'>>();

  constructor(options: ToolHostOptions) {
    this.client = options.client;
  }

  /** defineTool 注册一个页面工具。 */
  defineTool(spec: Omit<ToolSpec, 'scope'>, handler: ToolHandler): void {
    this.specs.set(spec.name, spec);
    this.handlers.set(spec.name, handler);
  }

  /** removeTool 移除一个页面工具。 */
  removeTool(name: string): void {
    this.specs.delete(name);
    this.handlers.delete(name);
  }

  /** registeredToolNames 返回已注册的工具名。 */
  registeredToolNames(): string[] {
    return [...this.handlers.keys()];
  }

  /** start 开始响应框架下发的工具调用。 */
  start(): void {
    this.client.onInvoke = (msg) => this.handleInvoke(msg);
  }

  /** syncTools 把当前注册的工具同步给框架。 */
  syncTools(): void {
    const tools = [...this.specs.values()];
    this.client.send({ type: MessageType.ToolRegister, tools });
  }

  private async handleInvoke(msg: OutboundMessage): Promise<void> {
    const invokeId = msg.invokeId;
    if (!invokeId) return;
    const name = msg.name ?? '';
    const handler = this.handlers.get(name);
    if (!handler) {
      this.reply(invokeId, {
        ok: false,
        error: { code: 'INVALID_TOOL', message: `no handler for tool ${name}`, retriable: false },
      });
      return;
    }
    try {
      const args = (msg.args ?? {}) as Record<string, unknown>;
      const result = await handler(args);
      this.reply(invokeId, result);
    } catch (err) {
      this.reply(invokeId, {
        ok: false,
        error: {
          code: 'TOOL_ERROR',
          message: err instanceof Error ? err.message : String(err),
          retriable: false,
        },
      });
    }
  }

  private reply(invokeId: string, result: ToolResult): void {
    const msg: InboundMessage = { type: MessageType.ToolResult, invokeId, result };
    this.client.send(msg);
  }
}
```

- [ ] **Step 5: 写 `js/packages/core/src/index.ts`**

```typescript
export * from './protocol';
export * from './ws';
export * from './host';
```

- [ ] **Step 6: 写测试 `js/packages/core/test/ws.test.ts`**

```typescript
import { describe, expect, it, vi } from 'vitest';
import { AiClient, WebSocketLike } from '../src/ws';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  closed = false;

  send(data: string): void {
    this.sent.push(data);
  }
  close(): void {
    this.closed = true;
  }
  open(): void {
    this.onopen?.({});
  }
  emit(msg: unknown): void {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
  drop(): void {
    this.onclose?.({});
  }
}

describe('AiClient', () => {
  it('sends page.hello on open', () => {
    const socket = new FakeSocket();
    const client = new AiClient(
      { url: 'ws://x/ws', clientId: 'c1', userToken: 'u1', socketFactory: () => socket },
      {},
    );
    client.connect();
    socket.open();

    const hello = JSON.parse(socket.sent[0]!);
    expect(hello.type).toBe('page.hello');
    expect(hello.clientId).toBe('c1');
    expect(hello.userToken).toBe('u1');
  });

  it('dispatches page.ready to onReady', () => {
    const socket = new FakeSocket();
    const onReady = vi.fn();
    const client = new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket }, { onReady });
    client.connect();
    socket.open();
    socket.emit({ type: 'page.ready', pageId: 'p1', sessionId: 's1' });

    expect(onReady).toHaveBeenCalledTimes(1);
    expect(onReady.mock.calls[0]![0]).toMatchObject({ pageId: 'p1', sessionId: 's1' });
  });

  it('dispatches tool.invoke to onInvoke', () => {
    const socket = new FakeSocket();
    const onInvoke = vi.fn();
    const client = new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket }, { onInvoke });
    client.connect();
    socket.open();
    socket.emit({ type: 'tool.invoke', invokeId: 'i1', name: 'x.y' });

    expect(onInvoke).toHaveBeenCalledTimes(1);
  });

  it('reconnects after unexpected close', async () => {
    vi.useFakeTimers();
    const sockets: FakeSocket[] = [];
    const client = new AiClient(
      {
        url: 'ws://x/ws',
        clientId: 'c1',
        socketFactory: () => {
          const s = new FakeSocket();
          sockets.push(s);
          return s;
        },
      },
      {},
    );
    client.connect();
    sockets[0]!.open();
    sockets[0]!.drop();

    await vi.advanceTimersByTimeAsync(1000);
    expect(sockets.length).toBe(2);
    vi.useRealTimers();
  });
});
```

- [ ] **Step 7: 写测试 `js/packages/core/test/host.test.ts`**

```typescript
import { describe, expect, it } from 'vitest';
import { ToolHost } from '../src/host';
import { AiClient, WebSocketLike } from '../src/ws';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  send(data: string): void {
    this.sent.push(data);
  }
  close(): void {}
  emit(msg: unknown): void {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
  lastJson(): any {
    return JSON.parse(this.sent[this.sent.length - 1]!);
  }
}

function setup() {
  const socket = new FakeSocket();
  const client = new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket });
  const host = new ToolHost({ client });
  host.start();
  return { socket, host };
}

describe('ToolHost', () => {
  it('executes a registered tool and replies', async () => {
    const { socket, host } = setup();
    host.defineTool({ name: 'x.y', description: 'd', inputSchema: { type: 'object' } }, async (args) => ({
      ok: true,
      data: { echoed: args },
    }));
    host.syncTools();

    const register = socket.lastJson();
    expect(register.type).toBe('tool.register');
    expect(register.tools[0].name).toBe('x.y');

    socket.emit({ type: 'tool.invoke', invokeId: 'i1', name: 'x.y', args: { a: 1 } });
    await new Promise((r) => setTimeout(r, 0));

    const reply = socket.lastJson();
    expect(reply.type).toBe('tool.result');
    expect(reply.invokeId).toBe('i1');
    expect(reply.result.ok).toBe(true);
    expect(reply.result.data).toEqual({ echoed: { a: 1 } });
  });

  it('replies INVALID_TOOL for unknown handler', async () => {
    const { socket } = setup();
    socket.emit({ type: 'tool.invoke', invokeId: 'i2', name: 'missing' });
    await new Promise((r) => setTimeout(r, 0));

    const reply = socket.lastJson();
    expect(reply.result.ok).toBe(false);
    expect(reply.result.error.code).toBe('INVALID_TOOL');
  });

  it('replies TOOL_ERROR when handler throws', async () => {
    const { socket, host } = setup();
    host.defineTool({ name: 'boom', description: 'd', inputSchema: { type: 'object' } }, async () => {
      throw new Error('kaboom');
    });
    socket.emit({ type: 'tool.invoke', invokeId: 'i3', name: 'boom' });
    await new Promise((r) => setTimeout(r, 0));

    const reply = socket.lastJson();
    expect(reply.result.ok).toBe(false);
    expect(reply.result.error.code).toBe('TOOL_ERROR');
    expect(reply.result.error.message).toBe('kaboom');
  });
});
```

- [ ] **Step 8: 安装依赖并运行测试**

```bash
cd js && pnpm install
cd packages/core && pnpm test
```

Expected: vitest 全部 PASS

- [ ] **Step 9: 类型检查**

Run: `cd js/packages/core && pnpm typecheck`
Expected: 无输出，退出码 0

- [ ] **Step 10: 提交**

```bash
git add js
git commit -m "feat(js): 浏览器 SDK —— 协议类型、WS 客户端、ToolHost"
```

---

## Task 12: 可运行示例与根 README

**Files:**
- Create: `go/examples/fake-agent/main.go`
- Create: `README.md`

- [ ] **Step 1: 写 `go/examples/fake-agent/main.go`**

这是一个离线可跑的示例：启动 AI-Bridge 服务、模拟一个浏览器页面注册工具，再用一个"脚本化的假 Agent"经 MCP 调用它。

```go
// Command fake-agent 演示一个最小 Agent 接入 AI-Bridge 的完整链路。
//
// 运行：
//	go run ./examples/fake-agent
//
// 输出应包含：
//	[browser] ready: pageId=p1 sessionId=<随机>
//	[agent] tools: [list_pages order.submit]
//	[browser] invoked order.submit
//	[agent] result: {"orderId":"ord-42"}
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aibridge/ai-bridge/go/pkg/agent"
	"github.com/aibridge/ai-bridge/go/pkg/server"
	"github.com/coder/websocket"
)

func main() {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := server.NewServer(log, server.Config{})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	httpSrv := &http.Server{Handler: srv.Handler()}
	go func() { _ = httpSrv.Serve(ln) }()
	defer httpSrv.Close()
	baseURL := "http://" + ln.Addr().String()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1) 模拟浏览器：连接、注册页面工具
	browser, _, err := websocket.Dial(ctx, "ws"+ln.Addr().String()+"/ws", nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dial:", err)
		os.Exit(1)
	}
	defer browser.Close(websocket.StatusNormalClosure, "")

	writeJSON(ctx, browser, map[string]any{
		"type": "page.hello", "clientId": "demo", "userToken": "demo-user",
		"page": map[string]any{"origin": "https://demo.acme.com", "title": "订单详情", "route": "/orders/1"},
	})

	ready := readJSON(ctx, browser)
	sessionID, _ := ready["sessionId"].(string)
	fmt.Printf("[browser] ready: pageId=%v sessionId=%v\n", ready["pageId"], sessionID)

	writeJSON(ctx, browser, map[string]any{
		"type": "tool.register",
		"tools": []map[string]any{
			{
				"name":        "order.submit",
				"description": "提交订单。仅当用户明确要求下单时调用。",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"sku": map[string]any{"type": "string"}},
					"required":   []string{"sku"},
				},
			},
		},
	})
	time.Sleep(50 * time.Millisecond)

	// 2) 模拟 Agent：经 MCP 发现工具
	cli := agent.NewClient(baseURL, sessionID)
	if err := cli.Initialize(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "initialize:", err)
		os.Exit(1)
	}
	tools, err := cli.ListTools(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "list tools:", err)
		os.Exit(1)
	}
	names := []string{}
	target := ""
	for _, t := range tools {
		names = append(names, t.Name)
		if t.Name == "order.submit" || strings.HasPrefix(t.Name, "order.submit@") {
			target = t.Name
		}
	}
	fmt.Printf("[agent] tools: %v\n", names)
	if target == "" {
		fmt.Fprintln(os.Stderr, "order.submit not exposed")
		os.Exit(1)
	}

	// 3) Agent 调用工具；浏览器侧收到调用后执行并回传
	go func() {
		for {
			msg, err := readJSONErr(ctx, browser)
			if err != nil {
				return
			}
			if msg["type"] != "tool.invoke" {
				continue
			}
			name, _ := msg["name"].(string)
			fmt.Printf("[browser] invoked %s\n", name)
			writeJSON(ctx, browser, map[string]any{
				"type":     "tool.result",
				"invokeId": msg["invokeId"],
				"result": map[string]any{
					"ok":   true,
					"data": map[string]any{"orderId": "ord-42"},
				},
			})
		}
	}()

	res, err := cli.CallTool(ctx, target, map[string]any{"sku": "A-1"})
	if err != nil {
		fmt.Fprintln(os.Stderr, "call:", err)
		os.Exit(1)
	}
	fmt.Printf("[agent] result: %s\n", res.Text())
}

func writeJSON(ctx context.Context, c *websocket.Conn, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	if err := c.Write(ctx, websocket.MessageText, raw); err != nil {
		panic(err)
	}
}

func readJSON(ctx context.Context, c *websocket.Conn) map[string]any {
	out, err := readJSONErr(ctx, c)
	if err != nil {
		panic(err)
	}
	return out
}

func readJSONErr(ctx context.Context, c *websocket.Conn) (map[string]any, error) {
	_, raw, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}
```

- [ ] **Step 2: 运行示例**

Run: `cd go && go run ./examples/fake-agent`

Expected 输出：
```
[browser] ready: pageId=p1 sessionId=<随机>
[agent] tools: [list_pages order.submit]
[browser] invoked order.submit
[agent] result: {"orderId":"ord-42"}
```

- [ ] **Step 3: 写根 `README.md`**

````markdown
# AI-Bridge

通用中间层框架：让已有系统的 UI 能力对后端 Agent 可感知、可调用。

- 后端 Agent 通过 **MCP**（Streamable HTTP / JSON-RPC 2.0）发现并调用工具
- 浏览器通过 **WebSocket** 连接框架，注册"页面工具"并接收调用
- 服务端工具与页面工具对模型**完全同构**，Agent 无需感知差异
- 页面工具由浏览器执行，凭证随调用透传 —— AI 能做的 = 用户本来就能做的

## 仓库结构

    go/            Go 服务端与 Agent SDK
      pkg/core/    纯逻辑核心（零依赖、零 IO）
      pkg/server/  WebSocket + MCP + 会话管理
      pkg/agent/   Agent 侧 MCP 客户端
    js/            浏览器 SDK（TypeScript）
    protocol/      跨语言契约（JSON Schema + WS 消息表）
    docs/          设计文档与实现计划

## 当前进度

M1 内核：工具抽象、页面工具注册、MCP 调用下发与结果回流、端到端跑通。

尚未实现：DOM 挂载（老项目）、对话回路、多页面会话跟随、外链嵌入。

## 快速运行

```bash
cd go && go run ./examples/fake-agent
```

## 设计文档

- [设计文档](docs/superpowers/specs/2026-11-26-ai-bridge-design.md)
- [M1 实现计划](docs/superpowers/plans/2026-11-26-ai-bridge-m1-core.md)
````

- [ ] **Step 4: 全量验证**

Run: `cd go && go build ./... && go vet ./... && go test ./... && cd ../js && pnpm -r test`
Expected: 全部通过

- [ ] **Step 5: 提交**

```bash
git add -A
git commit -m "feat: 可运行示例与项目 README"
```

---

## 完成标准

M1 完成需同时满足：

1. `cd go && go test ./...` 全绿，且 `pkg/core` 覆盖率 ≥ 85%
2. `cd js && pnpm -r test` 全绿
3. `cd go && go run ./examples/fake-agent` 输出符合预期
4. `cd go && go vet ./...` 无告警
5. 上述 12 个任务的提交均在 git 历史中，且每个提交只做一件事

---

## 后续计划（不在本计划内）

- **M2**：DOM 挂载（老项目接入）—— `js/packages/dom`、快照与 handle、原子原语
- **M3**：对话回路 —— Chat Relay、框架持有会话历史、多页面会话跟随、`conversation.new`
- **M4**：外链嵌入 —— `embed.js`、浮层 UI、iframe 降级、凭证与跨域配置指南
- **M5**：生态 —— 形态 A 的 React 组件、三份接入指南、跨语言参考实现
