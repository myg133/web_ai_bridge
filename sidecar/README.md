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

## 管理面（M6.4）

gRPC 服务，用于运维与管理端。**只做进程管理，不承载对话**。

```bash
# 启动 sidecar 时自动监听 admin_addr（默认 127.0.0.1:9101）
SIDECAR_ADMIN_TOKEN=secret123 ./sidecar -config sidecar.yaml

# 用内置 CLI 查询（也可作为管理端开发的参考实现）
./sidecar admin health  --addr 127.0.0.1:9101 --token secret123
./sidecar admin engines --addr 127.0.0.1:9101 --token secret123
./sidecar admin runs    --addr 127.0.0.1:9101 --token secret123 [--session <id>]
./sidecar admin kill    --addr 127.0.0.1:9101 --token secret123 --run <run-id>
./sidecar admin set-limits --addr 127.0.0.1:9101 --token secret123 \
    --total 33 --per-engine 10 --timeout 600
```

输出为 JSON，便于脚本或前端消费。

### API 一览

| RPC | 用途 |
|---|---|
| `ListEngines` | engine 列表 + 可用性 + 版本 + 当前负载 + 是否支持 resume |
| `Health` | 健康、版本、活跃/累计 run 数、运行时长、并发上限 |
| `ListRuns` | 进行中的 run（可按 session 过滤） |
| `KillRun` | 强制终止（SIGTERM → 宽限 → SIGKILL） |
| `UpdateConfig` | 运行时调整并发与超时（只影响后续 run） |

proto 定义见 `proto/agentmanagerv1/agentmanager.proto`，重新生成：

```bash
./proto/gen.sh
```

### 鉴权

所有 RPC 要求 `Authorization: Bearer <token>`。

**token 为空时全部拒绝** —— 忘配 token 不等于放开权限。默认只监听
`127.0.0.1`；对外暴露请用 mTLS 或置于内网。

### 已知限制

- 没有 `StreamLogs`（看 stderr 需查 sidecar 日志）
- 没有 RPC 流式推送（管理端需轮询 `ListRuns`）
- `UpdateConfig` 不影响已在运行的 run 的超时
