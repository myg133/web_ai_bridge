#!/usr/bin/env bash
# 起一套**完全独立**的 AI-Bridge 环境用于人工验证。
#
# 三个独立进程（这正是生产形态）：
#
#   静态页面（目标项目的角色）    :8099   只引用 embed.js
#   ai-bridge 框架（独立服务）    :8080   浏览器 WS + MCP + 静态资源
#   sidecar（独立服务）           :9100   进程管理 + HTTP/SSE 调用面
#        └── spawn → pi（真 LLM）
#
# 目标项目（页面）与框架不同源 —— 这正是"独立运行"的关键：
# 页面不需要部署任何后端代码，只加一个 <script>。
#
# 用法：
#   ./demo/live/run.sh          # 前台运行，Ctrl+C 全部退出
set -euo pipefail

REPO="$(cd "$(dirname "$0")/../.." && pwd)"
HERE="$REPO/demo/live"
WORK="${AI_BRIDGE_WORK_ROOT:-$REPO/demo/live/.run}"
BIN_DIR="$REPO/demo/live/.bin"

# Windows 上的 Go 二进制不认 MSYS 路径（/d/...），统一转成原生路径
winpath() {
  if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else printf '%s' "$1"; fi
}
HERE_W="$(winpath "$HERE")"
WORK_W="$(winpath "$WORK")"
BIN_W="$(winpath "$BIN_DIR")"

FRAMEWORK_ADDR="127.0.0.1:8080"
SIDECAR_ADDR="127.0.0.1:9100"
PAGE_ADDR="127.0.0.1:8099"
ERP_ADDR="127.0.0.1:9300"

echo "==> 检查端口占用（上一次运行可能残留）"
BUSY=0
for port in 8080 8099 9100 9101; do
  if netstat -ano 2>/dev/null | grep -q ":$port .*LISTENING"; then
    echo "  端口 $port 已被占用 —— 请先停止上次运行的进程"
    BUSY=1
  fi
done
if [ "$BUSY" = "1" ]; then
  echo "==> 自动清理（--force-clean 或 Ctrl+C 后重试会自动执行）"
  for port in 8080 8099 9100 9101; do
    for wp in $(netstat -ano 2>/dev/null | grep ":$port " | grep LISTENING | awk '{print $NF}' | sort -u); do
      [ -n "$wp" ] && taskkill //F //PID "$wp" >/dev/null 2>&1 || true
    done
  done
  sleep 2
fi

echo "==> 检查前置"
for f in auth.json models.json settings.json; do
  [ -f "$HERE/agent-template/$f" ] || { echo "缺少 agent-template/$f"; exit 1; }
done
# models.json 用 $CPA_API_KEY 引用密钥（不硬编码）。
# 宿主的 pi 若已登录过，auth.json 里就有凭证；否则需要这个环境变量。
if [ -z "${CPA_API_KEY:-}" ]; then
  echo "  ⚠ CPA_API_KEY 未设置 —— 若 pi 未预先登录，模型将不可用"
fi
[ -f "$REPO/js/packages/embed/dist/embed.js" ] || {
  echo "缺少 embed.js，先构建："; echo "  cd js/packages/embed && pnpm build"; exit 1;
}
command -v pi >/dev/null || { echo "pi 不在 PATH"; exit 1; }

echo "==> 编译二进制"
mkdir -p "$WORK" "$BIN_DIR"
# 二进制放在仓库内的稳定目录：会话的 mcp.json 会记录它的绝对路径，
# 若放在 mktemp 目录里，重启后就失效（agent 启动 MCP 失败 -> 调不到页面工具）。
# Windows 上可执行文件必须有 .exe，否则 agent 的 mcp.json 里记录的路径
# 无法被 exec 启动（表现为 MCP 连不上、agent 退化成用 bash 翻文件系统）。
EXE=""
case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) EXE=".exe" ;; esac
(cd "$REPO/go" && go build -o "$BIN_DIR/ai-bridge$EXE" ./cmd/ai-bridge)
(cd "$REPO/sidecar" && go build -o "$BIN_DIR/sidecar$EXE" ./cmd/sidecar)

PIDS=()
cleanup() {
  echo; echo "==> 停止所有进程"
  for p in "${PIDS[@]:-}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
}
trap cleanup EXIT INT TERM

echo "==> 起假 ERP 后端 MCP ($ERP_ADDR)"
# 模拟「后端业务系统」：验证后端工具与页面工具平铺成一份表，
# 且后端工具仍受框架的信任度门禁约束。
ERP_PORT="${ERP_ADDR##*:}" node "$HERE/fake-erp.mjs" > "$WORK/erp.log" 2>&1 &
PIDS+=($!)
sleep 1

echo "==> 起 sidecar ($SIDECAR_ADDR)"
cat > "$WORK/sidecar.yaml" <<YAML
server:
  call_addr: "$SIDECAR_ADDR"
  admin_addr: "127.0.0.1:9101"
  admin_token_env: SIDECAR_ADMIN_TOKEN

  work_root: "$WORK_W/sessions"
  session_retention_hours: 168
  template_agent_dir: "$HERE_W/agent-template"
  framework_mcp_base: "http://$FRAMEWORK_ADDR"
  sidecar_binary: "$BIN_W/sidecar$EXE"

  # 后端业务系统的 MCP 端点：与框架一起被 mcp-proxy 平铺成一份工具表。
  # 后端工具加前缀（erp.create_order），agent 侧仍只看到一个 stdio 端点。
  upstream_routes:
    - name: erp
      url: "http://$ERP_ADDR"
      prefix: "erp"

limits:
  max_concurrent_total: 4
  turn_timeout_seconds: 180

engines:
  pi:
    command: pi
    args: ["--print", "--mode", "json", "--session-id", "{{session_id}}", "{{prompt}}"]
    resume_args: ["--print", "--mode", "json", "--session-id", "{{session_id}}", "{{prompt}}"]
    parser: pi
YAML
SIDECAR_ADMIN_TOKEN=live-demo-token \
  "$BIN_DIR/sidecar$EXE" -config "$WORK/sidecar.yaml" > "$WORK/sidecar.log" 2>&1 &
PIDS+=($!)
sleep 2

echo "==> 起框架 ($FRAMEWORK_ADDR)，ChatHandler 指向 sidecar"
AI_BRIDGE_ADDR="$FRAMEWORK_ADDR" \
AI_BRIDGE_ALLOWED_ORIGINS="*" \
AI_BRIDGE_CHAT_URL="http://$SIDECAR_ADDR/chat/turn" \
AI_BRIDGE_EMBED_JS="$(winpath "$REPO/js/packages/embed/dist/embed.js")" \
AI_BRIDGE_UPSTREAM_MCP="[{\"name\":\"erp\",\"url\":\"http://$ERP_ADDR\",\"prefix\":\"erp\"}]" \
  "$BIN_DIR/ai-bridge$EXE" > "$WORK/framework.log" 2>&1 &
PIDS+=($!)
sleep 2

echo "==> 起静态页面 ($PAGE_ADDR) —— 模拟「目标项目」"
(cd "$HERE/web" && python -m http.server 8099 --bind 127.0.0.1) > "$WORK/page.log" 2>&1 &
PIDS+=($!)
sleep 1

echo
echo "────────────────────────────────────────────────"
echo "  打开浏览器：  http://$PAGE_ADDR/"
echo
echo "  三个独立进程："
echo "    页面（目标项目）   http://$PAGE_ADDR"
echo "    框架（独立服务）   http://$FRAMEWORK_ADDR"
echo "    sidecar（独立服务） http://$SIDECAR_ADDR  (admin :9101, token=live-demo-token)"
echo "    假 ERP 后端 MCP   http://$ERP_ADDR  (erp.list_orders / erp.create_order)"
echo
echo "  日志目录：$WORK"
echo "  按 Ctrl+C 停止全部"
echo "────────────────────────────────────────────────"
echo
echo "  管理面查询示例："
echo "    $BIN_DIR/sidecar$EXE admin health --addr 127.0.0.1:9101 --token live-demo-token"
echo "    $BIN_DIR/sidecar$EXE admin runs   --addr 127.0.0.1:9101 --token live-demo-token"
echo

wait
