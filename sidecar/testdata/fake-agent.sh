#!/usr/bin/env bash
# 假 agent：用于测试 sidecar 的进程管理，不依赖真 LLM。
#
# 行为由环境变量控制：
#   FAKE_MODE=normal   立刻输出两行 agent_message（默认）
#   FAKE_MODE=slow     每秒输出一行，共 FAKE_LINES 行（默认 5）
#   FAKE_MODE=hang     永不退出（测试超时/kill）
#   FAKE_MODE=crash    输出一行后以非零码退出
#   FAKE_MODE=badjson  输出一行非法 JSON，然后正常结束
#
# 输出形状对齐 codex parser，便于端到端测试复用。

MODE="${FAKE_MODE:-normal}"
LINES="${FAKE_LINES:-5}"
PROMPT="${1:-}"

echo '{"type":"thread.started","thread_id":"fake-session-001"}'

case "$MODE" in
  normal)
    # 回显 prompt，便于验证 prompt 真的被传进来
    echo '{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"收到："}}'
    # 用 python 做 JSON 转义（显式 UTF-8，避免中文被系统编码损坏）
    ESCAPED=$(PYTHONIOENCODING=utf-8 printf '%s' "$PROMPT" | PYTHONIOENCODING=utf-8 python -c 'import json,sys,io; sys.stdout.reconfigure(encoding="utf-8"); print(json.dumps(sys.stdin.read()),end="")' 2>/dev/null || printf '\"%s\"' "$PROMPT")
    echo "{\"type\":\"item.completed\",\"item\":{\"id\":\"i2\",\"type\":\"agent_message\",\"text\":$ESCAPED}}"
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
