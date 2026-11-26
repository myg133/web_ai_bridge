package server

import "sync"

// snapshotStore 缓存每个页面最近一次上报的快照。
//
// 只保留 rev 单调递增的快照：乱序到达的旧快照会被丢弃。
type snapshotStore struct {
	mu     sync.RWMutex
	byPage map[string]*SnapshotWire
}

func newSnapshotStore() *snapshotStore {
	return &snapshotStore{byPage: map[string]*SnapshotWire{}}
}

// put 写入快照；若已有更新的 rev 则忽略本次写入，返回是否写入。
func (s *snapshotStore) put(pageID string, snap *SnapshotWire) bool {
	if pageID == "" || snap == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.byPage[pageID]; ok && existing.Rev >= snap.Rev {
		return false
	}
	s.byPage[pageID] = snap
	return true
}

// get 返回页面的最新快照。
func (s *snapshotStore) get(pageID string) (*SnapshotWire, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap, ok := s.byPage[pageID]
	return snap, ok
}

// remove 丢弃页面的快照。
func (s *snapshotStore) remove(pageID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byPage, pageID)
}
