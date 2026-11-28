package mcpproxy

import "encoding/json"

// write 串行化写入（一条一行）。
func (r *Router) write(resp rpcResponse) {
	b, err := json.Marshal(resp)
	if err != nil {
		b, _ = json.Marshal(rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: codeInternalError, Message: "internal marshal error"},
		})
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_, _ = r.cfg.Stdout.Write(append(b, '\n'))
}

// writeRaw 原样转发（通知用）。
func (r *Router) writeRaw(payload []byte) {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_, _ = r.cfg.Stdout.Write(append(payload, '\n'))
}
