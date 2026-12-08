// pool_routing.go 实现共享 ACP 服务器按 sessionId 的多路入站路由与建连期有界早期 session/update FIFO 回放。
package acpkit

import (
	"context"
	"encoding/json"
)

func (s *serverState) markRetiredAndNotify(info CloseInfo) {
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	s.retired = true
	cbs := make([]func(CloseInfo), 0, len(s.sessions))
	for _, slot := range s.sessions {
		if slot.handlers.OnClose != nil {
			cbs = append(cbs, slot.handlers.OnClose)
		}
	}
	s.sessions = make(map[string]*sessionSlot)
	s.earlyUpdates = nil
	s.earlyOrder = nil
	s.mu.Unlock()
	for _, fn := range cbs {
		fn(info)
	}
}

func (s *serverState) dispatchSessionUpdate(sessionID string, update RawSessionUpdate) {
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	slot := s.sessions[sessionID]
	if slot == nil {
		if sessionID != "" {
			s.bufferEarlyUpdateLocked(sessionID, update)
		}
		s.mu.Unlock()
		return
	}
	if slot.replaying {
		slot.pending = append(slot.pending, update)
		s.mu.Unlock()
		return
	}
	fn := slot.handlers.OnSessionUpdate
	s.mu.Unlock()
	if fn != nil {
		fn(update)
	}
}

func (s *serverState) dispatchPermission(ctx context.Context, req PermissionRequest) PermissionOutcome {
	s.mu.Lock()
	slot := s.sessions[req.SessionID]
	var fn func(context.Context, PermissionRequest) PermissionOutcome
	if slot != nil {
		fn = slot.handlers.OnPermission
	}
	s.mu.Unlock()
	if fn == nil {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	return fn(ctx, req)
}

func (s *serverState) dispatchElicitation(ctx context.Context, req ElicitationRequest) ElicitationResult {
	s.mu.Lock()
	slot := s.sessions[req.SessionID]
	var fn func(context.Context, ElicitationRequest) ElicitationResult
	if slot != nil {
		fn = slot.handlers.OnElicitation
	} else if req.SessionID == "" && len(s.sessions) == 1 {
		for _, only := range s.sessions {
			fn = only.handlers.OnElicitation
		}
	}
	s.mu.Unlock()
	if fn == nil {
		return ElicitationResult{Action: "cancel"}
	}
	return fn(ctx, req)
}

func (s *serverState) dispatchNotification(method string, params json.RawMessage) {
	s.mu.Lock()
	cbs := make([]func(string, json.RawMessage), 0, len(s.sessions))
	for _, slot := range s.sessions {
		if slot.handlers.OnNotification != nil {
			cbs = append(cbs, slot.handlers.OnNotification)
		}
	}
	s.mu.Unlock()
	for _, fn := range cbs {
		fn(method, params)
	}
}

func (s *serverState) bufferEarlyUpdateLocked(sessionID string, update RawSessionUpdate) {
	if s.earlyUpdates == nil {
		s.earlyUpdates = make(map[string][]RawSessionUpdate)
	}
	list, exists := s.earlyUpdates[sessionID]
	if !exists {
		for len(s.earlyOrder) >= maxEarlyBufferedSessions {
			evict := s.earlyOrder[0]
			s.earlyOrder = s.earlyOrder[1:]
			delete(s.earlyUpdates, evict)
		}
		s.earlyOrder = append(s.earlyOrder, sessionID)
	}
	if len(list) >= maxEarlyUpdatesPerSession {
		return
	}
	s.earlyUpdates[sessionID] = append(list, update)
}

func (s *serverState) popEarlyUpdatesLocked(sessionID string) []RawSessionUpdate {
	list := s.earlyUpdates[sessionID]
	if len(list) == 0 {
		return nil
	}
	delete(s.earlyUpdates, sessionID)
	for i, id := range s.earlyOrder {
		if id == sessionID {
			s.earlyOrder = append(s.earlyOrder[:i], s.earlyOrder[i+1:]...)
			break
		}
	}
	return list
}

func (s *serverState) replaySlotUpdates(slot *sessionSlot, batch []RawSessionUpdate) {
	fn := slot.handlers.OnSessionUpdate
	for {
		if fn != nil {
			for _, upd := range batch {
				fn(upd)
			}
		}
		s.mu.Lock()
		if len(slot.pending) == 0 || s.retired {
			slot.pending = nil
			slot.replaying = false
			s.mu.Unlock()
			return
		}
		batch = slot.pending
		slot.pending = nil
		s.mu.Unlock()
	}
}
