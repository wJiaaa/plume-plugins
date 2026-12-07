// protocol_inbound.go 实现 ACP 协议状态机的入站反向请求安全闸与通知分发：
// 禁用 fs/terminal 回调，仅放行 session/request_permission 与 elicitation 变体。
package acp

import (
	"context"
	"encoding/json"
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
		safe := normalizePermissionOutcome(req.Options, rawOutcome)
		return map[string]any{"outcome": safe}, nil

	case "elicitation/create", "session/elicitation", "_session/elicitation":
		var req ElicitationRequest
		if len(params) == 0 || json.Unmarshal(params, &req) != nil {
			return nil, &RPCError{Code: JSONRPCInvalidParams, Message: method + " params must be an object"}
		}
		if h.OnElicitation == nil {
			return ElicitationResult{Action: "cancel"}, nil
		}
		res := h.OnElicitation(ctx, req)
		return normalizeElicitationResult(res), nil

	default:
		// 显式拒绝 fs/read_text_file、fs/write_text_file、terminal/* 等所有未声明反向方法。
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
		var update RawSessionUpdate
		if nested, ok := body["update"].(map[string]any); ok {
			update = nested
		} else {
			update = body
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

func normalizePermissionOutcome(options []PermissionOption, raw PermissionOutcome) PermissionOutcome {
	if raw.Outcome == "selected" && raw.OptionID != "" {
		return ValidateSelectedOption(options, raw.OptionID)
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func normalizeElicitationResult(res ElicitationResult) ElicitationResult {
	switch res.Action {
	case "accept":
		if res.Content != nil {
			return ElicitationResult{Action: "accept", Content: res.Content}
		}
		return ElicitationResult{Action: "accept"}
	case "decline", "cancel":
		return ElicitationResult{Action: res.Action}
	default:
		return ElicitationResult{Action: "cancel"}
	}
}
