package server

// handleSnapshotUpdate 处理浏览器上报的页面快照。
//
// 快照存入 Hub 的 snapshotStore，并把页面标记为会话内活跃页。
// rev 单调递增，旧快照会被丢弃。
func (h *WSHandler) handleSnapshotUpdate(c *conn, in *Inbound) bool {
	if c.pageID == "" {
		return true
	}
	if in.Snapshot != nil {
		h.hub.snapshots.put(c.pageID, in.Snapshot)
	}
	h.hub.touchPage(c.pageID)
	return true
}
