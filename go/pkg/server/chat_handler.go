package server

// handleChat 处理 chat.message / chat.cancel。
//
// M1 阶段显式忽略（不中断连接）；M3 接入 ChatRelay 后在此处实现对话回合。
func (h *WSHandler) handleChat(c *conn, in *Inbound) bool {
	h.log.Debug("chat message ignored (M3)", "type", in.Type)
	return true
}
