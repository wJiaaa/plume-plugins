// protocol.go 实现双命名（camelCase + snake_case）stdin JSON 编码、stdout JSON 协议解析、
// 多钩子最严裁决聚合（deny > ask > allow）以及局部 updatedInput 合并为完整合法 JSON 对象。
package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

// ParsedOutput 表示单条退出码为 0 的钩子 stdout JSON 经双命名解析后的归一化结果。
type ParsedOutput struct {
	ContinueSet              bool
	Continue                 bool
	StopReason               string
	Decision                 string
	Reason                   string
	SystemMessage            string
	AdditionalContext        string
	PermissionDecision       PermissionDecision
	PermissionDecisionReason string
	UpdatedInput             map[string]any
	SuppressOutput           bool
}

// EncodeStdinPayload 将事件输入序列化为同时包含 camelCase 与 snake_case 双命名字段的 JSON。
func EncodeStdinPayload(in DispatchInput, continuationCount int) ([]byte, error) {
	payload := map[string]any{
		"hookEventName":   string(in.Event),
		"hook_event_name": string(in.Event),
		"sessionId":       in.SessionID,
		"session_id":      in.SessionID,
		"cwd":             in.WorkspaceDir,
		"projectDir":      in.WorkspaceDir,
		"project_dir":     in.WorkspaceDir,
	}
	if in.TurnID != "" {
		payload["turnId"] = in.TurnID
		payload["turn_id"] = in.TurnID
	}
	if in.PermissionMode != "" {
		payload["permissionMode"] = in.PermissionMode
		payload["permission_mode"] = in.PermissionMode
	}
	if in.ToolName != "" {
		payload["toolName"] = in.ToolName
		payload["tool_name"] = in.ToolName
	}
	if in.CallID != "" {
		payload["toolCallId"] = in.CallID
		payload["tool_call_id"] = in.CallID
	}
	if in.ToolInput != nil {
		payload["toolInput"] = in.ToolInput
		payload["tool_input"] = in.ToolInput
	}
	if in.InputTruncated {
		payload["inputTruncated"] = true
		payload["input_truncated"] = true
	}
	if in.ToolResponse != "" {
		payload["toolResponse"] = in.ToolResponse
		payload["tool_response"] = in.ToolResponse
	}
	if in.ToolError != "" {
		payload["toolError"] = in.ToolError
		payload["tool_error"] = in.ToolError
	}
	if in.Prompt != "" {
		payload["prompt"] = in.Prompt
	}
	if in.Event == EventSessionStart {
		src := in.Source
		if src == "" {
			src = SessionStartStartup
		}
		payload["source"] = src
	}
	if in.Reason != "" {
		payload["reason"] = in.Reason
	}
	if in.Event == EventStop {
		active := continuationCount > 0
		payload["stopHookActive"] = active
		payload["stop_hook_active"] = active
		payload["continuationCount"] = continuationCount
		payload["continuation_count"] = continuationCount
	}
	if in.Event == EventPermissionRequest {
		reqObj := map[string]any{
			"subject":   in.ApprovalSubject,
			"reason":    in.ApprovalReason,
			"protected": in.Protected,
		}
		payload["permissionRequest"] = reqObj
		payload["permission_request"] = reqObj
	}
	return json.Marshal(payload)
}

// ParseStdoutJSON 兼容解析 camelCase、snake_case 与嵌套 hookSpecificOutput / hook_specific_output。
func ParseStdoutJSON(raw []byte) (ParsedOutput, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ParsedOutput{}, false, nil
	}
	var root map[string]any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return ParsedOutput{}, false, fmt.Errorf("parse hook stdout json: %w", err)
	}
	if root == nil {
		return ParsedOutput{}, false, nil
	}

	var out ParsedOutput
	if b, ok := boolField(root, "continue"); ok {
		out.ContinueSet = true
		out.Continue = b
	}
	out.StopReason = stringField(root, "stopReason", "stop_reason")
	out.Reason = stringField(root, "reason")
	out.SystemMessage = stringField(root, "systemMessage", "system_message")
	out.AdditionalContext = stringField(root, "additionalContext", "additional_context")
	out.SuppressOutput, _ = boolField(root, "suppressOutput", "suppress_output")

	if decStr := strings.ToLower(strings.TrimSpace(stringField(root, "decision"))); decStr != "" {
		out.Decision = decStr
	} else if decObj, ok := mapField(root, "decision"); ok {
		applyDecisionObject(&out, decObj)
	}

	if pd := normalizePermissionDecision(stringField(root, "permissionDecision", "permission_decision")); pd != DecisionNone {
		out.PermissionDecision = pd
	}
	if pr := stringField(root, "permissionDecisionReason", "permission_decision_reason"); pr != "" {
		out.PermissionDecisionReason = pr
	}
	if ui, ok := mapField(root, "updatedInput", "updated_input"); ok {
		out.UpdatedInput = ui
	}

	if spec, ok := mapField(root, "hookSpecificOutput", "hook_specific_output"); ok {
		if pd := normalizePermissionDecision(stringField(spec, "permissionDecision", "permission_decision")); pd != DecisionNone {
			out.PermissionDecision = pd
		}
		if pr := stringField(spec, "permissionDecisionReason", "permission_decision_reason"); pr != "" {
			out.PermissionDecisionReason = pr
		}
		if ui, ok := mapField(spec, "updatedInput", "updated_input"); ok {
			out.UpdatedInput = ui
		}
		if ac := stringField(spec, "additionalContext", "additional_context"); ac != "" {
			if out.AdditionalContext != "" {
				out.AdditionalContext += "\n" + ac
			} else {
				out.AdditionalContext = ac
			}
		}
		if decStr := strings.ToLower(strings.TrimSpace(stringField(spec, "decision"))); decStr != "" {
			out.Decision = decStr
		} else if decObj, ok := mapField(spec, "decision"); ok {
			applyDecisionObject(&out, decObj)
		}
		if r := stringField(spec, "reason"); r != "" && out.Reason == "" {
			out.Reason = r
		}
	}

	if out.PermissionDecision == DecisionNone {
		switch out.Decision {
		case "allow", "approve":
			out.PermissionDecision = DecisionAllow
		case "deny", "block":
			out.PermissionDecision = DecisionDeny
		case "ask":
			out.PermissionDecision = DecisionAsk
		}
	}
	return out, true, nil
}

// MergeUpdatedInput 将钩子返回的局部 updatedInput 覆盖合并到原工具输入 JSON 对象上，确保产出完整合法 JSON。
func MergeUpdatedInput(origRaw json.RawMessage, patch map[string]any) (json.RawMessage, error) {
	if len(patch) == 0 {
		return nil, nil
	}
	merged := map[string]any{}
	if trimmed := bytes.TrimSpace(origRaw); len(trimmed) > 0 && string(trimmed) != "null" {
		if err := json.Unmarshal(trimmed, &merged); err != nil {
			return nil, fmt.Errorf("original tool input is not a json object: %w", err)
		}
	}
	maps.Copy(merged, patch)
	out, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func applyDecisionObject(out *ParsedOutput, obj map[string]any) {
	behavior := strings.ToLower(strings.TrimSpace(stringField(obj, "behavior", "decision", "permissionDecision", "permission_decision")))
	if pd := normalizePermissionDecision(behavior); pd != DecisionNone {
		out.PermissionDecision = pd
	}
	if behavior != "" && out.Decision == "" {
		out.Decision = behavior
	}
	if msg := stringField(obj, "message", "reason"); msg != "" {
		if out.PermissionDecisionReason == "" {
			out.PermissionDecisionReason = msg
		}
		if out.Reason == "" {
			out.Reason = msg
		}
	}
	if ui, ok := mapField(obj, "updatedInput", "updated_input"); ok {
		out.UpdatedInput = ui
	}
}

func normalizePermissionDecision(raw string) PermissionDecision {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "deny", "block", "reject":
		return DecisionDeny
	case "ask":
		return DecisionAsk
	case "allow", "approve", "once":
		return DecisionAllow
	default:
		return DecisionNone
	}
}

// stricterPermission 按 deny > ask > allow > none 返回两者中更严格的权限裁决。
func stricterPermission(cur, next PermissionDecision) PermissionDecision {
	rank := func(d PermissionDecision) int {
		switch d {
		case DecisionDeny:
			return 3
		case DecisionAsk:
			return 2
		case DecisionAllow:
			return 1
		default:
			return 0
		}
	}
	if rank(next) > rank(cur) {
		return next
	}
	return cur
}

func stringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

func boolField(m map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if b, ok := v.(bool); ok {
				return b, true
			}
		}
	}
	return false, false
}

func mapField(m map[string]any, keys ...string) (map[string]any, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if sub, ok := v.(map[string]any); ok {
				return sub, true
			}
		}
	}
	return nil, false
}
