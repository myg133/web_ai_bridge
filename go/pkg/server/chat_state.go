package server

import (
	"context"
	"sync"
)

// turnState 记录一个进行中的回合，用于取消。
type turnState struct {
	turnID string
	pageID string
	cancel context.CancelFunc
}

// chatState 管理会话内进行中的回合。
//
// 同一会话同时只允许一个进行中的回合（并发回合会造成上下文错乱）。
type chatState struct {
	mu     sync.Mutex
	byTurn map[string]*turnState
	byConv map[string]*turnState // sessionID -> 当前回合
}

func newChatState() *chatState {
	return &chatState{
		byTurn: map[string]*turnState{},
		byConv: map[string]*turnState{},
	}
}

// begin 登记一个新回合。若该会话已有进行中的回合则返回 false。
func (s *chatState) begin(turnID, sessionID, pageID string, cancel context.CancelFunc) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.byConv[sessionID]; busy {
		return false
	}
	st := &turnState{turnID: turnID, pageID: pageID, cancel: cancel}
	s.byTurn[turnID] = st
	s.byConv[sessionID] = st
	return true
}

// end 结束一个回合。
func (s *chatState) end(turnID, sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byTurn, turnID)
	if cur, ok := s.byConv[sessionID]; ok && cur.turnID == turnID {
		delete(s.byConv, sessionID)
	}
}

// cancel 取消指定回合，返回是否找到。
func (s *chatState) cancel(turnID string) bool {
	s.mu.Lock()
	st, ok := s.byTurn[turnID]
	s.mu.Unlock()
	if !ok {
		return false
	}
	st.cancel()
	return true
}

// cancelSession 取消某个会话的进行中回合（会话切换时使用）。
func (s *chatState) cancelSession(sessionID string) {
	s.mu.Lock()
	st, ok := s.byConv[sessionID]
	s.mu.Unlock()
	if ok {
		st.cancel()
	}
}

// busy 返回该会话是否有进行中的回合。
func (s *chatState) busy(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.byConv[sessionID]
	return ok
}
