# AI-Bridge M6：Sidecar 与外部 Agent 接入 设计文档

> 状态：设计已评审通过，待实现
> 日期：2026-11-27
> 前置：M1–M5 已完成

---

## 1. 背景与目标

### 1.1 问题

M1–M5 让**框架自身**成为一个完整的 MCP Server + 对话回路。但 `ChatHandler` 需要宿主自己实现 —— 而实际要接的 agent 是**外部的、独立的进程**：

| agent | 形态 | 调用方式 |
|---|---|---|
| `pi`（pi-coding-agent） | CLI | `pi --print --mode json "<prompt>"` → JSONL |
| `codex` | CLI | `codex exec --json "<prompt>"` → JSONL |
| 未来可能有更多 | 未知 | 未知 |

这些进程的共同特征：

- **非常驻**：根据用户提问动态拉起，用完即弃
- **有自己的会话状态**：`pi --continue` / `codex exec resume <id>`
- **自己实现 MCP Client**（两者都支持 stdio 与 streamable HTTP）

因此需要一个**进程管理器**来负责它们的生命周期，这就是 sidecar。

### 1.2 目标

**sidecar 是一个常驻的 Go 服务，负责按需拉起外部 agent 进程、把框架的对话回合翻译成 agent 的一次调用、把 agent 的输出流转回框架。**

要做到：

1. **两层接口分离**：调用面（HTTP+SSE）与管理面（gRPC）职责清晰
2. **engine 可扩展**：加新 agent 优先改配置，无需重新编译
3. **会话可恢复**：agent 会话 id 由框架持久化，sidecar 重启不丢
4. **进程可控**：并发上限、超时、取消、泄漏防护

### 1.3 非目标

- ❌ sidecar 不做 agent 的内部逻辑（不跑 LLM loop、不解析业务）
- ❌ sidecar 不替代框架的会话管理（历史仍在框架）
- ❌ 不为每个 agent 写适配 SDK（只用进程 + JSONL 这一种通用形态）
- ❌ 不做 agent 之间的编排（多 agent 协同属未来方向）

---

## 2. 关键设计决议

| # | 问题 | 决议 | 理由 |
|---|---|---|---|
| 1 | gRPC 的作用 | **仅管理面**（进程可见/可控/可配） | 调用面已有 HTTP+SSE 且验证过，不必推翻 |
| 2 | 调用面协议 | **HTTP + SSE**（沿用 `RemoteChatURL`） | 框架零改动；Python 参考实现可直接复用 |
| 3 | MCP 端点怎么给 agent | **sidecar 内置 stdio MCP 代理** | agent 只连 stdio，sidecar 转发到框架 HTTP；可缓存、可过滤 |
| 4 | engine 扩展方式 | **配置驱动 + Go 接口兜底** | 多数 agent 改 YAML 即可；奇特格式才写代码 |
| 5 | 会话映射存哪 | **框架侧**（`ConversationSession.AgentBinding`） | 属于会话真相；sidecar 重启不丢 |
| 6 | agent 会话 id | **直接用框架的 `Turn.SessionID`**（实测 `pi --session-id` 支持） | 零映射、零状态、无需降级逻辑 |
| 7 | sidecar 语言 | **Go** | 与框架同栈；进程管理是 Go 强项 |

---

## 3. 总体架构

```
┌──────────────────────────────────────────────────────────────────┐
│ 浏览器                                                            │
└───────────────┬──────────────────────────────────────────────────┘
                │ WebSocket
                ▼
┌──────────────────────────────────────────────────────────────────┐
│ ai-bridge 框架 (Go)                                              │
│  ┌────────────────────┐  ┌────────────────────┐                 │
│  │ 调用面（已有）      │  │ 管理面（新增）      │                 │
│  │ HTTP + SSE         │  │ gRPC Client        │                 │
│  │ POST /chat/turn    │  │ AgentManager       │                 │
│  └─────────┬──────────┘  └─────────┬──────────┘                 │
│            │ RemoteChatURL          │                            │
└────────────┼────────────────────────┼────────────────────────────┘
             │                        │
             ▼                        ▼
┌──────────────────────────────────────────────────────────────────┐
│ sidecar (Go)                                                     │
│                                                                  │
│  ┌─────────────────┐   ┌──────────────────────────────────────┐  │
│  │ Call Server     │   │ Management Server (gRPC)             │  │
│  │ :9100/chat/turn │   │ :9101  ListEngines/Health/Runs/Kill  │  │
│  └────────┬────────┘   └──────────────────────────────────────┘  │
│           │                                                      │
│  ┌────────▼─────────┐  ┌──────────────────────────────────────┐  │
│  │ RunManager       │  │ MCP Proxy (stdio ⇄ HTTP)             │  │
│  │ 并发/超时/回收    │  │ 每个 run 一个实例                     │  │
│  └────────┬─────────┘  └──────────────────────────────────────┘  │
│           │ spawn                                                │
└───────────┼──────────────────────────────────────────────────────┘
            ▼
┌───────────────────────────┐        ┌───────────────────────────┐
│ pi 进程（临时）            │        │ codex 进程（临时）         │
│ pi --print --mode json    │        │ codex exec --json         │
└───────────┬───────────────┘        └───────────┬───────────────┘
            │ stdio MCP                          │ stdio MCP
            └──────────────┬─────────────────────┘
                           ▼
                  （回到 sidecar 的 MCP Proxy）
                           │ HTTP MCP
                           ▼
                  ai-bridge /mcp/{sessionId}
```

**一次问答的完整时序**：

```
1. 浏览器 → 框架:  chat.message
2. 框架 → 会话:    取 AgentBinding（可能为空）
3. 框架 → sidecar: POST /chat/turn  { Turn }
4. sidecar:        检查并发 → 建 Run → spawn agent 进程
5. sidecar:        起 MCP Proxy（stdio），把 stdio MCP 配置传给 agent
6. agent:          MCP initialize → tools/list（经 proxy 转发到框架）
7. agent:          调工具 → proxy → 框架 /mcp/{sid} → 页面执行 → 回传
8. agent:          输出 JSONL 到 stdout
9. sidecar:        解析 JSONL → ChatEvent 流
10. sidecar → 框架: SSE: delta... / binding{engine,agentSession} / done
11. 框架:          记录 AgentBinding → 转发 delta 给浏览器
12. sidecar:       进程退出 → 回收
```

---

## 4. 调用面（HTTP + SSE）

**完全沿用框架现有实现**，不需要新协议：

```
POST {sidecar}/chat/turn
Content-Type: application/json
Body: {core.Turn 的 JSON（Go 字段名：SessionID / SiteID / UserID / Text / History / Tools / Pages）}

Response 200, Content-Type: text/event-stream
data: {"type":"delta","text":"..."}
data: {"type":"binding","engine":"codex","agentSession":"uuid"}   ← 内部事件，框架消费
data: {"type":"done","stopReason":"end_turn"}
```

### 4.1 `binding` 事件的语义

`binding` 是**框架与 sidecar 之间的内部事件**：

- sidecar 在拿到 agent 的 session id 后立即发出（通常在首个 delta 之前）
- 框架收到后写入 `ConversationSession.AgentBinding`，**不转发给浏览器**
- 下一回合，框架把 `AgentBinding` 放进 `Turn` 带给 sidecar

`core.ChatEvent` 需要扩展：

```go
type ChatEvent struct {
    Type       ChatEventType
    Text       string
    StopReason StopReason
    Message    string
    // Binding 非空时表示 agent 会话绑定发生变化（仅框架内部消费）。
    Binding *AgentBinding
}

type AgentBinding struct {
    Engine       string    `json:"engine"`
    AgentSession string    `json:"agentSession"`
    BoundAt      time.Time `json:"boundAt"`
}
```

`Turn` 也要带：

```go
type Turn struct {
    ...
    // AgentBinding 为上回合 sidecar 回传的绑定，sidecar 据此决定 resume。
    AgentBinding *AgentBinding
}
```

### 4.2 取消

框架取消时关闭 HTTP 请求（`ctx.Done()`）。sidecar 检测到客户端断开后：

1. 向 agent 进程发 `SIGTERM`
2. 等待 `gracePeriod`（默认 2s）
3. 未退出则 `SIGKILL`

---

## 5. 管理面（gRPC）

### 5.1 proto 定义

```protobuf
syntax = "proto3";
package aibridge.sidecar.v1;

service AgentManager {
  // 列出 sidecar 支持的 engine 及其状态
  rpc ListEngines(ListEnginesRequest) returns (ListEnginesResponse);

  // 健康检查（含当前负载）
  rpc Health(HealthRequest) returns (HealthResponse);

  // 列出进行中的 run
  rpc ListRuns(ListRunsRequest) returns (ListRunsResponse);

  // 强制终止某个 run
  rpc KillRun(KillRunRequest) returns (KillRunResponse);

  // 运行时更新配置（并发上限、超时等）
  rpc UpdateConfig(UpdateConfigRequest) returns (UpdateConfigResponse);

  // 拉取某个 run 的诊断日志（stderr）
  rpc StreamLogs(StreamLogsRequest) returns (stream LogLine);
}

message EngineInfo {
  string name = 1;            // "pi" | "codex"
  bool available = 2;         // 二进制是否可执行
  string version = 3;
  int32 active_runs = 4;
  int32 max_concurrent = 5;
}

message ListEnginesRequest {}
message ListEnginesResponse { repeated EngineInfo engines = 1; }

message HealthRequest {}
message HealthResponse {
  bool healthy = 1;
  string version = 2;
  int32 active_runs = 3;
  int32 total_runs = 4;
  int64 uptime_seconds = 5;
}

message RunInfo {
  string run_id = 1;
  string session_id = 2;
  string engine = 3;
  string user_id = 4;
  int64 started_at_unix = 5;
  int32 pid = 6;
  string state = 7;           // spawning | running | stopping
}

message ListRunsRequest {}
message ListRunsResponse { repeated RunInfo runs = 1; }

message KillRunRequest { string run_id = 1; }
message KillRunResponse { bool killed = 1; string message = 2; }

message UpdateConfigRequest {
  optional int32 max_concurrent_total = 1;
  optional int32 max_concurrent_per_engine = 2;
  optional int32 turn_timeout_seconds = 3;
  optional int32 idle_ttl_seconds = 4;
}
message UpdateConfigResponse { bool applied = 1; }

message StreamLogsRequest { string run_id = 1; }
message LogLine { int64 at_unix_ms = 1; string stream = 2; string line = 3; }
```

### 5.2 鉴权

管理面**必须鉴权**（它能杀进程）：

- 共享密钥：`Authorization: Bearer <token>`，来自 `SIDECAR_ADMIN_TOKEN`
- 或 mTLS（生产推荐）
- 默认监听 `127.0.0.1`（不对外暴露）

---

## 6. Engine 抽象与扩展

### 6.1 Go 接口

```go
package engine

type MCPMode string

const (
    // MCPStdio：agent 通过 stdio 连 sidecar 的 MCP 代理（推荐）
    MCPStdio MCPMode = "stdio"
    // MCPHTTP：agent 直连框架 HTTP MCP（需 agent 支持动态配置）
    MCPHTTP MCPMode = "http"
)

// TurnInput 是构造一次 agent 调用所需的输入。
type TurnInput struct {
    Prompt       string   // 单轮模式下的完整 prompt（含历史重放）
    WorkDir      string   // agent 的工作目录（临时目录）
    MCPServerCmd []string // stdio 模式下：启动 MCP 代理的命令
    Env          map[string]string
}

// Engine 描述一种 agent 的调用方式。
type Engine interface {
    Name() string

    // Available 检查二进制是否存在、版本是否可读。
    Available(ctx context.Context) (version string, err error)

    // Build 构造 argv。binding 非空时表示续会话。
    Build(in TurnInput, binding *core.AgentBinding) (argv []string, env []string, err error)

    // SetupWorkDir 在 workdir 准备 agent 需要的配置文件
    //（如 pi 的 .pi/mcp.json、codex 的 config.toml）。
    SetupWorkDir(workdir string, in TurnInput) error

    // Parser 返回该 engine 的事件解析器。
    Parser() Parser
}
```

```go
// Parser 把 agent 的一行 stdout 解析为 0..N 个 ChatEvent。
type Parser interface {
    // Parse 解析一行。返回 nil 表示该行不是事件（如日志）。
    Parse(line []byte) ([]core.ChatEvent, error)

    // SessionID 从事件中提取 agent 会话 id（用于续会话）。
    // 返回空字符串表示该行不含 session id。
    SessionID(line []byte) string
}
```

### 6.2 配置驱动

`sidecar.yaml`：

```yaml
server:
  call_addr: ":9100"          # HTTP+SSE 调用面
  admin_addr: "127.0.0.1:9101" # gRPC 管理面
  admin_token_env: SIDECAR_ADMIN_TOKEN

limits:
  max_concurrent_total: 20
  max_concurrent_per_engine: 10
  turn_timeout_seconds: 300
  idle_ttl_seconds: 3600      # binding 过期（框架侧用）
  kill_grace_ms: 2000

engines:
  pi:
    command: pi
    # 新会话
    args: ["--print", "--mode", "json", "{{prompt}}"]
    # 续会话（binding.agentSession 非空时使用）
    resume_args: ["--print", "--mode", "json", "--continue", "{{prompt}}"]
    mcp:
      mode: stdio
      # 写进 workdir/.pi/mcp.json
    parser: pi
    workdir: tmp               # tmp | 指定绝对路径

  codex:
    command: codex
    # --dangerously-bypass-approvals-and-sandbox 是必须的：
    # 实测不加此参数时，任何 MCP 工具调用都会返回
    #   "MCP tool call requires approval, but approval policy is never"
    # 工具永远不可用。安全性由外层容器/沙箱保证（sidecar 运行在被隔离的 Pod 中）。
    args: ["exec", "--json", "--skip-git-repo-check",
           "--dangerously-bypass-approvals-and-sandbox", "{{prompt}}"]
    resume_args: ["exec", "resume", "{{session_id}}", "--json",
                  "--dangerously-bypass-approvals-and-sandbox", "{{prompt}}"]
    mcp:
      mode: stdio
    parser: codex

  # 加新 agent：如果事件格式能归入内置 parser，只加这段配置
  my-agent:
    command: /usr/local/bin/my-agent
    args: ["--json", "{{prompt}}"]
    parser: openai_jsonl
```

### 6.3 内置 Parser

| parser | 适用 | 说明 |
|---|---|---|
| `pi` | pi 的 `--mode json` | 首条是 session header，其后为 session events |
| `codex` | codex 的 `exec --json` | JSONL 事件（`item.completed` 等） |
| `openai_jsonl` | 通用 | 兼容 OpenAI streaming chunk 形状 |
| `raw_text` | 兜底 | 每行原文作为 delta |

**扩展成本**：
- 格式能归入内置 parser → **改 YAML**
- 否则 → 实现 `Parser`（约 30 行）+ 在 `registry.go` 注册

### 6.4 静态注册 vs 动态

sidecar 启动时：

```go
reg := engine.NewRegistry()
reg.RegisterBuiltin()        // pi / codex 的 Go 实现
if err := reg.LoadConfig(cfg); err != nil { ... }  // 从 YAML 追加
```

**没有运行期热加载**（第一版）。理由：热加载 engine 意味着运行期改二进制路径，风险大于收益；重启 sidecar 是秒级操作。

---

## 7. MCP 代理

### 7.1 为什么需要

agent 进程需要一个「能拿到当前会话工具的 MCP Server」。两条路：

- **直连**：`agent` → `http://framework/mcp/{sid}`。要求 agent 支持按会话动态配 URL，且 sidecar 失去缓存/过滤能力。
- **代理**：`agent` → stdio → `sidecar` → HTTP → `framework`。通用、可缓存、可过滤。

选**代理**。

### 7.2 形态

sidecar 提供一个内置子命令：

```bash
sidecar mcp-proxy --session <sid> --upstream http://framework/mcp/<sid>
```

它在 stdio 上实现 MCP Server 协议（`initialize` / `tools/list` / `tools/call`），把每个请求转发成 HTTP POST 到 upstream。

```
agent 进程
   ↕ stdio (JSON-RPC)
sidecar mcp-proxy
   ↕ HTTP (JSON-RPC)
框架 /mcp/{sid}
```

**实现要点**：
- 透明转发，不做语义解释（`tools/list` 与 `tools/call` 原样转发）
- 可选：缓存 `tools/list` 结果（同一 run 内工具表不会变）
- 可选：过滤掉不允许该 agent 用的工具（第一版不做）
- 记录每次 `tools/call` 耗时（供管理面观察）

### 7.3 各 engine 的 MCP 配置（实测修正）

**实测结论（2026-11-27）**：不能写项目级 `.pi/mcp.json`。

```
Warning: .pi/mcp.json is ignored because the project is not trusted.
```

项目配置需要 **project trust**，sidecar 无法在非交互模式下提供。必须用
`PI_CODING_AGENT_DIR` 指向一个**每 run 隔离的 user-level agent 目录**。

#### pi 的正确配置方式

```go
// sidecar 为每个会话准备隔离的 agent 目录
agentDir := filepath.Join(workRoot, sessionID, "agent")
os.MkdirAll(agentDir, 0o700)

// 1) 从模板复制凭证与模型配置（缺一不可，否则模型不可用）
for _, f := range []string{"auth.json", "models.json", "models.yaml", "models-store.json", "settings.json"} {
    copyIfExists(filepath.Join(templateAgentDir, f), filepath.Join(agentDir, f))
}

// 2) 写入 mcp.json —— exposure 必须是 direct
writeJSON(filepath.Join(agentDir, "mcp.json"), map[string]any{
    "mcpServers": map[string]any{
        "aibridge": map[string]any{
            "command":     sidecarBinary,
            "args":        []string{"mcp-proxy", "--session", sessionID, "--upstream", upstreamURL},
            "exposure":    "direct",   // ← 默认是 codemode，模型看不到工具
            "description": "AI-Bridge page tools",
        },
    },
})

// 3) 通过环境变量传入
env["PI_CODING_AGENT_DIR"] = agentDir
```

#### 两个必须避开的坑

**坑 1：`exposure` 默认是 `codemode`**

| exposure | 模型能否直接调用 |
|---|---|
| `codemode`（默认） | ❌ 只能通过 codemode 脚本，不在 function 列表里 |
| `deferred` | ❌ 需先 `tool_search` |
| **`direct`** | ✅ 像内置工具一样声明给模型 |
| `hidden` | ❌ |

**坑 2：不能用 `--tools` 参数限定工具集**

```
pi --tools read,bash ...   # ❌ 会把 MCP 工具排除在外
```

实测：加了 `--tools` 后，模型的原话是
"There's an MCP server configured, but the MCP tool isn't in my available tool list.
My function list only includes read and bash."

#### 实测验证的调用链

```
模型调用 → toolName: "mcp__aibridge__greet"
         → content: [{"type":"text","text":"HELLO-TOOL-RESULT:{\"name\":\"World\"}"}]
         → isError: false, durationMs: 4
```

工具名格式为 `mcp__<server>__<tool>`，`<server>` 名只允许字母/数字/`_`/`-`。

#### codex 的配置方式

`CODEX_HOME` 指向隔离目录，写 `config.toml`：

```toml
[mcp_servers.aibridge]
command = "<sidecar>"
args = ["mcp-proxy", "--session", "<sid>", "--upstream", "<url>"]
```

**未实测**（M6.3 实现时验证）。codex 的默认审批策略是 `never`，
需配合 `--dangerously-bypass-approvals-and-sandbox`（见 §6.2）。

---

## 8. 会话绑定

### 8.1 核心决议：agent 会话 id 就是框架的 SessionID

**实测确认（2026-11-27）**：`pi --session-id <id>` 是"存在则恢复、不存在则创建"，
且接受任意合法字符（含框架的 32 位 hex）。

因此 **sidecar 直接把框架的 `Turn.SessionID` 传给 agent**：

```yaml
engines:
  pi:
    command: pi
    args: ["--print", "--mode", "json",
           "--session-id", "{{session_id}}",
           "--session-dir", "/var/lib/sidecar/pi",
           "{{prompt}}"]
```

`{{session_id}}` 在**首轮与后续轮都是 `Turn.SessionID`** —— 无需 sidecar 生成、
无需回传 id、无需映射表。

### 8.2 这带来的简化

| 原设计 | 实测后 |
|---|---|
| sidecar 回传 `binding{engine, agentSession}` | ❌ 不需要 —— id 是确定性的 |
| 框架持久化 `AgentBinding` | 仍保留，但**仅用于跨 engine 场景** |
| resume 失败降级（首 3s 判错重试） | ❌ 不需要 —— `--session-id` 不存在则自动创建 |
| sidecar 维护 sessionId 映射 | ❌ 不需要 —— sidecar 完全无状态 |

**框架侧的 `AgentBinding` 降级为可选元数据**：记录"这个会话上次用的哪个 engine"，
用于多 engine 场景下保持一致（同一会话不应中途换 agent，否则历史对不上）。

### 8.3 workdir 必须按会话隔离

实测发现：**pi 的会话查找依赖 cwd**。

```
同 cwd + 同 session-dir + 同 id  → ✅ 恢复成功
不同 cwd + 同 session-dir + 同 id → ❌ 历史丢失
```

因此 sidecar 必须为每个会话固定 workdir：

```go
workDir := filepath.Join(cfg.WorkRoot, sessionID)
```

首次使用时创建，后续沿用。**不要在 run 结束时删除**（否则历史丢失）。

清理策略：`workRoot` 下超过 N 天未访问的目录由宿主/运维清理（与 agent 的
session 文件生命周期一致，见 §10）。

### 8.4 pi 会话文件位置

`--session-dir` 指定目录后，文件名为 `{ISO时间戳}_{session-id}.jsonl`：

```
/var/lib/sidecar/pi/sessions/2026-11-27T06-06-52-245Z_625ba4018e2c....jsonl
```

**不要依赖文件名解析** —— 时间戳前缀不可预测。定位会话只用 `--session-id`。

### 8.5 跨 cwd 恢复的备选方案

若某场景确实需要变 cwd（例如 agent 要在不同项目目录下工作），
可用 `--session <文件绝对路径>`（实测可跨 cwd 恢复）。但需要先扫描
session-dir 找到 `*_{session-id}.jsonl` —— 多一次 IO 且依赖文件名格式，**不推荐**。

### 8.6 多 engine 场景

同一会话不应中途换 engine（历史格式不兼容）。做法：

- 框架的 `ConversationSession.AgentBinding.Engine` 记录首次使用的 engine
- 后续回合的 `Turn` 带上它，sidecar 按此选 engine
- 若用户想换 engine，需新建会话（`conversation.new`）

---

## 9. 进程生命周期

### 9.1 状态机

```
spawning ──启动成功──→ running ──自然退出──→ done
    │                     │
    │  启动失败            │  超时/取消/Kill
    └──→ failed           └──→ stopping ──SIGTERM──→ 退出
                                          └─(grace 后)─→ SIGKILL
```

### 9.2 资源控制

| 项 | 默认 | 说明 |
|---|---|---|
| `max_concurrent_total` | 20 | 全局并发上限，超出则排队（带队列上限 100，满则拒绝） |
| `max_concurrent_per_engine` | 10 | 单 engine 上限 |
| `turn_timeout_seconds` | 300 | 单回合总超时，超时 kill |
| `kill_grace_ms` | 2000 | SIGTERM 后等待时长，之后 SIGKILL |
| `max_output_lines` | 10000 | 单 run 的 stdout 行数上限，超出截断并记 warning |
| `max_line_bytes` | 1048576 | 单行上限（防 JSONL 巨行打爆内存） |

### 9.3 泄漏防护

三个必检点：

1. **panic**：`run()` 在独立 goroutine，必须 `defer recover()`（框架侧也修同样问题）
2. **客户端断开**：HTTP 请求 ctx 取消 → kill 子进程
3. **sidecar 退出**：`signal.NotifyContext` → 遍历所有 run → kill

`done` 后必须保证：
- 进程已 reaped（`cmd.Wait()` 返回）
- MCP proxy 子进程也已退出
- 从 `runs` map 中删除

---

## 10. 清理

| 对象 | 谁清 | 何时 |
|---|---|---|
| agent 进程 | sidecar | run 结束 / 超时 / 取消 |
| MCP proxy 进程 | sidecar | 随 run |
| `sidecar` 内的 run 表项 | sidecar | run 结束 |
| 临时 workdir | sidecar | run 结束（保留 stderr 到日志） |
| `ConversationSession.AgentBinding` | 框架 | `ReapSessions()` |
| agent 自己的 session 文件 | **宿主** | 按各自策略（codex 有 TTL，pi 需手动） |

**已知缺口**：agent 的 session 文件会累积。sidecar 可以提供 `--cleanup-agent-sessions` 子命令，但第一版不做（属于运维职责，写进文档）。

---

## 11. 错误处理

| 场景 | 表现 | 处理 |
|---|---|---|
| engine 二进制不存在 | `ListEngines` 显示 `available=false` | 调用时返回 `chat.error` |
| spawn 失败 | — | 返回 `chat.error`，不重试 |
| agent 首 3s 内退出 | — | 尝试 resume 失败降级（§8.3） |
| agent 中途崩溃 | JSONL 流中断 | 返回 `chat.error` + 已有 delta 保留 |
| turn 超时 | — | kill → `chat.error{code:TIMEOUT}` |
| 并发超限 | — | 排队；队满返回 `chat.error{code:BUSY,retriable:true}` |
| 输出行超限 | — | 截断 + 继续，末尾追加 system 提示 |
| MCP proxy 失败 | 工具调用失败 | 原样把错误回给 agent（它自己会处理） |

**原则**：sidecar 永不让框架的回合悬挂 —— 任何失败都以 `chat.error` 或 `chat.done` 收尾。

---

## 12. 框架侧改动

| 文件 | 改动 |
|---|---|
| `core/chat.go` | `Turn` 加 `AgentBinding`（可选元数据）；`ChatEvent` 加 `Binding`（可选） | ✅ M6.1 已完成 |
| `core/session.go` | `ConversationSession` 加 `AgentBinding` | ✅ M6.1 已完成 |
| `server/chat_handler.go` | 给 run goroutine 加 `recover`（**修复已有缺陷**） | ✅ M6.1 已完成 |
| `server/chatrelay.go` | 把 `AgentBinding` 放进 `Turn` 下发给 sidecar | M6.2 |
| `server/chatsse.go` | 若 sidecar 回传 `binding` 事件则写入会话（**当前方案下不需要**） | 按需 |

> M6.1 已把字段与 recover 都加好了（`AgentBinding` 作为可选元数据）。
> 由于会话 id 是确定性的，M6.2 只剩「把 `AgentBinding` 填进 `Turn`」一处改动。

**框架对 sidecar 的唯一依赖是 HTTP+SSE**（已有），不引入 gRPC 客户端依赖（管理面由运维工具使用）。

---

## 13. 仓库结构

```
sidecar/
├── go.mod
├── cmd/sidecar/
│   └── main.go                  # 主命令 + mcp-proxy 子命令
├── internal/
│   ├── callserver/
│   │   ├── server.go            # POST /chat/turn（HTTP+SSE）
│   │   └── server_test.go
│   ├── admin/
│   │   ├── server.go            # gRPC 管理面
│   │   └── server_test.go
│   ├── engine/
│   │   ├── engine.go            # Engine / Parser 接口
│   │   ├── registry.go          # 内置 + 配置加载
│   │   ├── pi.go
│   │   ├── codex.go
│   │   └── parser.go            # 内置 parser 实现
│   ├── runmanager/
│   │   ├── manager.go           # 并发/超时/回收
│   │   ├── run.go               # 单个 run 的状态机
│   │   └── *_test.go
│   ├── mcpproxy/
│   │   ├── proxy.go             # stdio ⇄ HTTP
│   │   └── proxy_test.go
│   └── config/
│       └── config.go            # sidecar.yaml 解析
├── proto/
│   └── agentmanager.proto
└── sidecar.example.yaml
```

框架侧改动集中在 `go/pkg/core/` 与 `go/pkg/server/`（约 5 个文件）。

---

## 14. 测试策略

| 层 | 方式 | 重点 |
|---|---|---|
| `engine` | 单测 | `Build()` 生成的 argv 正确；parser 对真实 JSONL 样本的解析 |
| `runmanager` | 单测 + 假进程（shell 脚本） | 并发上限、超时 kill、取消、泄漏（goroutine/进程数） |
| `callserver` | httptest | SSE 格式；`binding` 事件；客户端断开时进程被杀 |
| `admin` | bufconn | 各 RPC 正常路径 + 鉴权失败 |
| `mcpproxy` | 假 upstream | 透明转发；工具表缓存；错误透传 |
| **端到端** | 真 sidecar + 假 agent 脚本 + 真框架 | 完整问答，含工具调用 |
| **端到端（可选）** | 真 pi / 真 codex | 标记为 `//go:build e2e`，需 API key |

**假 agent 脚本**用于测试：读 MCP 配置、输出预设 JSONL、调用一个工具、输出 done。这样可以测全链路而不依赖 LLM。

---

## 15. 里程碑

### M6.1 — 骨架与引擎抽象
- `engine` 接口 + `pi` / `codex` 实现 + `Build()` 单测
- `callserver`（HTTP+SSE），先支持「每回合新起、不 resume」
- 用假 agent 脚本跑通端到端

### M6.2 — 会话续接（原「会话绑定」，实测后大幅简化）
- 配置支持 `{{session_id}}` 占位符（engine 层已支持，需在 callserver 传入）
- workdir 按会话隔离（`{workRoot}/{sessionID}`，不随 run 清理）
- 框架把 `ConversationSession.AgentBinding` 填进 `Turn`
- 端到端：两轮对话验证 agent 真的记住了第一轮的内容
- **不需要**：binding 事件回传、resume 失败降级、sidecar 状态表

### M6.3 — MCP 代理
- `mcp-proxy` 子命令
- pi / codex 的 MCP 配置文件写入
- 端到端：agent 经 proxy 调页面工具

### M6.4 — 管理面
- gRPC proto + 实现 + 鉴权
- 运维工具（列出/杀掉 run）

### M6.5 — 生产化
- 并发/超时/回收的全部边界测试
- 指标（与框架 `/metrics` 风格一致）
- 配置校验、启动自检（engine 可用性）
- 文档

---

## 16. 未决问题

1. **workdir 隔离强度**：用临时目录 + 覆盖 `HOME` 是否足够？某些 agent 可能读系统级配置。需实测 pi / codex。
2. **codex 的 session 文件位置**：待验证（M6.1 只测了 pi）。
   若 `CODEX_HOME` 可控则同样可用确定性 id。
3. **多 engine 混合**：同一会话能否中途换 engine？（当前设计：不能，binding 绑定 engine）
4. ~~**流式粒度**~~ **已实测**：
   - **pi 有 token 级增量**：`message_update` 事件的 `assistantMessageEvent.type=="text_delta"` 带 `delta` 字段
   - **codex 没有**：只有 `item.completed` 的 `item.type=="agent_message"`，整段文本
   - 结论：`delta` 的粒度由 parser 决定；前端不应假设一定是逐字（codex 场景是整段蹦出）
   - 实测样本见 §16.1
5. **stdio MCP 代理的并发**：一个 run 可能并发调多个工具，proxy 需支持 JSON-RPC 并发。
6. ~~**pi 的 MCP 配置方式**~~ **已实测**：见 §7.3。要点：用 `PI_CODING_AGENT_DIR`
   隔离、`exposure: direct`、不要传 `--tools`、复制凭证文件。
7. **agent 配置目录的模板来源**：sidecar 需要一份「凭证 + 模型配置」的模板
   （运维提供），每 run 从中复制。模板缺失时应在启动时**明确报错**而非运行期静默失败。

---

## 16.1 实测样本（2026-11-27）

### codex 的 JSONL

```bash
codex exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox "..."
```

```jsonl
{"type":"thread.started","thread_id":"01a21b7a-f7d8-7031-b683-0c5413dad2ea"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"reasoning","text":"..."}}
{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"收到"}}
{"type":"item.started","item":{"id":"item_4","type":"mcp_tool_call","server":"t","tool":"say_hi","arguments":{},"status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_4","type":"mcp_tool_call","server":"t","tool":"say_hi","arguments":{},"result":{"content":[...]},"status":"completed"}}
{"type":"turn.completed","usage":{"input_tokens":13144,"output_tokens":5}}
```

**要点**：
- 会话 id 在首条 `thread.started.thread_id`
- **无 token 增量**，只有整段 `agent_message`
- 工具调用是 `item.started` / `item.completed` + `item.type=="mcp_tool_call"`
- 不加绕过参数时 `item.error.message == "MCP tool call requires approval, but approval policy is never"`

### pi 的 JSONL

```bash
pi --print --mode json "..."
```

```jsonl
{"type":"session","version":3,"id":"01a21b7b-8ec2-...","timestamp":"...","cwd":"..."}
{"type":"agent_start"}
{"type":"turn_start"}
{"type":"message_start","message":{"role":"system",...}}
{"type":"message_start","message":{"role":"user",...}}
{"type":"message_start","message":{"role":"assistant","content":[],...}}
{"type":"message_update","assistantMessageEvent":{"type":"text_start","contentIndex":0}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"收到"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_end","contentIndex":0}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"收到"}],...}}
{"type":"turn_end","message":{...},"toolResults":[]}
{"type":"agent_end","messages":[...]}
{"type":"agent_settled","aborted":false}
```

**要点**：
- 会话 id 在首条 `session.id`
- **有 token 增量**：`message_update` + `assistantMessageEvent.type == "text_delta"`
- 结束标志：`agent_end`（消息）与 `agent_settled`（进程收尾）
- 工具调用结果在 `turn_end.toolResults`

### 目录重定位（用于无状态部署）

| agent | 环境变量 | 说明 |
|---|---|---|
| pi | `PI_CODING_AGENT_SESSION_DIR` | 会话存储目录；也可用 `--session-dir` |
| pi | `PI_CODING_AGENT_DIR` | 配置目录，默认 `~/.pi/agent` |
| codex | `CODEX_HOME` | 配置与会话根目录 |

**含义**：两者都支持把会话目录指向共享存储，从而让 agent 进程本身无状态（见 §17）。

---

## 17. 部署与扩展性（说明，非实现范围）

> 本节只记录架构可行性结论，不属 M6 实现范围。

### 17.1 agent 进程可以无状态

两个 agent 都支持把会话/配置目录重定位到共享存储：

```bash
# pi
PI_CODING_AGENT_SESSION_DIR=/mnt/shared/pi-sessions pi --print --mode json --continue "..."

# codex
CODEX_HOME=/mnt/shared/codex-home codex exec resume <id> --json "..."
```

配合 `AgentBinding` 存在框架侧，**sidecar 与 agent 都可无状态**，可横向扩展。

### 17.2 存储层要求：需要 POSIX，不是对象存储

agent 的会话文件是 **追加写的 JSONL**，需要 `append + fsync + 重读` 语义。

| 方案 | 可用性 |
|---|---|
| NFS / EFS / CephFS | ✅ 直接用 |
| JuiceFS（backend 可为 MinIO/S3） | ✅ POSIX 语义，适合云原生 |
| **s3fs / goofys 直接挂 MinIO** | ❌ 对象语义，追加写与文件锁不可靠 |
| 本地 `emptyDir` | ✅ 单副本时可用 |

**结论**：MinIO 可作 JuiceFS 的后端，但不能直接挂载给 agent 当会话目录。

### 17.3 真正的扩展瓶颈是框架，不是 sidecar

当前框架把会话状态放在内存：

| 状态 | 位置 | 多副本时的问题 |
|---|---|---|
| `sessions` | `Hub` 内存 | Pod B 看不到 Pod A 的会话 |
| `conns` | `Hub` 内存 | WS 连 A、MCP 请求打到 B → 失败 |
| `AgentBinding` | `Session` 内 | 同上 |
| `turns`（单回合锁） | `Hub` 内存 | 同会话可能被并发 resume |

因此**横向扩展的路径是**：

1. **短期**：框架单副本 + 多 sidecar（agent 执行可扩）
2. **长期**：框架无状态化 —— 会话外置（Redis/Postgres）、WS 粘性路由或连接外置、
   「同会话串行」下沉为分布式锁

`SessionStore` 接口目前只有 `Session(id)` 一个方法（连写入都没有），
无状态化需要先扩展它。
