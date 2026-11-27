package server

import (
	"encoding/json"

	"github.com/aibridge/ai-bridge/go/pkg/core"
)

// MCPProtocolVersion 是本框架实现的 MCP 协议版本。
const MCPProtocolVersion = "2025-06-18"

// listPagesToolName 是框架内置的会话级工具。
const listPagesToolName = "list_pages"

// mcpTool 是 tools/list 中的一个工具。
type mcpTool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations *mcpAnnotations `json:"annotations,omitempty"`
}

type mcpAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint,omitempty"`
	DestructiveHint bool `json:"destructiveHint,omitempty"`
	IdempotentHint  bool `json:"idempotentHint,omitempty"`
}

// mcpContent 是 tools/call 返回的内容块。
type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// mcpCallResult 是 tools/call 的结果。
type mcpCallResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

// toMCPTools 把暴露给模型的工具渲染为 MCP 工具描述。
func toMCPTools(tools []core.ExposedTool) []mcpTool {
	out := make([]mcpTool, 0, len(tools))
	for _, t := range tools {
		mt := mcpTool{
			Name:        t.ToolName,
			Title:       t.Spec.Title,
			Description: t.Description,
			InputSchema: t.Spec.InputSchema,
		}
		if mt.InputSchema == nil {
			mt.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		if t.Spec.Annotations != nil {
			mt.Annotations = &mcpAnnotations{
				ReadOnlyHint:    t.Spec.Annotations.ReadOnlyHint,
				DestructiveHint: t.Spec.Annotations.DestructiveHint,
				IdempotentHint:  t.Spec.Annotations.IdempotentHint,
			}
		}
		out = append(out, mt)
	}
	return out
}

// toMCPResult 把内部 ToolResult 映射为 MCP 调用结果。
func toMCPResult(res core.ToolResult) mcpCallResult {
	if !res.OK {
		payload := map[string]any{}
		if res.Error != nil {
			payload["code"] = res.Error.Code
			payload["message"] = res.Error.Message
			payload["retriable"] = res.Error.Retriable
		}
		return mcpCallResult{
			IsError: true,
			Content: []mcpContent{{Type: "text", Text: mustJSON(payload)}},
		}
	}
	content := []mcpContent{{Type: "text", Text: mustJSON(res.Data)}}
	if res.UI != nil {
		content = append(content, mcpContent{Type: "text", Text: mustJSON(map[string]any{
			"ui": map[string]any{"kind": res.UI.Kind, "payload": res.UI.Payload},
		})})
	}
	return mcpCallResult{Content: content}
}

// listPagesResult 构造 list_pages 的返回数据。
//
// 关键：toolNames 必须与 tools/list 完全一致 —— 只列**当前信任度允许**的工具。
// 若这里列出全部注册工具，模型会以为能调用实际不可用的工具
// （例如被信任度过滤掉的 click），从而做出错误判断。
func listPagesResult(hub *Hub, sessionID string) []map[string]any {
	sess, ok := hub.Session(sessionID)
	if !ok {
		return nil
	}
	active := hub.ActivePageOfSession(sessionID)

	// 用 Catalog.Expose 得到「模型真正可见」的工具，再按页分组。
	// 这是唯一与 tools/list 同源的来源。
	visible := map[string][]string{}
	for _, et := range hub.Catalog().Expose(sess) {
		if et.Scope == core.ScopePage && et.PageID != "" && et.Spec != nil {
			visible[et.PageID] = append(visible[et.PageID], et.Spec.Name)
		}
	}

	out := []map[string]any{}
	for _, pid := range hub.PagesOfSession(sessionID) {
		names := visible[pid]
		if names == nil {
			names = []string{}
		}
		out = append(out, map[string]any{
			"pageId":    pid,
			"label":     hub.LabelOfPage(pid),
			"route":     pageRoute(hub, pid),
			"active":    pid == active,
			"toolNames": names,
		})
	}
	return out
}

func pageRoute(hub *Hub, pageID string) string {
	hub.mu.RLock()
	defer hub.mu.RUnlock()
	if p, ok := hub.pages[pageID]; ok {
		return p.Page.Route
	}
	return ""
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}
