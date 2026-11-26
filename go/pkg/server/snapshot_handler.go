package server

// handleSnapshotUpdate 处理浏览器上报的页面快照。
//
// M1 阶段只把页面标记为活跃；M2 会在此处缓存快照并触发工具表刷新。
func (h *WSHandler) handleSnapshotUpdate(c *conn, in *Inbound) bool {
	h.hub.touchPage(c.pageID)
	return true
}
