# AI-Bridge Sidecar

外部 agent 的**进程管理器**。按用户提问动态拉起 agent 进程，把其输出流转回框架。

## 为什么需要它

外部 agent（`pi`、`codex` 等）是**临时进程**：每次提问拉起、用完即弃。
它们需要有人在中间做这些事：

- 决定拉起哪个 agent
- 注入会话上下文
- 解析各自的输出格式（JSONL 各不相同）
- 管并发、超时、取消、进程回收

框架不做这些（它只管浏览器与会话），所以独立成 sidecar。

## 两层接口

| 面 | 协议 | 用途 | 状态 |
|---|---|---|---|
| 调用面 | HTTP + SSE `POST /chat/turn` | 框架回调，一问一答 | ✅ M6.1 |
| 管理面 | gRPC | 看进程、杀进程、改配置 | M6.4 |

调用面与框架的 `RemoteChatURL` 对接，**框架零改动**。

## 运行

```bash
# 1. 准备配置
cp sidecar.example.yaml sidecar.yaml
#    按需修改 engines 段

# 2. 起 sidecar
go run ./cmd/sidecar -config sidecar.yaml -engine codex

# 3. 框架指向 sidecar
cd ../go
AI_BRIDGE_CHAT_URL=http://localhost:9100/chat/turn \
AI_BRIDGE_ALLOWED_ORIGINS=https://acme.com \
AI_BRIDGE_DEMO_CHAT=0 \
go run ./examples/production
```

## 加新 agent

优先级从高到低：

**1. 事件格式能归入内置 parser → 只改配置**

```yaml
engines:
  my-agent:
    command: /path/to/agent
    args: ["--json", "{{prompt}}"]
    parser: codex        # 或 pi / raw_text
```

内置 parser：

| parser | 适用 | delta 粒度 |
|---|---|---|
| `pi` | `pi --print --mode json` | **token 级**（逐字） |
| `codex` | `codex exec --json` | **整段** |
| `raw_text` | 纯文本输出 | 每行一段 |

**2. 格式不同 → 实现 `engine.Parser`（约 30 行）**

实现 `Parse(line []byte) ([]core.ChatEvent, error)` 与 `SessionID(line []byte) string`，
然后在 `internal/engine/parser.go` 的 `parserFactory` 里注册（同时更新
`internal/config/config.go` 的 `knownParsers` —— 两处必须一致）。

## 实测事实（写配置时必看）

### codex 必须加绕过审批的参数

```yaml
args: ["exec", "--json", "--skip-git-repo-check",
       "--dangerously-bypass-approvals-and-sandbox", "{{prompt}}"]
```

不加时**任何 MCP 工具调用都会失败**：

```
"MCP tool call requires approval, but approval policy is never"
```

安全性由外层容器/沙箱保证（sidecar 应运行在隔离环境中）。

### delta 粒度不同

- `pi` 用 `message_update` + `assistantMessageEvent.text_delta` → **逐字**
- `codex` 只有 `item.completed` + `item.type=="agent_message"` → **整段**

前端不应假设一定是逐字。

## 已知限制（M6.1）

| 限制 | 说明 | 里程碑 |
|---|---|---|
| 不支持 resume | 每回合新起进程，历史靠 prompt 重放 | M6.2 |
| agent 拿不到页面工具 | 无 MCP 代理 | M6.3 |
| 无管理面 | 不能列出/杀掉 run | M6.4 |
| workdir 是系统临时目录 | 未按 run 隔离 | M6.3 |

## 测试

```bash
# 先编译假 agent（跨平台，测试用）
go build -o testdata/testagent.exe ./internal/testagent

go test ./...
```

假 agent 支持 5 种模式（normal/slow/hang/crash/badjson），覆盖超时、取消、
崩溃路径，测试不依赖真 LLM。

端到端测试 `e2e_test.go` 把框架 + sidecar + 假 agent 真正串起来。
