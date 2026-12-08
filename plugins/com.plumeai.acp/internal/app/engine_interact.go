// engine_interact.go 实现回合内反向交互桥接：
// 统一委托 acpkit.BridgePermission 与 acpkit.BridgeElicitation 桥接审批卡与表单提问卡，并处理 plan 更新。
package app

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (s *turnStreamState) interactionContext(ctx context.Context) (context.Context, func()) {
	if ctx == nil {
		ctx = context.Background()
	}
	ictx, cancel := context.WithCancel(ctx)
	var stopInteract, stopTurn func() bool
	if s.interactCtx != nil {
		stopInteract = context.AfterFunc(s.interactCtx, cancel)
	}
	if s.ctx != nil && s.ctx != s.interactCtx {
		stopTurn = context.AfterFunc(s.ctx, cancel)
	}
	return ictx, func() {
		if stopInteract != nil {
			stopInteract()
		}
		if stopTurn != nil {
			stopTurn()
		}
		cancel()
	}
}

func (s *turnStreamState) isTurnCancelled() bool {
	if s.cancelCheck != nil && s.cancelCheck() {
		return true
	}
	if s.interactCtx != nil && s.interactCtx.Err() != nil {
		return true
	}
	return s.ctx != nil && s.ctx.Err() != nil
}

func (s *turnStreamState) handlePermission(ctx context.Context, req acpkit.PermissionRequest) acpkit.PermissionOutcome {
	if s.isTurnCancelled() || (ctx != nil && ctx.Err() != nil) {
		return acpkit.PermissionOutcome{Outcome: "cancelled"}
	}
	ictx, cleanup := s.interactionContext(ctx)
	defer cleanup()

	evalCtx := s.evalCtx
	evalCtx.Evaluate = antigravity.EvaluatePermission
	evalCtx.WarningText = func(r acpkit.PermissionRequest) string {
		return antigravity.RedactVerificationTokens(antigravity.ExtractSecurityWarningText(r))
	}
	out := acpkit.BridgePermission(ictx, s.run, req, evalCtx)
	if s.isTurnCancelled() {
		return acpkit.PermissionOutcome{Outcome: "cancelled"}
	}
	return out
}

func (s *turnStreamState) handleElicitation(ctx context.Context, req acpkit.ElicitationRequest) acpkit.ElicitationResult {
	if s.isTurnCancelled() || (ctx != nil && ctx.Err() != nil) {
		return acpkit.ElicitationResult{Action: "cancel"}
	}
	ictx, cleanup := s.interactionContext(ctx)
	defer cleanup()

	res := acpkit.BridgeElicitation(ictx, s.run, req)
	if s.isTurnCancelled() {
		return acpkit.ElicitationResult{Action: "cancel"}
	}
	return res
}

func (s *turnStreamState) handlePlanUpdate(upd acpkit.RawSessionUpdate, removed bool) {
	var todos []map[string]any
	if removed {
		todos = []map[string]any{}
	} else {
		for _, k := range []string{"entries", "steps", "items", "todos"} {
			if raw, exists := upd[k]; exists {
				if parsed := antigravity.ConvertStepsToTodos(raw); len(parsed) > 0 {
					todos = parsed
					break
				}
			}
		}
		if len(todos) == 0 {
			return
		}
	}
	s.mu.Lock()
	s.planSeq++
	callID := fmt.Sprintf("plan-%d", s.planSeq)
	s.mu.Unlock()
	rawIn, _ := json.Marshal(map[string]any{"todos": todos})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: callID, ToolName: "todo_write"})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: callID, ToolName: "todo_write", ToolInput: rawIn})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_done", ToolCallID: callID, ToolName: "todo_write", ToolInput: rawIn})
}
