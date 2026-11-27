package server

// handleSnapshotUpdate 处理浏览器上报的页面快照。
//
// 快照存入 Hub 的 snapshotStore，并把页面标记为会话内活跃页。
// rev 单调递增，旧快照会被丢弃。
func (h *WSHandler) handleSnapshotUpdate(c *conn, in *Inbound) bool {
	_, pageID, _, _ := c.meta()
	if pageID == "" {
		return true
	}
	if in.Snapshot != nil {
		if h.hub.snapshots.put(pageID, in.Snapshot) {
			h.hub.metrics.SnapshotsAccepted.Add(1)
		} else {
			h.hub.metrics.SnapshotsDropped.Add(1)
		}
	}
	h.hub.touchPage(pageID)
	return true
}
