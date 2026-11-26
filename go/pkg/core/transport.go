package core

import "encoding/json"

// InvokeRequest 是一次页面工具调用的下发载荷。
type InvokeRequest struct {
	InvokeID    string
	PageID      string
	Name        string
	Args        json.RawMessage
	Credentials *Credentials
	TimeoutMs   int
}

// Transport 把工具调用下发到目标页面。由 server 层实现（WebSocket）。
type Transport interface {
	Send(pageID string, req InvokeRequest) error
}
