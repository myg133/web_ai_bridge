package engine

import (
	"bytes"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// rawTextParser 是兜底实现：每一行非空文本都作为一个 delta。
//
// 适用于「只输出纯文本」的 agent。不做 JSON 解析。
type rawTextParser struct{}

func (rawTextParser) Parse(line []byte) ([]core.ChatEvent, error) {
	text := bytes.TrimSpace(line)
	if len(text) == 0 {
		return nil, nil
	}
	return []core.ChatEvent{{Type: core.ChatEventDelta, Text: string(text)}}, nil
}

func (rawTextParser) SessionID([]byte) string { return "" }

var _ Parser = rawTextParser{}
