package core

import (
	"bufio"
	"io"
	"strings"
)

// ReadSSE 逐条读取 SSE 事件流，对每条 `data:` 负载调用 fn。
//
// 为什么放在 core：上游 MCP 端点与 Agent 调用面都用同一种线格式，
// 两处各写一份解析器容易出现「一边容忍空行一边不容忍」这类漂移。
//
// 返回第一个 decode 错误（fn 内部错误）或读错误；流正常结束返回 nil。
// 不以 `data:` 开头的行（注释、event/id 字段、空行）一律忽略 ——
// SSE 允许心跳与多字段，而这里的负载只有 data。
func ReadSSE(r io.Reader, fn func(payload []byte) error) error {
	scanner := bufio.NewScanner(r)
	// 单条事件可能很大（页面快照），上限放到 8 MiB。
	scanner.Buffer(make([]byte, 0, 64*1024), 8<<20)

	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if err := fn([]byte(payload)); err != nil {
			return err
		}
	}
	return scanner.Err()
}
