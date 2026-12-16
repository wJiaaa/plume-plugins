// engine_interact.go 实现回合内反向交互桥接：
// 统一委托 acpkit.BridgePermission 与 acpkit.BridgeElicitation 桥接宿主审批卡、表单征询与 Qwen user_question，
// 并接入 acpkit.ExtractPlanUpdate（items/markdown/file 与严格 5 态稳定 ID todo_write）。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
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
	s.mu.Lock()
	s.pendingPermissions++
	s.mu.Unlock()
	s.touchActivity()
	defer func() {
		s.mu.Lock()
		if s.pendingPermissions > 0 {
			s.pendingPermissions--
		}
		s.mu.Unlock()
		s.touchActivity()
	}()

	ictx, cleanup := s.interactionContext(ctx)
	defer cleanup()

	bridgeCtx := s.snapshotApprovalCtx()
	bridgeCtx.Dialect = s.preset.Dialect
	bridgeCtx.Tracker = s.tracker
	bridgeCtx.IsUnreadableToolCall = s.isOversizedToolCall
	bridgeCtx.WarningText = func(r acpkit.PermissionRequest) string {
		return antigravity.RedactVerificationTokens(antigravity.ExtractSecurityWarningText(r))
	}
	if s.preset.ID == presets.EngineQwen {
		bridgeCtx.CustomInteractionHandler = presets.HandleQwenUserQuestion
	}

	out := acpkit.BridgePermission(ictx, s.run, req, bridgeCtx)
	if s.isTurnCancelled() {
		return acpkit.PermissionOutcome{Outcome: "cancelled"}
	}
	return out
}

func (s *turnStreamState) handleElicitation(ctx context.Context, req acpkit.ElicitationRequest) acpkit.ElicitationResult {
	if s.isTurnCancelled() || (ctx != nil && ctx.Err() != nil) {
		return acpkit.ElicitationResult{Action: "cancel"}
	}
	s.mu.Lock()
	s.pendingElicitations++
	s.mu.Unlock()
	s.touchActivity()
	defer func() {
		s.mu.Lock()
		if s.pendingElicitations > 0 {
			s.pendingElicitations--
		}
		s.mu.Unlock()
		s.touchActivity()
	}()

	ictx, cleanup := s.interactionContext(ctx)
	defer cleanup()

	res := acpkit.BridgeElicitation(ictx, s.run, req)
	if s.isTurnCancelled() {
		return acpkit.ElicitationResult{Action: "cancel"}
	}
	return res
}

func (s *turnStreamState) handlePlanUpdate(upd acpkit.RawSessionUpdate, removed bool) {
	if plan, ok := acpkit.ExtractPlanUpdate(upd); ok {
		if plan.Removed || removed {
			s.emitPlanTodoCard([]map[string]any{})
			return
		}
		if len(plan.Entries) > 0 {
			if todos := antigravity.ConvertPlanEntriesToTodos(plan.Entries); len(todos) > 0 {
				s.emitPlanTodoCard(todos)
				return
			}
		}
		switch strings.ToLower(strings.TrimSpace(plan.Type)) {
		case "markdown":
			if content := strings.TrimSpace(plan.Content); content != "" {
				s.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: content})
				return
			}
		case "file":
			if uri := strings.TrimSpace(plan.URI); uri != "" {
				s.emit(pluginapi.EngineTurnEvent{Kind: "warning", Text: "Plan file: " + antigravity.NormalizeFileURIPath(uri)})
				return
			}
		}
	}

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
	s.emitPlanTodoCard(todos)
}

func (s *turnStreamState) emitPlanTodoCard(todos []map[string]any) {
	s.mu.Lock()
	s.planSeq++
	callID := fmt.Sprintf("plan-%d", s.planSeq)
	s.mu.Unlock()
	rawIn, _ := json.Marshal(map[string]any{"todos": todos})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: callID, ToolName: "todo_write"})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: callID, ToolName: "todo_write", ToolInput: rawIn})
	s.emit(pluginapi.EngineTurnEvent{Kind: "tool_done", ToolCallID: callID, ToolName: "todo_write", ToolInput: rawIn})
}
