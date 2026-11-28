package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// errDone 是内部哨兵：读到终态事件后停止扫描（不是真实错误）。
var errDone = errors.New("chat: terminal event received")

// RemoteChatHandler 把回合转发给独立的 Agent 应用（HTTP POST + SSE 响应）。
//
// Agent 应用需实现：
//
//	POST <url>
//	请求体: core.Turn 的 JSON
//	响应:   Content-Type: text/event-stream，每条 `data: <ChatEvent JSON>`
type RemoteChatHandler struct {
	URL    string
	HTTP   *http.Client
	Header map[string]string
}

// NewRemoteChatHandler 创建跨进程处理器。
func NewRemoteChatHandler(url string) *RemoteChatHandler {
	return &RemoteChatHandler{URL: url, HTTP: &http.Client{Timeout: 0}}
}

// Handle 实现 core.ChatHandler。
func (h *RemoteChatHandler) Handle(ctx context.Context, turn core.Turn) (<-chan core.ChatEvent, error) {
	body, err := json.Marshal(turn)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range h.Header {
		req.Header.Set(k, v)
	}

	client := h.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		buf := make([]byte, 512)
		n, _ := resp.Body.Read(buf)
		return nil, fmt.Errorf("agent returned %d: %s", resp.StatusCode, string(buf[:n]))
	}

	out := make(chan core.ChatEvent, 16)
	go func() {
		defer close(out)
		defer resp.Body.Close()

		// 与上游 MCP 共用同一个 SSE 解析器（core.ReadSSE），
		// 避免两边对空行/注释行的容忍度出现漂移。
		_ = core.ReadSSE(resp.Body, func(payload []byte) error {
			var ev core.ChatEvent
			if err := json.Unmarshal(payload, &ev); err != nil {
				select {
				case out <- core.ChatEvent{Type: core.ChatEventError, Message: "bad event from agent: " + err.Error()}:
				case <-ctx.Done():
				}
				return err
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return context.Canceled
			}
			if ev.Type == core.ChatEventDone || ev.Type == core.ChatEventError {
				return errDone
			}
			return nil
		})
	}()
	return out, nil
}
