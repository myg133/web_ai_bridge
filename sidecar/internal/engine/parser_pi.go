package engine

import (
	"encoding/json"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// piParser 解析 `pi --print --mode json` 的 JSONL 输出。
//
// 实测样本见 testdata/pi_sample.jsonl。关键事件：
//
//	{"type":"session","id":"uuid"}                         → 会话 id
//	{"type":"message_update","assistantMessageEvent":
//	    {"type":"text_delta","delta":"字"}}                 → 逐字增量
//	{"type":"agent_settled","aborted":bool}                → 结束
//
// 注意：pi 有 token 级增量，而 codex 没有。前端不应假设一定是逐字。
type piParser struct{}

type piEnvelope struct {
	Type string `json:"type"`
	ID   string `json:"id"`

	AssistantMessageEvent *struct {
		Type  string `json:"type"`
		Delta string `json:"delta"`
	} `json:"assistantMessageEvent"`

	Aborted bool `json:"aborted"`
}

func (piParser) Parse(line []byte) ([]core.ChatEvent, error) {
	var env piEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return nil, err
	}

	switch env.Type {
	case "message_update":
		if env.AssistantMessageEvent != nil &&
			env.AssistantMessageEvent.Type == "text_delta" &&
			env.AssistantMessageEvent.Delta != "" {
			return []core.ChatEvent{{
				Type: core.ChatEventDelta,
				Text: env.AssistantMessageEvent.Delta,
			}}, nil
		}
		return nil, nil

	case "agent_settled":
		reason := core.StopEndTurn
		if env.Aborted {
			reason = core.StopCancelled
		}
		return []core.ChatEvent{{Type: core.ChatEventDone, StopReason: reason}}, nil

	case "agent_end":
		// agent_end 之后还有 agent_settled；这里不产出 done，
		// 避免一个回合出现两个终态事件。
		return nil, nil
	}
	return nil, nil
}

func (piParser) SessionID(line []byte) string {
	var env piEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return ""
	}
	if env.Type == "session" {
		return env.ID
	}
	return ""
}

var _ Parser = piParser{}
