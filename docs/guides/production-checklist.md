# 生产部署检查清单

上线前逐项核对。**分为「必须」（不满足会有安全或可用性问题）与「建议」**。
每项都标注了依据——如果某项在你的部署形态下不适用，也请明确记录原因。

最后更新：2026-11-27

---

## 一、必须项

### 1. 配置 Origin 白名单

```go
srv := server.NewServer(log, server.Config{
    AllowedOrigins: []string{"acme.com", "*.acme.com"},  // 你的前端域名
})
```

**为什么必须**：`AllowedOrigins` 为空时，框架**接受任意 Origin** 并打一条 warning：

```
level=WARN msg="websocket accepting any Origin; set Config.AllowedOrigins in production"
```

后果是任意站点都能建立 WS 连接，并以**自报的** `site` / `userId` 加入会话。
配合 `data-site` 声明，等于允许跨租户混入。

支持 `coder/websocket` 的模式语法：`acme.com`、`*.acme.com`。

**验证**：

```bash
# 非白名单 origin 应被拒绝
websocat -H="Origin: https://evil.com" wss://your-host/ws   # 期望握手失败
websocat -H="Origin: https://acme.com" wss://your-host/ws   # 期望成功
```

### 2. `userId` 与 `token` 分开传

```ts
window.AiBridge.connect({ token: sessionToken, userId: currentUser.id });
```

**为什么必须**：`userId` 是会话隔离的键。不传会落到 `"anonymous"`，
**同一站点的所有匿名用户共享一个会话**——他们能看到彼此的页面与对话历史。

`token` 是凭证，绝不能当 `userId` 用（会被回显进 `page.ready.userId`、
Agent 的 `Turn.UserID` 与宿主日志）。

### 3. 全站 HTTPS / WSS

- `wsUrl` 必须是 `wss://`；
- 用 Cookie 凭证时 `Secure` 属性必须设置；
- `SameSite=None` 的 Cookie **强制要求** HTTPS。

### 4. 业务 API 的 CORS 精确配置（用 Cookie 时）

```
Access-Control-Allow-Origin: https://acme.com     # 具体 origin，不能是 *
Access-Control-Allow-Credentials: true
Vary: Origin                                      # 必须
```

反例（一定不工作）：

```
❌ Access-Control-Allow-Origin: *
   + fetch(url, { credentials: 'include' })
❌ Set-Cookie: ...; SameSite=Strict    # 跨站请求根本不带上
```

详见 [嵌入凭证与跨域配置指南](embed-credentials-cors.md) §4。

### 5. 宿主页 CSP 放行 WSS 与脚本源

```
Content-Security-Policy:
  script-src  'self' https://ai-bridge.example.com;
  connect-src 'self' wss://ai-bridge.example.com;
  frame-src   https://ai-bridge.example.com;
```

漏掉 `connect-src` 会让 WS 连接被浏览器静默阻断，表现为「一直连不上」。

### 6. 开启审计日志与指标

```go
srv := server.NewServer(log, server.Config{
    Auditor: server.NewSlogAuditor(log),
})
```

- 审计日志记录每次工具调用与回合结束（含 userId / 工具名 / 耗时 / 参数字节数）；
- `/metrics` 输出计数器。

**验证审计日志不含凭证**（有自动化测试保证，但生产配置可能替换实现）：

```bash
grep -c "Bearer\|token=" /var/log/ai-bridge.log   # 期望 0
```

### 7. 敏感操作标记 `destructiveHint`

```tsx
<AiTool annotations={{ destructiveHint: true }} ... />
```

配合前端二次确认（或干脆不给 AI 该工具），避免模型在用户未明确要求时执行删除/支付。

### 8. 用 `data-ai-block` 屏蔽不该让 AI 操作的元素（形态 B/C）

```html
<div data-ai-block>
  <button>删除账户</button>
</div>
```

对整棵子树生效。**框架不做 RBAC**——AI 能做的 = 用户本来就能做的，
但用户「能做」不等于「应该让 AI 代做」。

---

## 二、必须处理的运行期问题

### 9. 定期调用 `ReapSessions()`（**否则内存单调增长**）

```go
go func() {
    t := time.NewTicker(10 * time.Minute)
    for range t.C {
        n := srv.Hub().ReapSessions()
        if n > 0 {
            log.Info("reaped empty sessions", "count", n)
        }
    }
}()
```

**为什么必须**：`conversation.new` 会不断产生会话。用户点「新对话」后不发言就离开，
这些会话既无页面也无历史，永远不会被回收。

回收规则：**无页面且无历史**的会话被删除；有历史的一律保留（宿主可能提供「恢复对话」）。

### 10. 会话历史持久化（**当前仅存内存**）

会话历史（`ConversationSession.History`）**只存在内存里，进程重启即丢失**。

如果业务要求「重启后仍能看到历史对话」，需要宿主自行持久化。可行做法：

```go
// 在回合结束时导出
relay.SetHandler(&myHandler{onTurnEnd: func(sessionID string, history []core.Message) {
    db.SaveHistory(sessionID, history)
}})
```

或直接替换 `Hub` 的会话存储（`SessionStore` 接口只有一个方法 `Session(id)`）。

### 11. 监控会话与连接数增长

```bash
curl http://localhost:8080/metrics
```

关注：

| 指标 | 含义 | 异常信号 |
|---|---|---|
| `pagesConnected - pagesDisconnected` | 当前在线页面数 | 持续增长不回落 → 连接未正确清理 |
| `toolErrors / toolCalls` | 工具失败率 | 突增 → 前端工具坏了或鉴权失效 |
| `toolTimeouts` | 超时数 | 突增 → 页面卡死或网络问题 |
| `turnsCancel / turnsStarted` | 取消率 | 接近 1 → Agent 响应太慢 |
| `messagesDropped` | 下行消息丢弃数 | 持续增长 → 客户端消费太慢，用户会看到回复截断 |
| `snapshotsDropped` | 过期快照数 | 突增 → 页面频繁变动或 epoch 有问题 |

---

## 三、建议项

### 12. 了解 delta 有损：用户看到的回复可能被截断

`chat.delta` 走**有损队列**（拥塞时丢弃），以保证 `chat.done` / `chat.error` 一定送达。

- **会话历史始终完整**（从 handler 累积，而非从已投递的 delta 拼接）；
- 用户可能看到回复缺字，但刷新/重放历史后内容完整。

若不可接受，降低 delta 频率（例如按句子而非按 token 发送）。

### 13. 单个会话同时只允许一个回合

同一会话进行中的回合会拒绝新回合（返回 `chat.error: "another turn is in progress"`）。
这是**设计选择**（并发回合会让上下文错乱），前端应把「发送」按钮在 busy 时变成「停止」。

### 14. 工具超时按需调整

```go
server.Config{ToolTimeout: 10 * time.Second}   // 默认 30s
```

也支持按工具覆盖：`ToolSpec.TimeoutMs`。

### 15. iframe 形态：优先 `bearer`，不要依赖三方 Cookie

Chrome / Safari 正在淘汰三方 Cookie。iframe 里用 Cookie 凭证**随时可能失效**。

### 16. 反向代理配置

- WS 需要支持 `Upgrade` / `Connection` 头透传；
- 若代理有 idle timeout，需大于 `pingPeriod`（25s）；
- SSE（`GET /mcp/{sessionId}`）需关闭响应缓冲（`proxy_buffering off`）。

nginx 示例：

```nginx
location /ws {
    proxy_pass http://ai_bridge;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 300s;   # > pingPeriod
}

location /mcp/ {
    proxy_pass http://ai_bridge;
    proxy_http_version 1.1;
    proxy_buffering off;       # SSE 必须
    proxy_read_timeout 3600s;
}
```

### 17. Agent 应用侧的凭证使用

`Turn.Credentials` 与 `ToolCtx.Credentials` 携带用户凭证。业务代码用它调 API 时：

- **不要**把凭证写进日志（框架自身已保证不写）；
- 用完即弃，不要缓存到共享存储；
- Agent 应用自己也要做权限校验——框架把用户「能做什么」如实传递，但业务规则仍归业务。

---

## 四、上线前自检脚本

```bash
#!/usr/bin/env bash
set -euo pipefail
BASE="${1:-http://localhost:8080}"

echo "== 1. 健康检查 =="
curl -fsS "$BASE/healthz" && echo " ok"

echo "== 2. 指标端点 =="
curl -fsS "$BASE/metrics" | head -c 200 && echo

echo "== 3. Origin 白名单生效（非白名单应失败）=="
if command -v websocat >/dev/null; then
  if websocat -H="Origin: https://evil.example" "${BASE/http/ws}/ws" </dev/null 2>/dev/null; then
    echo " ❌ 非白名单 origin 竟然连上了！检查 AllowedOrigins"
  else
    echo " ok（被拒绝）"
  fi
else
  echo " (跳过：未安装 websocat)"
fi

echo "== 4. embed 资源可达 =="
curl -fsSI "$BASE/embed.js" | grep -i "content-type"
curl -fsSI "$BASE/embed.js" | grep -i "access-control-allow-origin"

echo "== 5. 审计日志不含凭证（需指到你的日志文件）=="
# grep -c "Bearer\|token=" /var/log/ai-bridge.log   # 期望 0
```

---

## 五、按形态的差异

| 检查项 | 形态 A（React） | 形态 B（DOM 挂载） | 形态 C（外链嵌入） |
|---|---|---|---|
| Origin 白名单 | 必须 | 必须 | 必须 |
| `userId` 分开传 | 必须（Provider 的 `userId`） | 必须（`data-user-id`） | 必须（`data-user-id`） |
| `data-ai-block` 屏蔽 | 不适用 | **强烈建议** | **强烈建议** |
| CSP `script-src` | 不适用（同源构建） | 必须 | 必须 |
| `host-bridge` origin 白名单 | 不适用 | 不适用（同页） | iframe 时**必须** |
| `frame-ancestors` | 不适用 | 不适用 | iframe 时建议 |

---

## 六、框架不负责的事

明确边界，避免误期待：

| 事项 | 说明 |
|---|---|
| **RBAC / 权限系统** | 框架把用户凭证透传给工具，AI 能做的 = 用户能做的。业务权限校验仍归业务代码 |
| **模型调用** | 框架不含 LLM。Agent 应用自己跑 loop（同进程实现 `ChatHandler`，或跨进程提供 HTTP+SSE） |
| **会话历史持久化** | 仅存内存。需宿主自行落库 |
| **凭证生命周期** | 只透传，不刷新、不持久化、不检测过期 |
| **限流 / 配额** | 不在框架内。建议在反向代理或网关层做 |
| **内容审核** | 不在框架内 |
