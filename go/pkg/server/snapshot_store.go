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

// put 写入快照；若已有更新的 (epoch, rev) 则忽略本次写入，返回是否写入。
//
// 比较采用字典序：epoch 高者更新（页面重新挂载）；epoch 相同才比 rev。
// 这样 SPA 重新 mount 后 rev 从 0 重数也能立即生效。
func (s *snapshotStore) put(pageID string, snap *SnapshotWire) bool {
	if pageID == "" || snap == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.byPage[pageID]; ok && !newerSnapshot(snap, existing) {
		return false
	}
	s.byPage[pageID] = snap
	return true
}

// newerSnapshot 判断 candidate 是否比 existing 更新。
func newerSnapshot(candidate, existing *SnapshotWire) bool {
	if candidate.Epoch != existing.Epoch {
		return candidate.Epoch > existing.Epoch
	}
	return candidate.Rev > existing.Rev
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
