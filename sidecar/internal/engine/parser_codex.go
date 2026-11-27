package engine

import (
	"encoding/json"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// codexParser 解析 `codex exec --json` 的 JSONL 输出。
//
// 实测样本见 testdata/codex_sample.jsonl。关键事件：
//
//	{"type":"thread.started","thread_id":"uuid"}                → 会话 id
//	{"type":"item.completed","item":{"type":"agent_message",
//	    "text":"整段回复"}}                                        → 整段（无增量）
//	{"type":"turn.completed"}                                   → 结束
//
// 注意：codex 没有 token 级增量，delta 只能是整段。
type codexParser struct{}

type codexEnvelope struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`

	Item *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`

	Message string `json:"message"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (codexParser) Parse(line []byte) ([]core.ChatEvent, error) {
	var env codexEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return nil, err
	}

	switch env.Type {
	case "item.completed":
		if env.Item == nil {
			return nil, nil
		}
		// 只把面向用户的 agent_message 当作回复；
		// reasoning / mcp_tool_call 等不产生 delta。
		if env.Item.Type == "agent_message" && env.Item.Text != "" {
			return []core.ChatEvent{{
				Type: core.ChatEventDelta,
				Text: env.Item.Text,
			}}, nil
		}
		return nil, nil

	case "turn.completed":
		return []core.ChatEvent{{
			Type:       core.ChatEventDone,
			StopReason: core.StopEndTurn,
		}}, nil

	case "error":
		msg := env.Message
		if env.Error != nil && env.Error.Message != "" {
			msg = env.Error.Message
		}
		if msg == "" {
			msg = "codex reported an unspecified error"
		}
		return []core.ChatEvent{{
			Type:    core.ChatEventError,
			Message: msg,
		}}, nil
	}
	return nil, nil
}

func (codexParser) SessionID(line []byte) string {
	var env codexEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return ""
	}
	if env.Type == "thread.started" {
		return env.ThreadID
	}
	return ""
}

var _ Parser = codexParser{}
