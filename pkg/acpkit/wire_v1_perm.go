// wire_v1_perm.go 实现 ACP v1/v2 双向权限请求（session/request_permission）、征询（elicitation/create 与
// elicitation/complete）以及 tool_call_update / state_update / usage_update / PromptResponse 线层编解码。
package acpkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const defaultURLActionLabel = "Open link"

// DecodePermissionRequest 解码入站 session/request_permission 载荷，统一兼容 v1 toolCall 与 v2 title/subject 形态。
func DecodePermissionRequest(raw json.RawMessage) (PermissionRequest, error) {
	if !isNonNullJSON(raw) {
		return PermissionRequest{}, errors.New("acpkit: empty permission request")
	}
	var wire struct {
		SessionID   string             `json:"sessionId"`
		Title       string             `json:"title"`
		Description string             `json:"description"`
		Subject     json.RawMessage    `json:"subject"`
		ToolCall    json.RawMessage    `json:"toolCall"`
		Options     []PermissionOption `json:"options"`
		Meta        map[string]any     `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return PermissionRequest{}, fmt.Errorf("acpkit: decode permission request: %w", err)
	}
	sessionID := strings.TrimSpace(wire.SessionID)
	if sessionID == "" {
		return PermissionRequest{}, errors.New("acpkit: permission request missing sessionId")
	}
	if len(wire.Options) == 0 {
		return PermissionRequest{}, errors.New("acpkit: permission request requires at least one option")
	}

	req := PermissionRequest{
		SessionID:   sessionID,
		Title:       strings.TrimSpace(wire.Title),
		Description: strings.TrimSpace(wire.Description),
		Options:     wire.Options,
		Meta:        wire.Meta,
	}

	if isNonNullJSON(wire.Subject) {
		subj, err := decodePermissionSubject(wire.Subject)
		if err != nil {
			return PermissionRequest{}, err
		}
		req.Subject = subj
		if subj.ToolCall != nil {
			req.ToolCall = subj.ToolCall
		}
	}

	// v1 形态顶层携带 toolCall 时，同时填充 ToolCall 与规范化的 v2 tool_call Subject。
	if req.ToolCall == nil && isNonNullJSON(wire.ToolCall) {
		tc, err := decodeToolCallSnapshot(wire.ToolCall)
		if err != nil {
			return PermissionRequest{}, err
		}
		req.ToolCall = tc
		if req.Subject == nil {
			req.Subject = &PermissionSubject{
				Type:     PermissionSubjectToolCall,
				ToolCall: tc,
			}
		}
	}

	if req.Title == "" {
		switch {
		case req.ToolCall != nil && req.ToolCall.Title != "":
			req.Title = req.ToolCall.Title
		case req.ToolCall != nil && req.ToolCall.Name != "":
			req.Title = req.ToolCall.Name
		case req.Subject != nil && req.Subject.Command != nil && req.Subject.Command.Command != "":
			req.Title = req.Subject.Command.Command
		}
	}
	return req, nil
}

func decodePermissionSubject(raw json.RawMessage) (*PermissionSubject, error) {
	var env struct {
		Type       string          `json:"type"`
		ToolCall   json.RawMessage `json:"toolCall"`
		Command    string          `json:"command"`
		CWD        string          `json:"cwd"`
		ToolCallID string          `json:"toolCallId"`
		TerminalID string          `json:"terminalId"`
		Meta       map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("acpkit: decode permission subject: %w", err)
	}
	typ := PermissionSubjectType(strings.TrimSpace(env.Type))
	subj := &PermissionSubject{
		Type: typ,
		Raw:  append(json.RawMessage(nil), raw...),
	}
	switch typ {
	case PermissionSubjectToolCall:
		if isNonNullJSON(env.ToolCall) {
			tc, err := decodeToolCallSnapshot(env.ToolCall)
			if err != nil {
				return nil, err
			}
			subj.ToolCall = tc
		}
	case PermissionSubjectCommand:
		subj.Command = &CommandPermissionSubject{
			Command:    strings.TrimSpace(env.Command),
			CWD:        strings.TrimSpace(env.CWD),
			ToolCallID: strings.TrimSpace(env.ToolCallID),
			TerminalID: strings.TrimSpace(env.TerminalID),
			Meta:       env.Meta,
		}
	}
	return subj, nil
}

func decodeToolCallSnapshot(raw json.RawMessage) (*ToolCall, error) {
	upd, err := DecodeToolCallUpdate(NewWireCodecForVersion(ProtocolVersionV1), raw)
	if err != nil {
		return nil, err
	}
	var tc ToolCall
	tc.ApplyUpdate(upd)
	return &tc, nil
}

// EncodePermissionResponse 将权限裁决编码为标准 RequestPermissionResponse 线层对象（selected+optionId 或 cancelled）。
// 若 ExtraFields 非空则合并到顶层响应对象，且严格禁止覆盖保留键 "outcome"。
func EncodePermissionResponse(outcome PermissionOutcome) (map[string]any, error) {
	kind := strings.TrimSpace(outcome.Outcome)
	if kind == "" {
		kind = "cancelled"
	}
	inner := map[string]any{"outcome": kind}
	switch kind {
	case "selected":
		optID := strings.TrimSpace(outcome.OptionID)
		if optID == "" {
			return nil, errors.New("acpkit: selected permission outcome requires optionId")
		}
		inner["optionId"] = optID
	case "cancelled":
	default:
		return nil, fmt.Errorf("acpkit: unsupported permission outcome %q", kind)
	}
	if len(outcome.Meta) > 0 {
		inner["_meta"] = outcome.Meta
	}
	resp := map[string]any{"outcome": inner}
	for k, v := range outcome.ExtraFields {
		key := strings.TrimSpace(k)
		if key == "" || key == "outcome" {
			continue
		}
		resp[key] = v
	}
	return resp, nil
}

// DecodeElicitationCreateRequest 解码入站 elicitation/create 载荷（支持 form 与 url 模式及 session/request 作用域）。
func DecodeElicitationCreateRequest(raw json.RawMessage) (ElicitationRequest, error) {
	if !isNonNullJSON(raw) {
		return ElicitationRequest{}, errors.New("acpkit: empty elicitation request")
	}
	var wire struct {
		Mode            string          `json:"mode"`
		SessionID       string          `json:"sessionId"`
		ToolCallID      string          `json:"toolCallId"`
		RequestID       json.RawMessage `json:"requestId"`
		ElicitationID   string          `json:"elicitationId"`
		URL             string          `json:"url"`
		Message         string          `json:"message"`
		RequestedSchema map[string]any  `json:"requestedSchema"`
		Meta            map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return ElicitationRequest{}, fmt.Errorf("acpkit: decode elicitation request: %w", err)
	}
	mode := ElicitationMode(strings.ToLower(strings.TrimSpace(wire.Mode)))
	if mode == "" {
		switch {
		case len(wire.RequestedSchema) > 0:
			mode = ElicitationModeForm
		case strings.TrimSpace(wire.URL) != "":
			mode = ElicitationModeURL
		}
	}
	req := ElicitationRequest{
		Mode:            mode,
		SessionID:       strings.TrimSpace(wire.SessionID),
		ToolCallID:      strings.TrimSpace(wire.ToolCallID),
		RequestID:       decodeScalarID(wire.RequestID),
		ElicitationID:   strings.TrimSpace(wire.ElicitationID),
		URL:             strings.TrimSpace(wire.URL),
		Message:         strings.TrimSpace(wire.Message),
		RequestedSchema: wire.RequestedSchema,
		Meta:            wire.Meta,
	}
	switch req.Mode {
	case ElicitationModeForm:
		if len(req.RequestedSchema) == 0 {
			return ElicitationRequest{}, errors.New("acpkit: form elicitation requires requestedSchema")
		}
	case ElicitationModeURL:
		if req.ElicitationID == "" || req.URL == "" {
			return ElicitationRequest{}, errors.New("acpkit: url elicitation requires elicitationId and url")
		}
	default:
		return ElicitationRequest{}, fmt.Errorf("acpkit: unsupported elicitation mode %q", req.Mode)
	}
	return req, nil
}

// EncodeElicitationCreateResponse 将征询结果编码为标准 elicitation/create 扁平线层对象。
func EncodeElicitationCreateResponse(res ElicitationResult) (map[string]any, error) {
	action := strings.ToLower(strings.TrimSpace(res.Action))
	switch action {
	case "accept", "decline", "cancel":
	default:
		return nil, fmt.Errorf("acpkit: unsupported elicitation action %q", res.Action)
	}
	out := map[string]any{"action": action}
	if action == "accept" && res.Content != nil {
		out["content"] = res.Content
	}
	if len(res.Meta) > 0 {
		out["_meta"] = res.Meta
	}
	return out, nil
}

// EncodeLegacySessionElicitationResponse 将征询结果编码为旧版 session/elicitation / _session/elicitation
// 所要求的外层 action 包装对象（{"action": {"action": "...", "content": ...}}）。
func EncodeLegacySessionElicitationResponse(res ElicitationResult) (map[string]any, error) {
	flat, err := EncodeElicitationCreateResponse(res)
	if err != nil {
		return nil, err
	}
	var topMeta any
	if m, hasMeta := flat["_meta"]; hasMeta {
		topMeta = m
		delete(flat, "_meta")
	}
	out := map[string]any{"action": flat}
	if topMeta != nil {
		out["_meta"] = topMeta
	}
	return out, nil
}

// DecodeElicitationCompleteNotification 解码入站 elicitation/complete 完成通知。
func DecodeElicitationCompleteNotification(raw json.RawMessage) (ElicitationCompleteNotification, error) {
	if !isNonNullJSON(raw) {
		return ElicitationCompleteNotification{}, errors.New("acpkit: empty elicitation/complete notification")
	}
	var n ElicitationCompleteNotification
	if err := json.Unmarshal(raw, &n); err != nil {
		return ElicitationCompleteNotification{}, fmt.Errorf("acpkit: decode elicitation/complete: %w", err)
	}
	n.ElicitationID = strings.TrimSpace(n.ElicitationID)
	if n.ElicitationID == "" {
		return ElicitationCompleteNotification{}, errors.New("acpkit: elicitation/complete requires elicitationId")
	}
	return n, nil
}

// URLElicitationPrompt 描述经安全校验后的 url 模式征询展示载荷。
// 仅当目标 URL 通过 pluginapi.ValidateAskHumanAction（无凭证 https://）时才设置可点击 ActionURL，
// 非 HTTPS 或非法 URL 降级为纯文字安全指引，绝不渲染可点击按钮。
type URLElicitationPrompt struct {
	ElicitationID      string
	Question           string
	ActionURL          string
	ActionLabel        string
	HasClickableAction bool
	RawURL             string
}

// BuildURLElicitationPrompt 按 pluginapi.ValidateAskHumanAction 构造 url 模式征询卡片展示内容。
func BuildURLElicitationPrompt(req ElicitationRequest, actionLabel string) URLElicitationPrompt {
	msg := sanitizeDisplayField(req.Message, 2048)
	if msg == "" {
		msg = "Complete the external verification step and confirm."
	}
	rawURL := strings.TrimSpace(req.URL)
	label := sanitizeDisplayField(actionLabel, 64)
	if label == "" {
		label = defaultURLActionLabel
	}
	out := URLElicitationPrompt{
		ElicitationID: strings.TrimSpace(req.ElicitationID),
		Question:      msg,
		RawURL:        rawURL,
	}
	if rawURL != "" && pluginapi.ValidateAskHumanAction(rawURL, label) == nil {
		out.ActionURL = rawURL
		out.ActionLabel = label
		out.HasClickableAction = true
		return out
	}
	safeText := redactURLCredentials(rawURL)
	if safeText != "" {
		out.Question = msg + "\n\nManual step required (non-HTTPS or restricted link, not clickable): " + safeText
	} else {
		out.Question = msg + "\n\nManual verification required (missing valid HTTPS link)."
	}
	return out
}

func redactURLCredentials(raw string) string {
	trimmed := sanitizeDisplayField(raw, 1024)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.User == nil {
		return trimmed
	}
	parsed.User = nil
	return parsed.String()
}

// ApplyUpdate 将增量 ToolCallUpdate 合并到当前 ToolCall 快照中：
// 字段省略保留历史值，显式 null（Clear* 为真）精确清空对应字段。
func (t *ToolCall) ApplyUpdate(upd ToolCallUpdate) {
	if t == nil {
		return
	}
	if strings.TrimSpace(upd.ToolCallID) != "" {
		t.ToolCallID = strings.TrimSpace(upd.ToolCallID)
	}
	if upd.ClearName {
		t.Name = ""
	} else if upd.Name != nil && strings.TrimSpace(*upd.Name) != "" {
		t.Name = strings.TrimSpace(*upd.Name)
	}
	if upd.ClearTitle {
		t.Title = ""
	} else if upd.Title != nil && strings.TrimSpace(*upd.Title) != "" {
		t.Title = strings.TrimSpace(*upd.Title)
	}
	if upd.ClearKind {
		t.Kind = ""
	} else if upd.Kind != nil && strings.TrimSpace(*upd.Kind) != "" {
		t.Kind = strings.TrimSpace(*upd.Kind)
	}
	if upd.ClearStatus {
		t.Status = ""
	} else if upd.Status != nil && strings.TrimSpace(*upd.Status) != "" {
		t.Status = strings.TrimSpace(*upd.Status)
	}
	if upd.ClearRawInput {
		t.RawInput = nil
	} else if len(upd.RawInput) > 0 {
		if t.RawInput == nil {
			t.RawInput = make(map[string]any, len(upd.RawInput))
		}
		for k, v := range upd.RawInput {
			t.RawInput[k] = v
		}
	}
	if upd.ClearRawOutput {
		t.RawOutput = nil
	} else if upd.RawOutput != nil {
		t.RawOutput = upd.RawOutput
	}
	if upd.ClearLocations {
		t.Locations = nil
	} else if upd.HasLocations {
		t.Locations = append([]ToolLocation(nil), upd.Locations...)
	}
	if upd.ClearContent {
		t.Content = nil
	} else if upd.HasContent {
		t.Content = append([]any(nil), upd.Content...)
	}
	if len(upd.Meta) > 0 {
		if t.Meta == nil {
			t.Meta = make(map[string]any, len(upd.Meta))
		}
		for k, v := range upd.Meta {
			t.Meta[k] = v
		}
	}
}

// DecodeToolCallUpdate 按协议版本解码单次 tool_call 或 tool_call_update 增量对象：
// 仅 ACP v2（codec.IsV2() == true）将显式 null 置位 Clear* 清空对应字段；
// ACP v1 遵循规范将 null 与字段省略同等视为保持原值不变，防止清空标题/类型/路径。
func DecodeToolCallUpdate(codec WireCodec, raw json.RawMessage) (ToolCallUpdate, error) {
	if !isNonNullJSON(raw) {
		return ToolCallUpdate{}, errors.New("acpkit: empty tool call update")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ToolCallUpdate{}, fmt.Errorf("acpkit: decode tool call update: %w", err)
	}
	var wire struct {
		ToolCallID string          `json:"toolCallId"`
		Name       *string         `json:"name"`
		Title      *string         `json:"title"`
		Kind       *string         `json:"kind"`
		Status     *string         `json:"status"`
		RawInput   json.RawMessage `json:"rawInput"`
		RawOutput  any             `json:"rawOutput"`
		Locations  []ToolLocation  `json:"locations"`
		Content    []any           `json:"content"`
		Meta       map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return ToolCallUpdate{}, fmt.Errorf("acpkit: decode tool call update fields: %w", err)
	}
	var rawInput map[string]any
	if isNonNullJSON(wire.RawInput) {
		if err := json.Unmarshal(wire.RawInput, &rawInput); err != nil {
			var anyVal any
			if json.Unmarshal(wire.RawInput, &anyVal) == nil && anyVal != nil {
				rawInput = map[string]any{"_raw": anyVal}
			}
		}
	}
	allowNullClear := codec.IsV2()
	upd := ToolCallUpdate{
		ToolCallID:     strings.TrimSpace(wire.ToolCallID),
		Name:           wire.Name,
		Title:          wire.Title,
		Kind:           wire.Kind,
		Status:         wire.Status,
		RawInput:       rawInput,
		RawOutput:      wire.RawOutput,
		Locations:      wire.Locations,
		Content:        wire.Content,
		ClearName:      allowNullClear && isExplicitNullField(fields, "name"),
		ClearTitle:     allowNullClear && isExplicitNullField(fields, "title"),
		ClearKind:      allowNullClear && isExplicitNullField(fields, "kind"),
		ClearStatus:    allowNullClear && isExplicitNullField(fields, "status"),
		ClearRawInput:  allowNullClear && isExplicitNullField(fields, "rawInput"),
		ClearRawOutput: allowNullClear && isExplicitNullField(fields, "rawOutput"),
		ClearLocations: allowNullClear && isExplicitNullField(fields, "locations"),
		ClearContent:   allowNullClear && isExplicitNullField(fields, "content"),
		Meta:           wire.Meta,
	}
	if locRaw, ok := fields["locations"]; ok && isNonNullJSON(locRaw) {
		upd.HasLocations = true
	}
	if cntRaw, ok := fields["content"]; ok && isNonNullJSON(cntRaw) {
		upd.HasContent = true
	}
	return upd, nil
}

func isExplicitNullField(fields map[string]json.RawMessage, key string) bool {
	raw, exists := fields[key]
	if !exists {
		return false
	}
	return strings.TrimSpace(string(raw)) == "null"
}

// DecodeStateUpdate 解码 ACP v2 state_update 通知体（running / requires_action / idle + stopReason/usage/error）。
func DecodeStateUpdate(raw json.RawMessage) (StateUpdate, error) {
	if !isNonNullJSON(raw) {
		return StateUpdate{}, errors.New("acpkit: empty state_update")
	}
	var wire struct {
		State      string          `json:"state"`
		StopReason string          `json:"stopReason"`
		Usage      *PromptUsage    `json:"usage"`
		Error      json.RawMessage `json:"error"`
		Meta       map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return StateUpdate{}, fmt.Errorf("acpkit: decode state_update: %w", err)
	}
	st := SessionRunState(strings.ToLower(strings.TrimSpace(wire.State)))
	if st == "" {
		return StateUpdate{}, errors.New("acpkit: state_update missing state")
	}
	return StateUpdate{
		State:      st,
		StopReason: strings.TrimSpace(wire.StopReason),
		Usage:      wire.Usage,
		Error:      decodeStateUpdateError(wire.Error),
		Meta:       wire.Meta,
	}, nil
}

func decodeStateUpdateError(raw json.RawMessage) *RPCError {
	if !isNonNullJSON(raw) {
		return nil
	}
	var rpcErr RPCError
	if json.Unmarshal(raw, &rpcErr) == nil && (rpcErr.Code != 0 || strings.TrimSpace(rpcErr.Message) != "" || rpcErr.Data != nil) {
		rpcErr.Message = strings.TrimSpace(rpcErr.Message)
		if rpcErr.Message == "" {
			var obj map[string]any
			if json.Unmarshal(raw, &obj) == nil {
				rpcErr.Message = firstStringMap(obj, "message", "detail", "details", "reason", "error")
			}
		}
		if rpcErr.Message == "" && rpcErr.Code != 0 {
			rpcErr.Message = fmt.Sprintf("ACP state_update error %d", rpcErr.Code)
		}
		if rpcErr.Code != 0 || rpcErr.Message != "" || rpcErr.Data != nil {
			return &rpcErr
		}
	}
	var errStr string
	if json.Unmarshal(raw, &errStr) == nil && strings.TrimSpace(errStr) != "" {
		return &RPCError{Code: JSONRPCInternalError, Message: strings.TrimSpace(errStr)}
	}
	return nil
}

// DecodeUsageUpdate 解码会话级 usage_update（used / size / cost）。
func DecodeUsageUpdate(raw json.RawMessage) (UsageUpdate, error) {
	if !isNonNullJSON(raw) {
		return UsageUpdate{}, errors.New("acpkit: empty usage_update")
	}
	var u UsageUpdate
	if err := json.Unmarshal(raw, &u); err != nil {
		return UsageUpdate{}, fmt.Errorf("acpkit: decode usage_update: %w", err)
	}
	return u, nil
}

// DecodePromptResponse 解码 session/prompt 响应体；v2 视其为 ACK（允许无 stopReason），v1 提取终态 stopReason 与 usage。
func DecodePromptResponse(codec WireCodec, raw json.RawMessage) (PromptResult, error) {
	if !isNonNullJSON(raw) {
		return PromptResult{}, nil
	}
	var res PromptResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return PromptResult{}, fmt.Errorf("acpkit: decode prompt response: %w", err)
	}
	res.StopReason = strings.TrimSpace(res.StopReason)
	if !codec.IsV2() && res.StopReason == "" {
		res.StopReason = "end_turn"
	}
	return res, nil
}

func decodeScalarID(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return trimmed
}
