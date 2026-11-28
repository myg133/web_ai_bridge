# Sidecar 生产化清单

sidecar 是 agent 进程管理器。本文记录上线前必须满足的不变式，以及每一条的
实现位置与验证方式。

---

## P0：退出时杀光所有 run

**问题**：sidecar 收到 SIGTERM 后若只关 HTTP/gRPC 不碰 run，由它拉起的 agent
进程会变成孤儿继续运行 —— 白烧 token，工作目录也不会释放。

**实现**：`Manager.KillAll(grace)`，在 `cmd/sidecar/main.go` 的 shutdown 阶段调用，
**先于** HTTP/gRPC 关闭。

```go
if leaked := mgr.KillAll(cfg.Limits.KillGrace + 3*time.Second); leaked > 0 {
    log.Warn("some agent processes did not exit in time", "leaked", leaked)
}
```

**为什么预算要加余量**：`killProcessGroup` 内部按 `killGrace` 宽限（SIGTERM → 等待
→ SIGKILL），`KillAll` 必须等它走完才能确认进程真的退出。

**不变式**：
- `KillAll` 返回后 run 必须从管理器表里消失（`finish` 已执行）
- 并发配额必须归还（否则重启后配额永久少一截）
- 总耗时受预算约束，不会无限等待

**验证**：`TestKillAllReapsEveryRun`、`TestKillAllReleasesConcurrencyQuota`、
`TestKillAllRespectsBudget`、`TestKillAllOnIdleManager`

---

## P1：崩溃后清理孤儿 agent

**问题**：`kill -9` / OOM / 断电时 shutdown 逻辑不会执行，P0 兜不住。

**实现**：
1. run 启动时往工作目录写 `run.json`（含 PID、run_id、session_id、engine）
2. 进程正常退出时删除该文件
3. 下次启动扫描 `WorkRoot`，对仍存活的 PID 发 kill

```go
// cmd/sidecar/main.go 启动阶段
reapOrphans(log, cfg.Server.WorkRoot)
```

**平台差异（实测踩到）**：

| 平台 | 存活探测 |
|---|---|
| Unix | `Signal(syscall.Signal(0))`，`EPERM` 视为存活 |
| Windows | `OpenProcess` + `GetExitCodeProcess`，`STILL_ACTIVE(259)` 即存活 |

Windows 上 `os.Process.Signal` 只支持 `os.Kill`，传 `Signal(0)` 返回
`"not supported by windows"` —— 必须走 Win32 API，见 `proc_alive_windows.go`。

**安全原则**：宁可多杀一个已退出的 PID（无副作用），不可漏掉真正在跑的孤儿。

**验证**：`TestScanOrphansFindsLiveAndStale`、`TestProcessAliveOnSelf`、
`TestReadOrphanRecordToleratesCorruption`、`TestScanOrphansMissingRoot`

真实环境验证（demo/live）：
```
{"msg":"reaping orphan agent process from previous crash","run":"run-99","pid":98412}
```

---

## P1.5：run goroutine 双层 recover

**问题**：`run.execute` 内部已有 recover（panic 不会逃逸），但外层
`defer m.finish(run)` 若 panic 会让 `m.total` / `byEngine` **永久泄漏** ——
表现为并发配额越来越少，最终拒绝所有请求。

**实现**：`Manager.Start` 的 goroutine 加外层 recover。

```go
go func() {
    defer func() {
        if rec := recover(); rec != nil {
            m.log.Error("panicked in run goroutine", "run", run.ID, "panic", rec)
        }
    }()
    defer m.finish(run)
    run.execute(...)
}()
```

---

## P2：会话工作目录生命周期

**问题**：每会话目录里既有 agent 配置，也有 agent 自己的会话历史。
从不清理会无限增长（每会话几十 KB，长期运行撑爆磁盘）。

**实现**：`PruneSessions(workRoot, retention, now, activeSessions)`，启动时一次 +
之后每小时一次。

配置项：
```yaml
server:
  work_root: "/var/lib/ai-bridge-sidecar"
  session_retention_hours: 168   # 默认 7 天；<=0 表示永不清理
```

**安全原则（宁可漏删，不可错删）**：

| 情况 | 行为 |
|---|---|
| 有活动 run 的会话 | 跳过 |
| 目录里有 `run.json`（孤儿记录） | 跳过 —— 进程可能还在跑 |
| 保留期内的目录 | 跳过 |
| 顶层普通文件 | 不碰（只处理目录） |
| `WorkRoot` 本身不存在 | 静默返回（首次启动） |

**为什么用 mtime 判断年龄**：run 期间 agent 在目录里写会话文件，mtime 自然更新，
不需要额外维护"最后访问时间"。

**验证**：`TestPruneSessionsRemovesExpired`、`TestPruneSessionsKeepsActiveRuns`、
`TestPruneSessionsKeepsOrphanRecords`、`TestPruneSessionsIgnoresFiles`、
`TestPruneSessionsDisabled`、`TestPruneSessionsMissingRoot`

真实环境验证（demo/live，造一个 30 天前的目录）：
```
{"msg":"session dirs pruned","removed":1,"skippedActive":0,"skippedOrphan":0}
```

---

## 管理面：当前不做，原因如下

现有 gRPC 管理面（`ListEngines` / `Health` / `ListRuns` / `KillRun` / `UpdateConfig`）
是**运行时调整**工具，而生产初期缺的是"不崩"，不是"能调"。

| 方法 | 现阶段价值 |
|---|---|
| `Health` | 有 —— 但 `curl /healthz` 够用 |
| `ListRuns` | 有 —— 但 `tasklist \| grep pi` 够用 |
| `KillRun` | 有 —— 但需要先知道 runId（从日志拿） |
| `UpdateConfig` | 低 —— 改 YAML 重启即可 |

管理面真正的价值在**多租户运营**（谁在用、配额、告警），那是运营阶段的事。

**当前隐患**：`admin_addr` 默认只监听 `127.0.0.1` + token 认证，
**无 TLS、无限流**。单机自用无碍；一旦跨机器暴露就是攻击面。
跨机器部署前必须加：
- mTLS 或前置反向代理做 TLS 终结
- 请求限流（尤其 `KillRun` 可被滥用）
- 审计日志（谁在什么时候杀了谁的 run）

---

## 已知平台限制

**Windows 上优雅关闭难以触发**：`taskkill /F` 是 SIGKILL，会跳过 shutdown 逻辑，
P0 兜不住。sigterm 只能由以下方式送达：
- 控制台 Ctrl+C（POSIX 下是 SIGINT，Windows 是 CTRL_C_EVENT）
- `taskkill` **不带** `/F`（只有窗口程序响应）
- 被 `systemd` / `supervisord` 托管时由服务管理器发送

因此 Windows 部署**必须**依赖 P1 的启动自检来处理异常退出的残留。

---

## 上线检查清单

- [ ] `session_retention_hours` 已配置（不要留空跑默认 7 天在磁盘紧张的机器上）
- [ ] sidecar 由服务管理器托管（`systemd` / `supervisord` / Windows 服务），
      确保能收到 SIGTERM
- [ ] `WorkRoot` 所在分区有监控告警（P2 是兜底，不等于可以不管）
- [ ] `admin_addr` 未对外暴露（或已加 TLS + 限流）
- [ ] 日志采集已接（`reaping orphan` / `session dirs pruned` / `leaked` 是关键信号）
