package agent

import (
	"context"
	"encoding/json"
)

// Bridge 是 Agent 应用接入 AI-Bridge 的入口。
type Bridge struct {
	client *Client
}

// NewBridge 创建 Bridge。
func NewBridge(client *Client) *Bridge {
	return &Bridge{client: client}
}

// Client 暴露底层 MCP 客户端。
func (b *Bridge) Client() *Client { return b.client }

// Tools 返回当前会话可见的工具列表。
func (b *Bridge) Tools(ctx context.Context) ([]Tool, error) {
	return b.client.ListTools(ctx)
}

// CallTool 调用工具并把结果解析为 JSON。
//
// 返回值语义：
//   - err != nil          —— 传输或协议层错误
//   - raw.IsError == true —— 工具执行失败（业务错误），data 为 nil
//   - 否则                 —— data 为解析后的结果；若文本不是合法 JSON 则 data 为 nil
func (b *Bridge) CallTool(ctx context.Context, name string, args map[string]any) (data any, raw CallResult, err error) {
	res, err := b.client.CallTool(ctx, name, args)
	if err != nil {
		return nil, res, err
	}
	if res.IsError {
		return nil, res, nil
	}
	if len(res.Content) == 0 {
		return nil, res, nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(res.Content[0].Text), &decoded); err != nil {
		return nil, res, nil
	}
	return decoded, res, nil
}
