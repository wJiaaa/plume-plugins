// wire_v1_init.go 实现 ACP v1/v2 initialize 握手编码与能力归一化、以及 auth/login 与 authenticate 线层适配。
// 所有 initialize 与 auth 的 v1/v2 线层字段差异严格收口于本文件。
package acpkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strconv"
	"strings"
)

// WireCodec 保存单条已协商连接所采用的线协议版本，供线层编解码函数统一切换 v1/v2 形态。
type WireCodec struct {
	ProtoVersion int
	NegotiatedV2 bool
}

// NewWireCodec 根据归一化后的 InitializeResult 构造对应线层编解码器。
func NewWireCodec(initResult InitializeResult) WireCodec {
	ver := initResult.ProtocolVersion
	if ver <= 0 {
		ver = ProtocolVersionV1
	}
	return WireCodec{
		ProtoVersion: ver,
		NegotiatedV2: initResult.NegotiatedV2,
	}
}

// NewWireCodecForVersion 按显式目标主版本构造线层编解码器（供测试或未握手前构造初始载荷）。
func NewWireCodecForVersion(version int) WireCodec {
	if version >= ProtocolVersionV2 {
		return WireCodec{ProtoVersion: version, NegotiatedV2: true}
	}
	return WireCodec{ProtoVersion: ProtocolVersionV1, NegotiatedV2: false}
}

// IsV2 报告当前连接是否使用 ACP v2 线层格式。
func (w WireCodec) IsV2() bool {
	return w.NegotiatedV2
}

// EncodeInitializeRequestForDialect 在合并可选方言 ClientCapabilitiesDialect 元信息后编码 initialize 请求。
func EncodeInitializeRequestForDialect(targetVersion int, info Implementation, caps ClientCapabilities, dialect Dialect, meta map[string]any) (map[string]any, error) {
	return EncodeInitializeRequest(targetVersion, info, MergeDialectClientCapabilitiesMeta(dialect, caps), meta)
}

// EncodeInitializeRequest 按目标协议版本（1 或 2）构造标准 initialize 请求载荷：
//   - ProtocolVersionV2 协商帧同时双写 v2（info/capabilities）与 v1（clientInfo/clientCapabilities）两套字段，
//     彻底避免 OpenCode / Qwen / Kiro 等 v1 CLI 静默丢失 clientCapabilities 与 _meta；
//   - 无论 v1 或 v2，本地文件系统（fs）与终端反向回调（terminal）均永久禁用；v2 capabilities 不发射已废弃的 fs/terminal 键。
func EncodeInitializeRequest(targetVersion int, info Implementation, caps ClientCapabilities, meta map[string]any) (map[string]any, error) {
	name := strings.TrimSpace(info.Name)
	version := strings.TrimSpace(info.Version)
	if name == "" || version == "" {
		return nil, errors.New("acpkit: initialize requires client info name and version")
	}
	buildImpl := func() map[string]any {
		m := map[string]any{
			"name":    name,
			"version": version,
		}
		if title := strings.TrimSpace(info.Title); title != "" {
			m["title"] = title
		}
		if len(info.Meta) > 0 {
			m["_meta"] = maps.Clone(info.Meta)
		}
		return m
	}

	buildV1ClientCaps := func() map[string]any {
		v1Caps := map[string]any{
			"fs": map[string]any{
				"readTextFile":  false,
				"writeTextFile": false,
			},
			"terminal": false,
			"auth": map[string]any{
				"terminal": caps.TerminalAuth,
			},
			"session": map[string]any{
				"notices":    map[string]any{},
				"compaction": map[string]any{},
			},
		}
		if elicit := encodeClientElicitationCaps(caps.Elicitation); len(elicit) > 0 {
			v1Caps["elicitation"] = elicit
		}
		if len(caps.Meta) > 0 {
			v1Caps["_meta"] = maps.Clone(caps.Meta)
		}
		return v1Caps
	}

	if targetVersion >= ProtocolVersionV2 {
		v2Caps := map[string]any{
			"session": map[string]any{
				"notices":    map[string]any{},
				"compaction": map[string]any{},
			},
		}
		if caps.TerminalAuth {
			v2Caps["auth"] = map[string]any{"terminal": map[string]any{}}
		}
		if elicit := encodeClientElicitationCaps(caps.Elicitation); len(elicit) > 0 {
			v2Caps["elicitation"] = elicit
		}
		if len(caps.Meta) > 0 {
			v2Caps["_meta"] = maps.Clone(caps.Meta)
		}
		out := map[string]any{
			"protocolVersion":    ProtocolVersionV2,
			"info":               buildImpl(),
			"capabilities":       v2Caps,
			"clientInfo":         buildImpl(),
			"clientCapabilities": buildV1ClientCaps(),
		}
		if len(meta) > 0 {
			out["_meta"] = maps.Clone(meta)
		}
		return out, nil
	}

	out := map[string]any{
		"protocolVersion":    ProtocolVersionV1,
		"clientInfo":         buildImpl(),
		"clientCapabilities": buildV1ClientCaps(),
	}
	if len(meta) > 0 {
		out["_meta"] = maps.Clone(meta)
	}
	return out, nil
}

func encodeClientElicitationCaps(e ClientElicitationCapabilities) map[string]any {
	out := map[string]any{}
	if e.Form {
		out["form"] = map[string]any{}
	}
	if e.URL {
		out["url"] = map[string]any{}
	}
	if len(e.Meta) > 0 {
		out["_meta"] = e.Meta
	}
	return out
}

// DecodeInitializeResponse 解码 v1 或 v2 initialize 响应并归一化为纯 v2 领域模型 InitializeResult。
// 严格结合 protocolVersion 数值与响应结构形状（info/capabilities vs agentInfo/agentCapabilities）判定线层版本。
func DecodeInitializeResponse(raw json.RawMessage) (InitializeResult, error) {
	if len(raw) == 0 {
		return InitializeResult{}, errors.New("acpkit: empty initialize response")
	}
	var wire struct {
		ProtocolVersion   any               `json:"protocolVersion"`
		Info              json.RawMessage   `json:"info"`
		Capabilities      map[string]any    `json:"capabilities"`
		AgentInfo         json.RawMessage   `json:"agentInfo"`
		AgentCapabilities map[string]any    `json:"agentCapabilities"`
		AuthMethods       []json.RawMessage `json:"authMethods"`
		ConfigOptions     []json.RawMessage `json:"configOptions"`
		Meta              map[string]any    `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return InitializeResult{}, fmt.Errorf("acpkit: decode initialize response: %w", err)
	}

	ver := parseProtocolVersion(wire.ProtocolVersion)
	hasV2Shape := isNonNullJSON(wire.Info) || wire.Capabilities != nil
	hasV1Shape := isNonNullJSON(wire.AgentInfo) || wire.AgentCapabilities != nil
	negotiatedV2 := ver >= ProtocolVersionV2 && (hasV2Shape || !hasV1Shape)

	res := InitializeResult{
		ProtocolVersion: ver,
		NegotiatedV2:    negotiatedV2,
		Meta:            wire.Meta,
	}

	if negotiatedV2 {
		if isNonNullJSON(wire.Info) {
			res.AgentInfo = decodeImplementation(wire.Info)
		} else if isNonNullJSON(wire.AgentInfo) {
			res.AgentInfo = decodeImplementation(wire.AgentInfo)
		}
		res.Capabilities = normalizeV2AgentCapabilities(wire.Capabilities)
	} else {
		if isNonNullJSON(wire.AgentInfo) {
			res.AgentInfo = decodeImplementation(wire.AgentInfo)
		} else if isNonNullJSON(wire.Info) {
			res.AgentInfo = decodeImplementation(wire.Info)
		}
		res.Capabilities = normalizeV1AgentCapabilities(wire.AgentCapabilities)
	}

	if len(wire.AuthMethods) > 0 {
		methods := make([]AuthMethod, 0, len(wire.AuthMethods))
		for _, item := range wire.AuthMethods {
			if m, ok := decodeAuthMethod(item); ok {
				methods = append(methods, m)
			}
		}
		res.AuthMethods = methods
	}
	if len(wire.ConfigOptions) > 0 {
		opts := make([]ConfigOption, 0, len(wire.ConfigOptions))
		for _, item := range wire.ConfigOptions {
			if opt, err := DecodeConfigOption(item); err == nil && opt.ConfigID != "" {
				opts = append(opts, opt)
			}
		}
		res.ConfigOptions = opts
	}
	return res, nil
}

func parseProtocolVersion(v any) int {
	switch x := v.(type) {
	case float64:
		if x >= 1 {
			return int(x)
		}
	case int:
		if x >= 1 {
			return x
		}
	case int64:
		if x >= 1 {
			return int(x)
		}
	case json.Number:
		if n, err := x.Int64(); err == nil && n >= 1 {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil && n >= 1 {
			return n
		}
	}
	return ProtocolVersionV1
}

func decodeImplementation(raw json.RawMessage) Implementation {
	var impl Implementation
	_ = json.Unmarshal(raw, &impl)
	impl.Name = strings.TrimSpace(impl.Name)
	impl.Title = strings.TrimSpace(impl.Title)
	impl.Version = strings.TrimSpace(impl.Version)
	return impl
}

func normalizeV2AgentCapabilities(caps map[string]any) AgentCapabilities {
	out := AgentCapabilities{}
	if len(caps) == 0 {
		return out
	}
	if meta, ok := caps["_meta"].(map[string]any); ok {
		out.Meta = meta
	}
	out.Auth = capPresence(caps["auth"])

	sessMap, ok := caps["session"].(map[string]any)
	if !ok {
		return out
	}
	// v2 中非空 session 能力对象即宣告基线会话方法（new/list/resume/close/prompt/cancel/set_config_option）。
	sc := SessionCapabilities{
		Baseline:              true,
		Resume:                true,
		List:                  true,
		Close:                 true,
		Delete:                capPresence(sessMap["delete"]),
		Fork:                  capPresence(sessMap["fork"]),
		AdditionalDirectories: capPresence(sessMap["additionalDirectories"]),
		SystemPrompt:          capPresence(sessMap["systemPrompt"]),
	}
	if meta, ok := sessMap["_meta"].(map[string]any); ok {
		sc.Meta = meta
	}
	if pm, ok := sessMap["prompt"].(map[string]any); ok {
		sc.Prompt = PromptCapabilities{
			Image:           capPresence(pm["image"]),
			Audio:           capPresence(pm["audio"]),
			EmbeddedContext: capPresence(pm["embeddedContext"]),
		}
		if meta, ok := pm["_meta"].(map[string]any); ok {
			sc.Prompt.Meta = meta
		}
	}
	if mm, ok := sessMap["mcp"].(map[string]any); ok {
		sc.MCP = MCPCapabilities{
			Stdio: capPresence(mm["stdio"]),
			HTTP:  capPresence(mm["http"]),
			ACP:   capPresence(mm["acp"]),
		}
		if meta, ok := mm["_meta"].(map[string]any); ok {
			sc.MCP.Meta = meta
		}
	}
	out.Session = sc
	return out
}

func normalizeV1AgentCapabilities(caps map[string]any) AgentCapabilities {
	out := AgentCapabilities{}
	// v1 规范中 Stdio MCP 属于基线能力（不单独用 bool 开关关闭）。
	out.Session.MCP.Stdio = true
	if len(caps) == 0 {
		return out
	}
	if meta, ok := caps["_meta"].(map[string]any); ok {
		out.Meta = meta
	}
	out.Auth = capPresence(caps["auth"])
	out.Session.Load = boolFromAny(caps["loadSession"])

	if pm, ok := caps["promptCapabilities"].(map[string]any); ok {
		out.Session.Prompt = PromptCapabilities{
			Image:           boolFromAny(pm["image"]),
			Audio:           boolFromAny(pm["audio"]),
			EmbeddedContext: boolFromAny(pm["embeddedContext"]),
		}
		if meta, ok := pm["_meta"].(map[string]any); ok {
			out.Session.Prompt.Meta = meta
		}
	}
	if mm, ok := caps["mcpCapabilities"].(map[string]any); ok {
		out.Session.MCP.HTTP = boolFromAny(mm["http"])
		out.Session.MCP.SSE = boolFromAny(mm["sse"])
		out.Session.MCP.ACP = boolFromAny(mm["acp"])
		if meta, ok := mm["_meta"].(map[string]any); ok {
			out.Session.MCP.Meta = meta
		}
	}
	if sm, ok := caps["sessionCapabilities"].(map[string]any); ok {
		out.Session.Resume = capPresence(sm["resume"])
		out.Session.List = capPresence(sm["list"])
		out.Session.Close = capPresence(sm["close"])
		out.Session.Delete = capPresence(sm["delete"])
		out.Session.Fork = capPresence(sm["fork"])
		out.Session.AdditionalDirectories = capPresence(sm["additionalDirectories"])
		out.Session.SystemPrompt = capPresence(sm["systemPrompt"])
		if meta, ok := sm["_meta"].(map[string]any); ok {
			out.Session.Meta = meta
		}
	}
	return out
}

func decodeAuthMethod(raw json.RawMessage) (AuthMethod, bool) {
	var wire struct {
		Type        string          `json:"type"`
		MethodID    string          `json:"methodId"`
		ID          string          `json:"id"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Args        []string        `json:"args"`
		Env         json.RawMessage `json:"env"`
		Meta        map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return AuthMethod{}, false
	}
	methodID := strings.TrimSpace(wire.MethodID)
	if methodID == "" {
		methodID = strings.TrimSpace(wire.ID)
	}
	name := strings.TrimSpace(wire.Name)
	if methodID == "" || name == "" {
		return AuthMethod{}, false
	}
	typ := AuthMethodType(strings.ToLower(strings.TrimSpace(wire.Type)))
	if hasTerminalAuthMeta(wire.Meta) {
		// Qwen 等 v1 CLI 将终端认证藏在 _meta.type=="terminal" 或 _meta["terminal-auth"]!=nil 中，
		// 必须升级为 AuthMethodTypeTerminal，防止自动调 authenticate 清空用户已缓存凭据。
		typ = AuthMethodTypeTerminal
	} else if typ == "" {
		typ = AuthMethodTypeAgent
	}
	return AuthMethod{
		Type:        typ,
		MethodID:    methodID,
		Name:        name,
		Description: strings.TrimSpace(wire.Description),
		Args:        append([]string(nil), wire.Args...),
		Env:         decodeEnvVariables(wire.Env),
		Meta:        wire.Meta,
	}, true
}

func hasTerminalAuthMeta(meta map[string]any) bool {
	if len(meta) == 0 {
		return false
	}
	if rawType, ok := meta["type"].(string); ok && strings.EqualFold(strings.TrimSpace(rawType), string(AuthMethodTypeTerminal)) {
		return true
	}
	if ta, exists := meta["terminal-auth"]; exists && ta != nil {
		if b, isBool := ta.(bool); isBool {
			return b
		}
		return true
	}
	return false
}

func decodeEnvVariables(raw json.RawMessage) []EnvVariable {
	if !isNonNullJSON(raw) {
		return nil
	}
	var list []EnvVariable
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		return list
	}
	var kv map[string]string
	if json.Unmarshal(raw, &kv) == nil && len(kv) > 0 {
		keys := make([]string, 0, len(kv))
		for k := range kv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]EnvVariable, 0, len(keys))
		for _, k := range keys {
			out = append(out, EnvVariable{Name: k, Value: kv[k]})
		}
		return out
	}
	return nil
}

// EncodeAuthLoginRequest 将认证请求编码为对应版本的 RPC 方法名与载荷（v2: auth/login，v1: authenticate）。
// 严格禁止将 terminal 或 env_var 等非 agent 认证方式发送给协议登录端点。
func EncodeAuthLoginRequest(codec WireCodec, method AuthMethod, meta map[string]any) (string, map[string]any, error) {
	if method.IsTerminal() {
		return "", nil, errors.New("acpkit: terminal auth method must not be sent to protocol login")
	}
	if !method.IsAutoLoginEligible() {
		return "", nil, fmt.Errorf("acpkit: auth method %q (type=%q) is not eligible for protocol login", method.MethodID, method.Type)
	}
	methodID := strings.TrimSpace(method.MethodID)
	if methodID == "" {
		return "", nil, errors.New("acpkit: auth login requires non-empty methodId")
	}
	rpcMethod := "authenticate"
	if codec.IsV2() {
		rpcMethod = "auth/login"
	}
	payload := map[string]any{"methodId": methodID}
	if len(meta) > 0 {
		payload["_meta"] = meta
	}
	return rpcMethod, payload, nil
}

// EncodeAuthLogoutRequest 编码 v2 auth/logout 请求；v1 不支持协议级登出时返回错误。
func EncodeAuthLogoutRequest(codec WireCodec, meta map[string]any) (string, map[string]any, error) {
	if !codec.IsV2() {
		return "", nil, errors.New("acpkit: auth/logout is only supported on ACP v2")
	}
	payload := map[string]any{}
	if len(meta) > 0 {
		payload["_meta"] = meta
	}
	return "auth/logout", payload, nil
}

func capPresence(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case map[string]any:
		return true
	default:
		return false
	}
}

func boolFromAny(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

func isNonNullJSON(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}
