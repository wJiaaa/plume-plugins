// connection_inbound.go 实现 ACP 入站反向请求安全闸、通知分发以及 resume -> load -> new 会话建立状态机。
package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

func (c *Connection) handleInboundRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	c.mu.RLock()
	h := c.handlers
	c.mu.RUnlock()

	switch method {
	case "session/request_permission":
		var req PermissionRequest
		if len(params) == 0 || json.Unmarshal(params, &req) != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: "session/request_permission params must be an object"}
		}
		if h.OnPermission == nil {
			return map[string]any{"outcome": PermissionOutcome{Outcome: "cancelled"}}, nil
		}
		rawOutcome := h.OnPermission(ctx, req)
		return map[string]any{"outcome": normalizePermissionOutcome(req.Options, rawOutcome)}, nil

	case "elicitation/create", "session/elicitation", "_session/elicitation":
		var req ElicitationRequest
		if len(params) == 0 || json.Unmarshal(params, &req) != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: method + " params must be an object"}
		}
		if h.OnElicitation == nil {
			return ElicitationResult{Action: "cancel"}, nil
		}
		return normalizeElicitationResult(h.OnElicitation(ctx, req)), nil

	default:
		// 显式拦截 fs/*、terminal/* 及所有未声明反向调用，确保零越权回调面。
		return nil, &RPCError{Code: JSONRPCMethodNotFound, Message: "Method not found: " + method}
	}
}

func (c *Connection) handleInboundNotification(method string, params json.RawMessage) {
	c.mu.RLock()
	h := c.handlers
	c.mu.RUnlock()
	if method == "session/update" {
		var body map[string]any
		if len(params) == 0 || json.Unmarshal(params, &body) != nil {
			return
		}
		sessionID, _ := body["sessionId"].(string)
		update := body
		if nested, ok := body["update"].(map[string]any); ok {
			update = nested
		}
		if h.OnSessionUpdate != nil {
			h.OnSessionUpdate(sessionID, update)
		}
		return
	}
	if h.OnNotification != nil {
		h.OnNotification(method, params)
	}
}

// EstablishSessionInput 描述建立或恢复远端 ACP 会话的策略输入。
type EstablishSessionInput struct {
	CWD            string
	MCPServers     []HTTPMCPServer
	MCPServerKeys  []string
	MCPFingerprint string
	SystemPrompt   *SystemPromptParam
	Meta           map[string]any
	PrevState      *PersistedSessionState
	ResetSession   bool
	Timeout        time.Duration
	IsFatalAuthErr func(error) bool
}

// EstablishSessionResult 描述会话建立状态机最终结果及采用的动作（"resumed"/"loaded"/"created"）。
type EstablishSessionResult struct {
	Session SessionNewResult
	Action  string
}

// EstablishSession 按 ResetSession 与 MCP 复用规则驱动 resume -> load -> new 状态机。
func EstablishSession(ctx context.Context, conn *Connection, in EstablishSessionInput) (EstablishSessionResult, error) {
	if conn == nil {
		return EstablishSessionResult{}, errors.New("acpkit.EstablishSession requires non-nil Connection")
	}
	canonicalCWD := enginekit.CanonicalizeWorkspacePath(in.CWD)
	prevCWD := ""
	if in.PrevState != nil && strings.TrimSpace(in.PrevState.CanonicalCWD) != "" {
		prevCWD = enginekit.CanonicalizeWorkspacePath(in.PrevState.CanonicalCWD)
	}
	canReuse := !in.ResetSession &&
		in.PrevState != nil &&
		strings.TrimSpace(in.PrevState.NativeSessionID) != "" &&
		!in.PrevState.Poisoned &&
		(prevCWD == "" || prevCWD == canonicalCWD) &&
		CanReuseMCPServers(in.PrevState.MCPServerKeys, in.PrevState.MCPFingerprint, in.MCPServerKeys, in.MCPFingerprint)

	if canReuse {
		resumeParams := SessionResumeParams{
			SessionID:    in.PrevState.NativeSessionID,
			CWD:          in.CWD,
			MCPServers:   in.MCPServers,
			SystemPrompt: in.SystemPrompt,
			Meta:         in.Meta,
		}
		if conn.SupportsSessionResume() {
			res, err := conn.SessionResume(ctx, resumeParams, in.Timeout)
			if err == nil {
				if res.SessionID == "" {
					res.SessionID = in.PrevState.NativeSessionID
				}
				return EstablishSessionResult{Session: res, Action: "resumed"}, nil
			}
			if ctx.Err() != nil || (in.IsFatalAuthErr != nil && in.IsFatalAuthErr(err)) {
				return EstablishSessionResult{}, err
			}
		}
		if conn.SupportsSessionLoad() {
			res, err := conn.SessionLoad(ctx, resumeParams, in.Timeout)
			if err == nil {
				if res.SessionID == "" {
					res.SessionID = in.PrevState.NativeSessionID
				}
				return EstablishSessionResult{Session: res, Action: "loaded"}, nil
			}
			if ctx.Err() != nil || (in.IsFatalAuthErr != nil && in.IsFatalAuthErr(err)) {
				return EstablishSessionResult{}, err
			}
		}
	}

	res, err := conn.SessionNew(ctx, SessionNewParams{
		CWD:          in.CWD,
		MCPServers:   in.MCPServers,
		SystemPrompt: in.SystemPrompt,
		Meta:         in.Meta,
	}, in.Timeout)
	if err != nil {
		return EstablishSessionResult{}, err
	}
	return EstablishSessionResult{Session: res, Action: "created"}, nil
}

func normalizePermissionOutcome(options []PermissionOption, raw PermissionOutcome) PermissionOutcome {
	if raw.Outcome == "selected" && raw.OptionID != "" {
		return ValidateSelectedOption(options, raw.OptionID)
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func normalizeElicitationResult(res ElicitationResult) ElicitationResult {
	switch res.Action {
	case "accept":
		return ElicitationResult{Action: "accept", Content: res.Content}
	case "decline", "cancel":
		return ElicitationResult{Action: res.Action}
	default:
		return ElicitationResult{Action: "cancel"}
	}
}

// ApplyConfigOptionsOrdered 按 mode -> model -> other 确定性顺序下发配置项，
// 若前序变更已级联使目标项等于目标值则自动跳过冗余请求。
func (c *Connection) ApplyConfigOptionsOrdered(
	ctx context.Context,
	sessionID string,
	updates []ConfigOptionUpdate,
	current []ConfigOption,
	timeout time.Duration,
) ([]ConfigOption, error) {
	if len(updates) == 0 {
		return current, nil
	}
	ordered := append([]ConfigOptionUpdate(nil), updates...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return configOptionPriority(ordered[i].ConfigID, current) < configOptionPriority(ordered[j].ConfigID, current)
	})
	latest := append([]ConfigOption(nil), current...)
	for _, upd := range ordered {
		if upd.ConfigID == "" || upd.Value == "" {
			continue
		}
		if currentConfigValue(latest, upd.ConfigID) == upd.Value {
			continue
		}
		next, err := c.SessionSetConfigOption(ctx, sessionID, upd.ConfigID, upd.Value, timeout)
		if err != nil {
			return latest, err
		}
		if len(next) > 0 {
			latest = next
		}
	}
	return latest, nil
}

// CancelWithGrace 发送 session/cancel 并在宽限期内等待回合收敛；收敛返回 true，超时返回 false。
func (c *Connection) CancelWithGrace(ctx context.Context, sessionID string, turnDone <-chan struct{}, grace time.Duration) bool {
	if grace <= 0 {
		grace = CancelGraceDuration
	}
	cancelCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 取消通知属 best-effort，发送失败后仍按宽限等待确认回合状态。
	_ = c.SessionCancel(cancelCtx, sessionID)
	if turnDone == nil {
		return true
	}
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-turnDone:
		return true
	case <-t.C:
		return false
	case <-ctx.Done():
		select {
		case <-turnDone:
			return true
		default:
			return false
		}
	}
}

func configOptionPriority(configID string, current []ConfigOption) int {
	id := strings.ToLower(strings.TrimSpace(configID))
	cat := ""
	for _, opt := range current {
		if opt.ID == configID {
			cat = strings.ToLower(strings.TrimSpace(opt.Category))
			break
		}
	}
	if id == "mode" || cat == "mode" {
		return 0
	}
	if id == "model" || cat == "model" {
		return 1
	}
	return 2
}

func currentConfigValue(opts []ConfigOption, configID string) string {
	for _, opt := range opts {
		if opt.ID == configID {
			return opt.CurrentValue
		}
	}
	return ""
}
