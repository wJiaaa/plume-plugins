// pool_routing.go 实现共享 ACP 连接池的严格单播事件路由、回放期 _meta.isReplay 与 usage_update 合并、
// 回合外 idle 残余过滤、创建窗口受控 earlyUpdateBuffer 以及子会话权限/征询对父回合取消上下文的联动绑定。
package acpkit

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

func (s *serverState) purgeChildrenForParentLocked(parentID string) {
	for cid, route := range s.childToParent {
		if route.parentSessionID == parentID {
			delete(s.childToParent, cid)
		}
	}
}

func (s *serverState) markSessionClosedLocked(sessionID string) {
	if sessionID == "" {
		return
	}
	if s.closedSet == nil {
		s.closedSet = make(map[string]struct{})
	}
	if _, exists := s.closedSet[sessionID]; exists {
		return
	}
	if len(s.closedOrder) >= maxTrackedClosedIDs {
		evict := s.closedOrder[0]
		s.closedOrder = s.closedOrder[1:]
		delete(s.closedSet, evict)
	}
	s.closedSet[sessionID] = struct{}{}
	s.closedOrder = append(s.closedOrder, sessionID)
}

func (s *serverState) clearSessionClosedLocked(sessionID string) {
	if sessionID == "" || len(s.closedSet) == 0 {
		return
	}
	if _, exists := s.closedSet[sessionID]; !exists {
		return
	}
	delete(s.closedSet, sessionID)
	for i, id := range s.closedOrder {
		if id == sessionID {
			s.closedOrder = append(s.closedOrder[:i], s.closedOrder[i+1:]...)
			break
		}
	}
}

func (s *serverState) isRecentlyClosedLocked(sessionID string) bool {
	if sessionID == "" {
		return false
	}
	_, ok := s.closedSet[sessionID]
	return ok
}

func (s *serverState) cleanupClosedSession(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	var release func()
	s.mu.Lock()
	if slot := s.sessions[sid]; slot != nil {
		release = slot.releaseLease
		delete(s.sessions, sid)
	}
	s.purgeChildrenForParentLocked(sid)
	s.early.drop(sid)
	s.markSessionClosedLocked(sid)
	s.mu.Unlock()
	if release != nil {
		release()
	}
}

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
	clear(s.sessions)
	clear(s.childToParent)
	clear(s.closedSet)
	s.closedOrder = nil
	s.early.clear()
	s.mu.Unlock()
	for _, fn := range cbs {
		fn(info)
	}
}

func (s *serverState) prepareEarlyUpdatesLocked(slot *sessionSlot, early []taggedSessionUpdate) []taggedSessionUpdate {
	out := make([]taggedSessionUpdate, 0, len(early))
	for _, item := range early {
		item.replaying = slot.phase == SessionPhaseReplaying || IsMarkedReplayUpdate(item.update)
		item.idle = slot.phase == SessionPhaseIdle
		if slot.phase == SessionPhaseReplaying && isUsageSessionUpdate(item.update) {
			slot.replayedUsage = item.update
			continue
		}
		out = append(out, item)
	}
	return out
}

func (s *serverState) setSlotPhase(sessionID string, slot *sessionSlot, next SessionPhase) {
	if next == "" {
		next = SessionPhaseLive
	}
	var flushUsage RawSessionUpdate
	var fn func(RawSessionUpdate)

	s.mu.Lock()
	if s.sessions[sessionID] == slot {
		prev := slot.phase
		slot.phase = next
		if prev == SessionPhaseReplaying && next == SessionPhaseLive && slot.replayedUsage != nil {
			usage := slot.replayedUsage
			slot.replayedUsage = nil
			if slot.draining {
				slot.pending = append(slot.pending, taggedSessionUpdate{update: usage})
			} else {
				flushUsage = usage
				fn = slot.handlers.OnSessionUpdate
			}
		}
	}
	s.mu.Unlock()

	if flushUsage != nil && fn != nil {
		fn(flushUsage)
	}
}

func (s *serverState) dispatchSessionUpdate(sessionID string, update RawSessionUpdate) {
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	if slot := s.sessions[sessionID]; slot != nil {
		markedReplay := IsMarkedReplayUpdate(update)
		inReplayPhase := slot.phase == SessionPhaseReplaying
		// 回放期多条 usage_update 合并为最新 1 条并在切回 live 时统一补发；
		// live 阶段带 _meta.isReplay==true 的迟到历史 usage_update 直接丢弃防覆盖实时用量。
		if isUsageSessionUpdate(update) {
			if inReplayPhase {
				slot.replayedUsage = update
				s.mu.Unlock()
				return
			}
			if markedReplay {
				s.mu.Unlock()
				return
			}
		}
		// 入队/接收当下按会话当前阶段及 _meta.isReplay 打标，确保回放/空闲与实时阶段边界精确无竞态串扰。
		tagged := taggedSessionUpdate{
			update:    update,
			replaying: inReplayPhase || markedReplay,
			idle:      slot.phase == SessionPhaseIdle,
		}
		if slot.draining {
			slot.pending = append(slot.pending, tagged)
			s.mu.Unlock()
			return
		}
		fn := slot.handlers.OnSessionUpdate
		s.mu.Unlock()
		deliverTaggedSessionUpdate(fn, tagged)
		return
	}
	if route, isChild := s.childToParent[sessionID]; isChild {
		if IsMarkedReplayUpdate(update) && (IsReplayFilteredUpdate(update) || isUsageSessionUpdate(update)) {
			s.mu.Unlock()
			return
		}
		var childFn func(string, string, RawSessionUpdate)
		if parentSlot := s.sessions[route.parentSessionID]; parentSlot != nil {
			childFn = parentSlot.handlers.OnChildSessionUpdate
		}
		s.mu.Unlock()
		if childFn != nil {
			childFn(sessionID, route.label, update)
		}
		return
	}
	// 创建窗口约束：已注销/关闭会话在无在途建连/恢复窗口时直接丢弃，严禁残余尾帧泄漏进 earlyUpdateBuffer。
	if sessionID != "" && (s.inFlightCreates > 0 || !s.isRecentlyClosedLocked(sessionID)) {
		now := time.Now()
		s.early.push(sessionID, taggedSessionUpdate{
			update:    update,
			replaying: IsMarkedReplayUpdate(update),
			createdAt: now,
		}, now)
	}
	s.mu.Unlock()
}

func (s *serverState) dispatchPermission(ctx context.Context, req PermissionRequest) PermissionOutcome {
	s.mu.Lock()
	var fn func(context.Context, PermissionRequest) PermissionOutcome
	var route RouteContext
	hasRoute := false
	if slot := s.sessions[req.SessionID]; slot != nil {
		fn = slot.handlers.OnPermission
	} else if cr, ok := s.childToParent[req.SessionID]; ok {
		if parentSlot := s.sessions[cr.parentSessionID]; parentSlot != nil {
			fn = parentSlot.handlers.OnPermission
			route = RouteContext{ParentSessionID: cr.parentSessionID, SubagentID: req.SessionID, SubagentLabel: cr.label}
			hasRoute = true
		}
	}
	s.mu.Unlock()
	if fn == nil {
		return PermissionOutcome{Outcome: "cancelled"}
	}
	if hasRoute {
		if s.conn != nil {
			boundCtx, release, rejecting := s.conn.bindTurnContext(ctx, route.ParentSessionID)
			if rejecting {
				return PermissionOutcome{Outcome: "cancelled"}
			}
			defer release()
			ctx = boundCtx
		}
		ctx = WithRouteContext(ctx, route)
		req.Meta = attachSubagentMeta(req.Meta, route.SubagentID, route.SubagentLabel)
	}
	return fn(ctx, req)
}

func (s *serverState) dispatchElicitation(ctx context.Context, req ElicitationRequest) ElicitationResult {
	// 会话建立前带 requestId 的认证期征询直接交由 Connection.ElicitationRouter 请求作用域路由，
	// 避免用户主动 cancel 时误回落到无关活跃会话导致二次弹窗。
	if req.SessionID == "" && req.RequestID != "" && s.conn != nil && s.conn.ElicitationRouter() != nil {
		return s.conn.ElicitationRouter().Dispatch(ctx, req)
	}

	s.mu.Lock()
	var fn func(context.Context, ElicitationRequest) ElicitationResult
	var route RouteContext
	hasRoute := false
	if slot := s.sessions[req.SessionID]; slot != nil {
		fn = slot.handlers.OnElicitation
	} else if cr, ok := s.childToParent[req.SessionID]; ok {
		if parentSlot := s.sessions[cr.parentSessionID]; parentSlot != nil {
			fn = parentSlot.handlers.OnElicitation
			route = RouteContext{ParentSessionID: cr.parentSessionID, SubagentID: req.SessionID, SubagentLabel: cr.label}
			hasRoute = true
		}
	} else if req.SessionID == "" && len(s.sessions) == 1 {
		for _, only := range s.sessions {
			fn = only.handlers.OnElicitation
		}
	}
	s.mu.Unlock()

	if fn != nil {
		if hasRoute {
			if s.conn != nil {
				boundCtx, release, rejecting := s.conn.bindTurnContext(ctx, route.ParentSessionID)
				if rejecting {
					return ElicitationResult{Action: "cancel"}
				}
				defer release()
				ctx = boundCtx
			}
			ctx = WithRouteContext(ctx, route)
			req.Meta = attachSubagentMeta(req.Meta, route.SubagentID, route.SubagentLabel)
		}
		if s.conn != nil && s.conn.ElicitationRouter() != nil {
			return s.conn.ElicitationRouter().Track(ctx, req, fn)
		}
		return fn(ctx, req)
	}
	if s.conn != nil && s.conn.ElicitationRouter() != nil {
		return s.conn.ElicitationRouter().Dispatch(ctx, req)
	}
	return ElicitationResult{Action: "cancel"}
}

func (s *serverState) dispatchElicitationComplete(notif ElicitationCompleteNotification) {
	s.mu.Lock()
	cbs := make([]func(ElicitationCompleteNotification), 0, len(s.sessions))
	for _, slot := range s.sessions {
		if slot.handlers.OnElicitationComplete != nil {
			cbs = append(cbs, slot.handlers.OnElicitationComplete)
		}
	}
	s.mu.Unlock()
	for _, fn := range cbs {
		fn(notif)
	}
}

// dispatchNotification 严格按 rootSessionId -> parentSessionId -> sessionId（含 childToParent 回落）单播投递通知，
// 严禁向共享池内其他会话广播。
func (s *serverState) dispatchNotification(method string, params json.RawMessage) {
	var obj map[string]any
	if len(params) == 0 || json.Unmarshal(params, &obj) != nil {
		return
	}
	target := firstStringMap(obj, "rootSessionId", "parentSessionId", "sessionId")
	if target == "" {
		return
	}
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	var fn func(string, json.RawMessage)
	if slot := s.sessions[target]; slot != nil {
		fn = slot.handlers.OnNotification
	} else if cr, ok := s.childToParent[target]; ok {
		if parentSlot := s.sessions[cr.parentSessionID]; parentSlot != nil {
			fn = parentSlot.handlers.OnNotification
		}
	}
	s.mu.Unlock()
	if fn != nil {
		fn(method, params)
	}
}

func (s *serverState) dispatchOversizedToolCall(sessionID, toolCallID string) {
	if toolCallID == "" {
		return
	}
	s.mu.Lock()
	if s.retired {
		s.mu.Unlock()
		return
	}
	var fn func(string)
	if slot := s.sessions[sessionID]; slot != nil {
		fn = slot.handlers.OnOversizedToolCall
	} else if cr, ok := s.childToParent[sessionID]; ok {
		if parentSlot := s.sessions[cr.parentSessionID]; parentSlot != nil {
			fn = parentSlot.handlers.OnOversizedToolCall
		}
	} else if sessionID == "" && len(s.sessions) == 1 {
		for _, only := range s.sessions {
			fn = only.handlers.OnOversizedToolCall
		}
	}
	s.mu.Unlock()
	if fn != nil {
		fn(toolCallID)
	}
}

func (s *serverState) drainSlotUpdates(slot *sessionSlot, batch []taggedSessionUpdate) {
	fn := slot.handlers.OnSessionUpdate
	for {
		for _, item := range batch {
			deliverTaggedSessionUpdate(fn, item)
		}
		s.mu.Lock()
		if len(slot.pending) == 0 || s.retired {
			slot.pending = nil
			slot.draining = false
			s.mu.Unlock()
			return
		}
		batch = slot.pending
		slot.pending = nil
		s.mu.Unlock()
	}
}
