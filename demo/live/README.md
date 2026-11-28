# Live Demo：三进程真实环境

验证「AI 通过对话操作网页 + 信任度分级」的最小可运行环境。

## 三个独立进程

```
静态页面（模拟目标项目）  :8099   只引用 <script src=".../embed.js">
ai-bridge 框架（独立服务）:8080   浏览器 WS + MCP + 静态资源
sidecar（独立服务）       :9100   进程管理 + HTTP/SSE 调用面
      └── spawn → pi（真实 LLM，用完即弃）
假 ERP 后端 MCP           :9300   模拟「后端业务系统」，提供 erp.* 工具
```

**验证了什么**：AI 能同时操作页面（read_page/fill）和调用后端系统
（erp.create_order），且两者受**同一套信任度门禁**约束 ——
guide 档看不到 erp.create_order，强行调用返回 INVALID_TOOL。

**目标项目与框架不同源** —— 这正是「独立运行」的关键：页面不需要部署任何后端代码。

## 前置

```bash
# 1. 构建 embed.js（框架会托管它）
cd js/packages/embed && pnpm build

# 2. 提供模型凭证
export CPA_API_KEY=<your-api-key>
#    或让 pi 预先登录过（凭证在 ~/.pi/agent/auth.json）

# 3. 确认 pi 在 PATH
which pi
```

## 运行

```bash
./demo/live/run.sh
# 打开 http://127.0.0.1:8099/
```

## 目录说明

```
demo/live/
├── run.sh                 启动脚本（含端口清理、路径转换）
├── agent-template/        pi 的配置模板，每会话复制一份
│   ├── auth.json          凭证（默认 {}，从 models.json 的 apiKey 读）
│   ├── models.json        provider + 模型定义（apiKey 用 $CPA_API_KEY）
│   └── settings.json      defaultProvider / defaultModel
├── web/
│   ├── index.html         订单演示页（业务表单 + AI 浮层）
│   └── diag.html          诊断页（embed 版本、信任度状态、前端日志）
├── .bin/                  编译产物（gitignore）
└── .run/                  运行时目录：日志 + 每会话 agent 配置（gitignore）
```

## 信任度分级

在 AI 对话框顶部切换：

| 档位 | AI 能做什么 |
|---|---|
| 指引 guide | 只读 + 在页面上画框标注（`highlight`） |
| 提示 assist | 额外可填输入、向下拉框选值、向输出区写提示 |
| 提交 act | 额外可点击按钮、提交表单、触发服务端 API |

**漏斗模型**：后端是门禁（`Config.MaxTrustLevel`），前端只显示门禁内的选项。
服务端会二次收敛客户端声明的值。

## 排查

- **页面顶部有版本检测**：显示 `✓ embed.js <版本>（能力检测通过）` 或明确指出缺什么
- **左下角「📋 前端日志」**：查看点击链路每一步
- **左下角「📋 前端日志」** / `diag.html` 的日志查看器
- **后端日志**：`.run/framework.log`（`[WS] recv` 逐条记录收到的消息，`[TRUST]` 记录信任度变更）

## 已知限制

- 首次响应约 15-20 秒（pi 冷启动 + MCP 握手 + 模型推理）
- agent 已禁用内置工具（`defaultTools: []`），只能操作网页
- 会话历史仅存内存，重启丢失
