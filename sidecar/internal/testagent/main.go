// Command testagent 是一个跨平台的假 agent，用于 sidecar 的测试。
//
// 行为由环境变量控制（与 testdata/fake-agent.sh 保持一致）：
//
//	TESTAGENT_MODE=normal   立刻输出两条 agent_message（默认）
//	TESTAGENT_MODE=slow     每秒输出一行，共 TESTAGENT_LINES 行（默认 5）
//	TESTAGENT_MODE=hang     永不退出
//	TESTAGENT_MODE=crash    输出一行后以非零码退出
//	TESTAGENT_MODE=badjson  输出一行非法 JSON，然后正常结束
//
// 输出形状对齐 codex parser，便于端到端测试复用。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func emit(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	fmt.Fprintln(os.Stdout, string(b))
	os.Stdout.Sync()
}

func item(id, text string) map[string]any {
	return map[string]any{
		"type": "item.completed",
		"item": map[string]any{
			"id": id, "type": "agent_message", "text": text,
		},
	}
}

func main() {
	mode := os.Getenv("TESTAGENT_MODE")
	if mode == "" {
		mode = "normal"
	}
	lines, _ := strconv.Atoi(os.Getenv("TESTAGENT_LINES"))
	if lines <= 0 {
		lines = 5
	}
	prompt := ""
	if len(os.Args) > 1 {
		prompt = os.Args[1]
	}

	emit(map[string]any{"type": "thread.started", "thread_id": "fake-session-001"})

	switch mode {
	case "normal":
		emit(item("i1", "收到："))
		emit(item("i2", prompt))
		emit(map[string]any{"type": "turn.completed", "usage": map[string]any{}})

	case "slow":
		for i := 1; i <= lines; i++ {
			emit(item(fmt.Sprintf("i%d", i), fmt.Sprintf("chunk%d ", i)))
			time.Sleep(time.Second)
		}
		emit(map[string]any{"type": "turn.completed", "usage": map[string]any{}})

	case "hang":
		emit(item("i1", "started"))
		// 阻塞直到被杀
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig

	case "crash":
		emit(item("i1", "before crash"))
		fmt.Fprintln(os.Stderr, "fatal: simulated crash")
		os.Exit(7)

	case "badjson":
		fmt.Fprintln(os.Stdout, "this is not json")
		emit(map[string]any{"type": "turn.completed", "usage": map[string]any{}})
	}
}
