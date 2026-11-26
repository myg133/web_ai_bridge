// Package core 定义 AI-Bridge 的核心抽象：工具、会话、页面连接与工具执行器。
//
// 本包是纯逻辑层：不引入任何外部依赖，不做 IO，不感知 WebSocket 与 MCP。
// 所有 IO 边界通过本包定义的接口（Transport、PageIndex、SessionStore）倒置，
// 使核心逻辑可被完整单元测试覆盖。
package core
