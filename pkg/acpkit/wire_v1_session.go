// wire_v1_session.go 实现 ACP v1/v2 会话恢复能力选择、会话生命周期请求/响应、ConfigOption（select/boolean）、
// 三档 MCP 服务器与多模态 ContentBlock（含 resource_link）的单一线层编解码边界。
package acpkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// SelectSessionRecoveryMethods 严格按协商后的 AgentCapabilities 选择会话恢复方法序列：
// 优先 session/resume，其次 session/load；仅对未宣告任何会话能力的旧版 v1 服务保留 resume -> load 平滑探测。
func SelectSessionRecoveryMethods(caps AgentCapabilities) []string {
	var methods []string
	if caps.Session.Resume {
		methods = append(methods, "session/resume")
	}
	if caps.Session.Load {
		methods = append(methods, "session/load")
	}
	if len(methods) == 0 && !caps.Session.Baseline {
		return []string{"session/resume", "session/load"}
	}
	return methods
}

// EncodeMCPServers 将领域 MCPServer 列表编码为符合目标协议版本（v1/v2）的线层数组。
// v1 Stdio MCP 严格不带 type 字段且保证非 nil 的 args/env 数组；v2 Stdio MCP 携带 type: "stdio"。
func EncodeMCPServers(codec WireCodec, servers []MCPServer) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(servers))
	for _, srv := range servers {
		name := strings.TrimSpace(srv.Name)
		if name == "" {
			return nil, errors.New("acpkit: mcp server requires non-empty name")
		}
		var item map[string]any
		switch srv.Type {
		case MCPServerTypeHTTP:
			if strings.TrimSpace(srv.URL) == "" {
				return nil, fmt.Errorf("acpkit: http mcp server %q requires url", name)
			}
			headers := make([]map[string]any, 0, len(srv.Headers))
			for _, h := range srv.Headers {
				hm := map[string]any{"name": h.Name, "value": h.Value}
				if len(h.Meta) > 0 {
					hm["_meta"] = h.Meta
				}
				headers = append(headers, hm)
			}
			item = map[string]any{
				"type":    string(MCPServerTypeHTTP),
				"name":    name,
				"url":     srv.URL,
				"headers": headers,
			}
		case MCPServerTypeACP:
			if strings.TrimSpace(srv.ServerID) == "" {
				return nil, fmt.Errorf("acpkit: acp mcp server %q requires serverId", name)
			}
			item = map[string]any{
				"type":     string(MCPServerTypeACP),
				"name":     name,
				"serverId": srv.ServerID,
			}
		case MCPServerTypeStdio:
			if strings.TrimSpace(srv.Command) == "" {
				return nil, fmt.Errorf("acpkit: stdio mcp server %q requires command", name)
			}
			args := srv.Args
			if args == nil {
				args = []string{}
			}
			env := make([]map[string]any, 0, len(srv.Env))
			for _, e := range srv.Env {
				em := map[string]any{"name": e.Name, "value": e.Value}
				if len(e.Meta) > 0 {
					em["_meta"] = e.Meta
				}
				env = append(env, em)
			}
			item = map[string]any{
				"name":    name,
				"command": srv.Command,
				"args":    args,
				"env":     env,
			}
			if codec.IsV2() {
				item["type"] = string(MCPServerTypeStdio)
			}
		default:
			return nil, fmt.Errorf("acpkit: unsupported mcp server type %q", srv.Type)
		}
		if len(srv.Meta) > 0 {
			item["_meta"] = srv.Meta
		}
		out = append(out, item)
	}
	return out, nil
}

// EncodeContentBlock 将单个领域 ContentBlock 编码为标准线层 JSON 对象（text/image/audio/resource/resource_link）。
func EncodeContentBlock(b ContentBlock) (map[string]any, error) {
	typ := strings.TrimSpace(b.Type)
	var out map[string]any
	switch typ {
	case ContentTypeText:
		out = map[string]any{"type": ContentTypeText, "text": b.Text}
	case ContentTypeImage:
		if b.Data == "" || strings.TrimSpace(b.MimeType) == "" {
			return nil, errors.New("acpkit: image content block requires data and mimeType")
		}
		out = map[string]any{"type": ContentTypeImage, "data": b.Data, "mimeType": b.MimeType}
		if strings.TrimSpace(b.URI) != "" {
			out["uri"] = b.URI
		}
	case ContentTypeAudio:
		if b.Data == "" || strings.TrimSpace(b.MimeType) == "" {
			return nil, errors.New("acpkit: audio content block requires data and mimeType")
		}
		out = map[string]any{"type": ContentTypeAudio, "data": b.Data, "mimeType": b.MimeType}
	case ContentTypeResource:
		if b.Resource == nil || strings.TrimSpace(b.Resource.URI) == "" {
			return nil, errors.New("acpkit: resource content block requires resource.uri")
		}
		resMap := map[string]any{"uri": b.Resource.URI}
		if strings.TrimSpace(b.Resource.MimeType) != "" {
			resMap["mimeType"] = b.Resource.MimeType
		}
		if b.Resource.Blob != "" {
			resMap["blob"] = b.Resource.Blob
		} else {
			resMap["text"] = b.Resource.Text
		}
		if len(b.Resource.Meta) > 0 {
			resMap["_meta"] = b.Resource.Meta
		}
		out = map[string]any{"type": ContentTypeResource, "resource": resMap}
	case ContentTypeResourceLink:
		if strings.TrimSpace(b.Name) == "" || strings.TrimSpace(b.URI) == "" {
			return nil, errors.New("acpkit: resource_link content block requires name and uri")
		}
		out = map[string]any{"type": ContentTypeResourceLink, "name": b.Name, "uri": b.URI}
		if strings.TrimSpace(b.Title) != "" {
			out["title"] = b.Title
		}
		if strings.TrimSpace(b.Description) != "" {
			out["description"] = b.Description
		}
		if strings.TrimSpace(b.MimeType) != "" {
			out["mimeType"] = b.MimeType
		}
		if b.Size != nil {
			out["size"] = *b.Size
		}
	default:
		return nil, fmt.Errorf("acpkit: unsupported content block type %q", typ)
	}
	if len(b.Meta) > 0 {
		out["_meta"] = b.Meta
	}
	return out, nil
}

// EncodeContentBlocks 批量编码 ContentBlock 切片为线层对象数组。
func EncodeContentBlocks(blocks []ContentBlock) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(blocks))
	for _, b := range blocks {
		m, err := EncodeContentBlock(b)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// DecodeContentBlock 将线层 JSON 解码为领域 ContentBlock。
func DecodeContentBlock(raw json.RawMessage) (ContentBlock, error) {
	var b ContentBlock
	if err := json.Unmarshal(raw, &b); err != nil {
		return ContentBlock{}, fmt.Errorf("acpkit: decode content block: %w", err)
	}
	b.Type = strings.TrimSpace(b.Type)
	if b.Type == "" {
		return ContentBlock{}, errors.New("acpkit: content block missing type")
	}
	return b, nil
}

// EncodeSessionNewRequest 构造 session/new 线层请求载荷（按协商能力按需附带 additionalDirectories 与 systemPrompt）。
func EncodeSessionNewRequest(codec WireCodec, caps AgentCapabilities, p SessionNewParams) (map[string]any, error) {
	if strings.TrimSpace(p.CWD) == "" {
		return nil, errors.New("acpkit: session/new requires cwd")
	}
	mcpWire, err := EncodeMCPServers(codec, p.MCPServers)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"cwd":        p.CWD,
		"mcpServers": mcpWire,
	}
	if len(p.AdditionalDirectories) > 0 && caps.Session.AdditionalDirectories {
		out["additionalDirectories"] = append([]string(nil), p.AdditionalDirectories...)
	}
	if p.SystemPrompt != nil && len(p.SystemPrompt.Content) > 0 {
		spBlocks, err := EncodeContentBlocks(p.SystemPrompt.Content)
		if err != nil {
			return nil, err
		}
		out["systemPrompt"] = map[string]any{
			"mode":    p.SystemPrompt.Mode,
			"content": spBlocks,
		}
	}
	if len(p.Meta) > 0 {
		out["_meta"] = p.Meta
	}
	return out, nil
}

// EncodeSessionResumeRequest 构造 session/resume 或 session/load 线层请求载荷。
// replayFrom 仅在 v2 session/resume 路径编码，绝不泄漏到 session/load 或 v1。
func EncodeSessionResumeRequest(codec WireCodec, caps AgentCapabilities, method string, p SessionResumeParams) (map[string]any, error) {
	if strings.TrimSpace(p.SessionID) == "" || strings.TrimSpace(p.CWD) == "" {
		return nil, errors.New("acpkit: session resume/load requires sessionId and cwd")
	}
	mcpWire, err := EncodeMCPServers(codec, p.MCPServers)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"sessionId":  p.SessionID,
		"cwd":        p.CWD,
		"mcpServers": mcpWire,
	}
	if len(p.AdditionalDirectories) > 0 && caps.Session.AdditionalDirectories {
		out["additionalDirectories"] = append([]string(nil), p.AdditionalDirectories...)
	}
	if codec.IsV2() && method == "session/resume" && p.ReplayFrom != nil && strings.TrimSpace(p.ReplayFrom.Type) != "" {
		rf := map[string]any{"type": strings.TrimSpace(p.ReplayFrom.Type)}
		if len(p.ReplayFrom.Meta) > 0 {
			rf["_meta"] = p.ReplayFrom.Meta
		}
		out["replayFrom"] = rf
	}
	if p.SystemPrompt != nil && len(p.SystemPrompt.Content) > 0 {
		spBlocks, err := EncodeContentBlocks(p.SystemPrompt.Content)
		if err != nil {
			return nil, err
		}
		out["systemPrompt"] = map[string]any{
			"mode":    p.SystemPrompt.Mode,
			"content": spBlocks,
		}
	}
	if len(p.Meta) > 0 {
		out["_meta"] = p.Meta
	}
	return out, nil
}

// EncodeSessionForkRequest 构造 session/fork 线层请求载荷。
func EncodeSessionForkRequest(codec WireCodec, caps AgentCapabilities, p SessionForkRequest) (map[string]any, error) {
	if strings.TrimSpace(p.SessionID) == "" || strings.TrimSpace(p.CWD) == "" {
		return nil, errors.New("acpkit: session/fork requires sessionId and cwd")
	}
	mcpWire, err := EncodeMCPServers(codec, p.MCPServers)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"sessionId":  p.SessionID,
		"cwd":        p.CWD,
		"mcpServers": mcpWire,
	}
	if len(p.AdditionalDirectories) > 0 && caps.Session.AdditionalDirectories {
		out["additionalDirectories"] = append([]string(nil), p.AdditionalDirectories...)
	}
	if len(p.Meta) > 0 {
		out["_meta"] = p.Meta
	}
	return out, nil
}

// EncodeSessionListRequest 构造 session/list 线层请求载荷。
func EncodeSessionListRequest(p SessionListParams) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(p.CWD) != "" {
		out["cwd"] = p.CWD
	}
	if strings.TrimSpace(p.Cursor) != "" {
		out["cursor"] = p.Cursor
	}
	if len(p.Meta) > 0 {
		out["_meta"] = p.Meta
	}
	return out
}

// EncodeSessionCloseRequest 构造 session/close 线层请求载荷。
func EncodeSessionCloseRequest(sessionID string, meta map[string]any) (map[string]any, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("acpkit: session/close requires sessionId")
	}
	out := map[string]any{"sessionId": sessionID}
	if len(meta) > 0 {
		out["_meta"] = meta
	}
	return out, nil
}

// EncodeSessionDeleteRequest 构造 session/delete 线层请求载荷。
func EncodeSessionDeleteRequest(sessionID string, meta map[string]any) (map[string]any, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("acpkit: session/delete requires sessionId")
	}
	out := map[string]any{"sessionId": sessionID}
	if len(meta) > 0 {
		out["_meta"] = meta
	}
	return out, nil
}

// EncodePromptRequest 构造 session/prompt 线层请求载荷。
func EncodePromptRequest(sessionID string, prompt []ContentBlock, meta map[string]any) (map[string]any, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("acpkit: session/prompt requires sessionId")
	}
	blocks, err := EncodeContentBlocks(prompt)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"sessionId": sessionID,
		"prompt":    blocks,
	}
	if len(meta) > 0 {
		out["_meta"] = meta
	}
	return out, nil
}

// DecodeSessionResult 解码 session/new、session/resume、session/load、session/fork 的响应并归一化 ConfigOptions。
func DecodeSessionResult(raw json.RawMessage) (SessionNewResult, error) {
	if len(raw) == 0 {
		return SessionNewResult{}, nil
	}
	var wire struct {
		SessionID     string            `json:"sessionId"`
		Modes         *SessionModes     `json:"modes"`
		Models        *SessionModels    `json:"models"`
		ConfigOptions []json.RawMessage `json:"configOptions"`
		Meta          map[string]any    `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return SessionNewResult{}, fmt.Errorf("acpkit: decode session result: %w", err)
	}
	res := SessionNewResult{
		SessionID: wire.SessionID,
		Modes:     wire.Modes,
		Models:    wire.Models,
		Meta:      wire.Meta,
	}
	if len(wire.ConfigOptions) > 0 {
		res.ConfigOptions = decodeConfigOptionSlice(wire.ConfigOptions)
	}
	return res, nil
}

// DecodeSessionListResponse 解码 session/list 响应为领域 SessionListResult。
func DecodeSessionListResponse(raw json.RawMessage) (SessionListResult, error) {
	var res SessionListResult
	if len(raw) == 0 {
		return res, nil
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return SessionListResult{}, fmt.Errorf("acpkit: decode session/list response: %w", err)
	}
	return res, nil
}

// DecodeConfigOption 解码单条 v1/v2 SessionConfigOption（兼容 id/configId、group/groupId 及 select/boolean 值）。
func DecodeConfigOption(raw json.RawMessage) (ConfigOption, error) {
	var wire struct {
		ConfigID     string            `json:"configId"`
		ID           string            `json:"id"`
		Name         string            `json:"name"`
		Description  string            `json:"description"`
		Category     string            `json:"category"`
		Type         string            `json:"type"`
		CurrentValue json.RawMessage   `json:"currentValue"`
		Options      []json.RawMessage `json:"options"`
		Meta         map[string]any    `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return ConfigOption{}, fmt.Errorf("acpkit: decode config option: %w", err)
	}
	cfgID := strings.TrimSpace(wire.ConfigID)
	if cfgID == "" {
		cfgID = strings.TrimSpace(wire.ID)
	}
	opt := ConfigOption{
		ConfigID:    cfgID,
		Name:        strings.TrimSpace(wire.Name),
		Description: strings.TrimSpace(wire.Description),
		Category:    strings.TrimSpace(wire.Category),
		Type:        ConfigOptionType(strings.ToLower(strings.TrimSpace(wire.Type))),
		Meta:        wire.Meta,
	}

	if isNonNullJSON(wire.CurrentValue) {
		var bVal bool
		if json.Unmarshal(wire.CurrentValue, &bVal) == nil {
			opt.Type = ConfigOptionTypeBoolean
			opt.CurrentBool = &bVal
			opt.CurrentValue = strconv.FormatBool(bVal)
		} else {
			var sVal string
			if json.Unmarshal(wire.CurrentValue, &sVal) == nil {
				opt.CurrentValue = sVal
			}
		}
	}
	if opt.Type == "" {
		if opt.CurrentBool != nil {
			opt.Type = ConfigOptionTypeBoolean
		} else {
			opt.Type = ConfigOptionTypeSelect
		}
	}
	if len(wire.Options) > 0 {
		opt.Options = decodeConfigSelectOptions(wire.Options)
	}
	return opt, nil
}

func decodeConfigSelectOptions(entries []json.RawMessage) []ConfigOptionValue {
	flat := make([]ConfigOptionValue, 0, len(entries))
	for _, entry := range entries {
		var item struct {
			Value       string              `json:"value"`
			Name        string              `json:"name"`
			Description string              `json:"description"`
			GroupID     string              `json:"groupId"`
			Group       string              `json:"group"`
			Options     []ConfigOptionValue `json:"options"`
			Meta        map[string]any      `json:"_meta"`
		}
		if json.Unmarshal(entry, &item) != nil {
			continue
		}
		if item.Value != "" {
			flat = append(flat, ConfigOptionValue{
				Value:       item.Value,
				Name:        item.Name,
				Description: item.Description,
				Meta:        item.Meta,
			})
			continue
		}
		groupID := strings.TrimSpace(item.GroupID)
		if groupID == "" {
			groupID = strings.TrimSpace(item.Group)
		}
		for _, sub := range item.Options {
			if sub.Value == "" {
				continue
			}
			sub.GroupID = groupID
			sub.GroupName = strings.TrimSpace(item.Name)
			flat = append(flat, sub)
		}
	}
	return flat
}

// DecodeConfigOptions 解码配置项数组 JSON（可用于 config_option_update 通知）。
func DecodeConfigOptions(raw json.RawMessage) ([]ConfigOption, error) {
	if !isNonNullJSON(raw) {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("acpkit: decode config options: %w", err)
	}
	return decodeConfigOptionSlice(items), nil
}

func decodeConfigOptionSlice(items []json.RawMessage) []ConfigOption {
	out := make([]ConfigOption, 0, len(items))
	for _, raw := range items {
		if opt, err := DecodeConfigOption(raw); err == nil && opt.ConfigID != "" {
			out = append(out, opt)
		}
	}
	return out
}

// EncodeSetConfigOptionRequest 将单条配置项变更编码为符合 v1/v2 Schema 的 session/set_config_option 载荷。
// boolean 值在 v1/v2 均携带 type: "boolean"；select/id 值在 v2 携带 type: "id"，在 v1 省略 type。
func EncodeSetConfigOptionRequest(codec WireCodec, sessionID string, opt ConfigOptionSetValue) (map[string]any, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(opt.ConfigID) == "" {
		return nil, errors.New("acpkit: session/set_config_option requires sessionId and configId")
	}
	out := map[string]any{
		"sessionId": sessionID,
		"configId":  strings.TrimSpace(opt.ConfigID),
	}
	isBool := strings.EqualFold(strings.TrimSpace(opt.Type), "boolean") || opt.BoolValue != nil
	if isBool {
		val := false
		if opt.BoolValue != nil {
			val = *opt.BoolValue
		} else {
			val = strings.EqualFold(strings.TrimSpace(opt.Value), "true")
		}
		out["type"] = "boolean"
		out["value"] = val
	} else {
		if codec.IsV2() {
			out["type"] = "id"
		}
		out["value"] = opt.Value
	}
	if len(opt.Meta) > 0 {
		out["_meta"] = opt.Meta
	}
	return out, nil
}

// DecodeSetConfigOptionResponse 解码 session/set_config_option 返回的最新配置项列表。
func DecodeSetConfigOptionResponse(raw json.RawMessage) ([]ConfigOption, error) {
	if !isNonNullJSON(raw) {
		return nil, nil
	}
	var resp struct {
		ConfigOptions []json.RawMessage `json:"configOptions"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("acpkit: decode set_config_option response: %w", err)
	}
	return decodeConfigOptionSlice(resp.ConfigOptions), nil
}

// PlanOrderedConfigUpdates 按 mode -> model -> thinking 顺序排列待下发配置项，并跳过未变化项。
func PlanOrderedConfigUpdates(current []ConfigOption, desired []ConfigOptionSetValue) []ConfigOptionSetValue {
	if len(desired) == 0 {
		return nil
	}
	curByID := make(map[string]ConfigOption, len(current))
	for _, opt := range current {
		if opt.ConfigID != "" {
			curByID[opt.ConfigID] = opt
		}
	}
	pending := make([]ConfigOptionSetValue, 0, len(desired))
	for _, want := range desired {
		cid := strings.TrimSpace(want.ConfigID)
		if cid == "" {
			continue
		}
		want.ConfigID = cid
		if cur, ok := curByID[cid]; ok && configValueMatches(cur, want) {
			continue
		}
		pending = append(pending, want)
	}
	sort.SliceStable(pending, func(i, j int) bool {
		pi := configOrderPriority(curByID[pending[i].ConfigID], pending[i].ConfigID)
		pj := configOrderPriority(curByID[pending[j].ConfigID], pending[j].ConfigID)
		if pi != pj {
			return pi < pj
		}
		return pending[i].ConfigID < pending[j].ConfigID
	})
	return pending
}

func configValueMatches(cur ConfigOption, want ConfigOptionSetValue) bool {
	if want.BoolValue != nil || strings.EqualFold(strings.TrimSpace(want.Type), "boolean") {
		wantBool := false
		if want.BoolValue != nil {
			wantBool = *want.BoolValue
		} else {
			wantBool = strings.EqualFold(strings.TrimSpace(want.Value), "true")
		}
		return cur.IsBoolean() && cur.BoolValue() == wantBool
	}
	return !cur.IsBoolean() && cur.CurrentValue == want.Value
}

func configOrderPriority(cur ConfigOption, configID string) int {
	cat := strings.ToLower(strings.TrimSpace(cur.Category))
	id := strings.ToLower(strings.TrimSpace(configID))
	switch {
	case cat == "mode" || id == "mode":
		return 0
	case cat == "model" || id == "model":
		return 1
	case isThinkingConfigKey(cat) || isThinkingConfigKey(id):
		return 2
	default:
		return 3
	}
}

func isThinkingConfigKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "thought_level", "thinking", "effortlevel", "effort_level", "effort", "reasoning_effort":
		return true
	default:
		return false
	}
}
