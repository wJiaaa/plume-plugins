// pool_early.go 实现共享连接池建连期的有界早期 session/update 缓冲与严格 FIFO 回放，
// 防止 session/new 返回前到达的 available_commands_update 与 usage_update 丢失或乱序。
package acp

const (
	maxEarlyBufferedSessions  = 16
	maxEarlyUpdatesPerSession = 64
)

type sessionSlot struct {
	handlers  SessionHandlers
	replaying bool
	pending   []RawSessionUpdate
}

func bufferEarlyUpdateLocked(rec *serverRecord, sessionID string, update RawSessionUpdate) {
	if rec.earlyUpdates == nil {
		rec.earlyUpdates = make(map[string][]RawSessionUpdate)
	}
	list, exists := rec.earlyUpdates[sessionID]
	if !exists {
		for len(rec.earlyOrder) >= maxEarlyBufferedSessions {
			evict := rec.earlyOrder[0]
			rec.earlyOrder = rec.earlyOrder[1:]
			delete(rec.earlyUpdates, evict)
		}
		rec.earlyOrder = append(rec.earlyOrder, sessionID)
	}
	if len(list) >= maxEarlyUpdatesPerSession {
		return
	}
	rec.earlyUpdates[sessionID] = append(list, update)
}

func popEarlyUpdatesLocked(rec *serverRecord, sessionID string) []RawSessionUpdate {
	list := rec.earlyUpdates[sessionID]
	if len(list) == 0 {
		return nil
	}
	delete(rec.earlyUpdates, sessionID)
	for i, id := range rec.earlyOrder {
		if id == sessionID {
			rec.earlyOrder = append(rec.earlyOrder[:i], rec.earlyOrder[i+1:]...)
			break
		}
	}
	return list
}

func replaySessionSlotUpdates(rec *serverRecord, slot *sessionSlot, batch []RawSessionUpdate) {
	fn := slot.handlers.OnSessionUpdate
	for {
		if fn != nil {
			for _, upd := range batch {
				fn(upd)
			}
		}
		rec.mu.Lock()
		if len(slot.pending) == 0 || rec.retired {
			slot.pending = nil
			slot.replaying = false
			rec.mu.Unlock()
			return
		}
		batch = slot.pending
		slot.pending = nil
		rec.mu.Unlock()
	}
}
