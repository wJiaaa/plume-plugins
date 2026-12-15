// wire_v1_test.go 覆盖 ACP v1/v2 逻辑单一线层边界的全部编解码与归一化契约：
// initialize 握手与能力归一化、auth/login 与 terminal 排斥、能力驱动恢复、ConfigOption（select+boolean）、
// 三档 MCP 服务器、多模态 ContentBlock（含 resource_link）、权限请求与征询编解码、ToolCall 增量合并及 Dialect。
package acpkit

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestEncodeInitializeRequestV1AndV2(t *testing.T) {
	info := Implementation{Name: "plume", Version: "0.3.0", Title: "Plume"}
	caps := DefaultClientCapabilities()

	v2Req, err := EncodeInitializeRequest(ProtocolVersionV2, info, caps, nil)
	if err != nil {
		t.Fatalf("encode v2 init: %v", err)
	}
	if v2Req["protocolVersion"] != ProtocolVersionV2 {
		t.Fatalf("v2 protocolVersion = %v, want 2", v2Req["protocolVersion"])
	}
	// v2 协商帧必须同时双写 v2（info/capabilities）与 v1（clientInfo/clientCapabilities），避免 v1 CLI 静默丢能力。
	if v2Req["info"] == nil || v2Req["clientInfo"] == nil {
		t.Fatalf("v2 init must dual-write info and clientInfo: %+v", v2Req)
	}
	v2Caps, _ := v2Req["capabilities"].(map[string]any)
	if _, hasFS := v2Caps["fs"]; hasFS {
		t.Fatalf("v2 capabilities must not emit deprecated fs: %+v", v2Caps)
	}
	if _, hasTerm := v2Caps["terminal"]; hasTerm {
		t.Fatalf("v2 capabilities must not emit deprecated terminal: %+v", v2Caps)
	}
	if _, hasAuth := v2Caps["auth"]; hasAuth {
		t.Fatalf("v2 capabilities must omit auth when TerminalAuth=false: %+v", v2Caps)
	}
	v2Sess, _ := v2Caps["session"].(map[string]any)
	if v2Sess == nil || v2Sess["notices"] == nil || v2Sess["compaction"] == nil {
		t.Fatalf("v2 capabilities.session must advertise notices and compaction: %+v", v2Caps)
	}
	v2CompatCaps, _ := v2Req["clientCapabilities"].(map[string]any)
	v2CompatFS, _ := v2CompatCaps["fs"].(map[string]any)
	v2CompatSess, _ := v2CompatCaps["session"].(map[string]any)
	if v2CompatFS["readTextFile"] != false || v2CompatFS["writeTextFile"] != false || v2CompatCaps["terminal"] != false {
		t.Fatalf("v2 dual-written clientCapabilities must hard-disable fs and terminal: %+v", v2CompatCaps)
	}
	if v2CompatSess == nil || v2CompatSess["notices"] == nil || v2CompatSess["compaction"] == nil {
		t.Fatalf("v2 dual-written clientCapabilities.session must advertise notices and compaction: %+v", v2CompatCaps)
	}
	elicit, _ := v2Caps["elicitation"].(map[string]any)
	if _, hasForm := elicit["form"]; !hasForm {
		t.Fatalf("v2 elicitation missing form: %+v", elicit)
	}
	if _, hasURL := elicit["url"]; !hasURL {
		t.Fatalf("v2 elicitation missing url: %+v", elicit)
	}

	v1Req, err := EncodeInitializeRequest(ProtocolVersionV1, info, caps, nil)
	if err != nil {
		t.Fatalf("encode v1 init: %v", err)
	}
	if v1Req["protocolVersion"] != ProtocolVersionV1 {
		t.Fatalf("v1 protocolVersion = %v, want 1", v1Req["protocolVersion"])
	}
	v1Caps, _ := v1Req["clientCapabilities"].(map[string]any)
	fsCaps, _ := v1Caps["fs"].(map[string]any)
	if fsCaps["readTextFile"] != false || fsCaps["writeTextFile"] != false || v1Caps["terminal"] != false {
		t.Fatalf("v1 clientCapabilities must hard-disable fs and terminal: %+v", v1Caps)
	}
}

func TestDecodeInitializeResponseV1V2AndHybrid(t *testing.T) {
	// 1. 标准 ACP v2 draft 握手响应。
	v2Raw := json.RawMessage(`{
		"protocolVersion": 2,
		"info": {"name": "v2-agent", "title": "V2 Agent", "version": "2.0.0"},
		"capabilities": {
			"auth": {},
			"session": {
				"prompt": {"image": {}, "audio": null, "embeddedContext": {}},
				"mcp": {"stdio": {}, "http": {}, "acp": {}},
				"delete": {},
				"fork": {},
				"additionalDirectories": {},
				"systemPrompt": {}
			}
		},
		"authMethods": [
			{"type": "agent", "methodId": "oauth", "name": "OAuth Login"},
			{"type": "terminal", "methodId": "cli", "name": "CLI Login", "args": ["login"], "env": [{"name": "FOO", "value": "bar"}]}
		]
	}`)
	v2Res, err := DecodeInitializeResponse(v2Raw)
	if err != nil {
		t.Fatalf("decode v2 init: %v", err)
	}
	if !v2Res.NegotiatedV2 || v2Res.ProtocolVersion != 2 || v2Res.AgentInfo.Name != "v2-agent" {
		t.Fatalf("unexpected v2 init identity: %+v", v2Res)
	}
	sc := v2Res.Capabilities.Session
	if !sc.Baseline || !sc.Resume || !sc.List || !sc.Close || !sc.Delete || !sc.Fork || !sc.AdditionalDirectories || !sc.SystemPrompt {
		t.Fatalf("v2 session capabilities not normalized: %+v", sc)
	}
	if !sc.Prompt.Image || sc.Prompt.Audio || !sc.Prompt.EmbeddedContext {
		t.Fatalf("v2 prompt capabilities mismatch: %+v", sc.Prompt)
	}
	if !sc.MCP.Stdio || !sc.MCP.HTTP || !sc.MCP.ACP {
		t.Fatalf("v2 mcp capabilities mismatch: %+v", sc.MCP)
	}
	if len(v2Res.AuthMethods) != 2 || v2Res.AuthMethods[0].IsTerminal() || !v2Res.AuthMethods[1].IsTerminal() || len(v2Res.AuthMethods[1].Env) != 1 {
		t.Fatalf("v2 authMethods mismatch: %+v", v2Res.AuthMethods)
	}

	// 2. 标准 v1 握手响应（扁平 MCP bool + loadSession + sessionCapabilities + id/map env）。
	v1Raw := json.RawMessage(`{
		"protocolVersion": 1,
		"agentInfo": {"name": "v1-agent", "version": "1.5.31"},
		"agentCapabilities": {
			"loadSession": true,
			"promptCapabilities": {"image": true, "audio": false, "embeddedContext": true},
			"mcpCapabilities": {"http": true, "sse": false, "acp": true},
			"sessionCapabilities": {"resume": {}, "list": {}, "close": {}}
		},
		"authMethods": [
			{"id": "google", "name": "Google"},
			{"type": "terminal", "id": "term-login", "name": "Terminal", "env": {"B": "2", "A": "1"}}
		]
	}`)
	v1Res, err := DecodeInitializeResponse(v1Raw)
	if err != nil {
		t.Fatalf("decode v1 init: %v", err)
	}
	if v1Res.NegotiatedV2 || v1Res.ProtocolVersion != 1 || v1Res.AgentInfo.Name != "v1-agent" {
		t.Fatalf("unexpected v1 init identity: %+v", v1Res)
	}
	if !v1Res.Capabilities.Session.Load || !v1Res.Capabilities.Session.Resume || !v1Res.Capabilities.Session.MCP.Stdio || !v1Res.Capabilities.Session.MCP.HTTP || !v1Res.Capabilities.Session.MCP.ACP {
		t.Fatalf("v1 normalized capabilities mismatch: %+v", v1Res.Capabilities)
	}
	if len(v1Res.AuthMethods) != 2 || v1Res.AuthMethods[0].MethodID != "google" || v1Res.AuthMethods[0].Type != AuthMethodTypeAgent {
		t.Fatalf("v1 authMethods[0] mismatch: %+v", v1Res.AuthMethods)
	}
	if !v1Res.AuthMethods[1].IsTerminal() || len(v1Res.AuthMethods[1].Env) != 2 || v1Res.AuthMethods[1].Env[0].Name != "A" {
		t.Fatalf("v1 terminal env map must sort deterministically: %+v", v1Res.AuthMethods[1])
	}

	// 3. 混合响应（protocolVersion=2 但返回 v1 agentInfo/agentCapabilities）：判为 v1 线层但保留 resume 能力。
	hybridRaw := json.RawMessage(`{
		"protocolVersion": 2,
		"agentInfo": {"name": "agy", "version": "1.5.31"},
		"agentCapabilities": {"sessionCapabilities": {"resume": {}}}
	}`)
	hybridRes, err := DecodeInitializeResponse(hybridRaw)
	if err != nil {
		t.Fatalf("decode hybrid init: %v", err)
	}
	if hybridRes.NegotiatedV2 || !hybridRes.Capabilities.Session.Resume {
		t.Fatalf("hybrid v1-shaped response must keep NegotiatedV2=false with Resume=true: %+v", hybridRes)
	}
}

func TestEncodeAuthLoginTerminalRejectionAndLogout(t *testing.T) {
	v2Codec := NewWireCodecForVersion(ProtocolVersionV2)
	v1Codec := NewWireCodecForVersion(ProtocolVersionV1)
	agentMethod := AuthMethod{Type: AuthMethodTypeAgent, MethodID: "oauth-1", Name: "OAuth"}
	termMethod := AuthMethod{Type: AuthMethodTypeTerminal, MethodID: "cli-login", Name: "CLI"}

	m2, p2, err := EncodeAuthLoginRequest(v2Codec, agentMethod, nil)
	if err != nil || m2 != "auth/login" || p2["methodId"] != "oauth-1" {
		t.Fatalf("v2 auth/login failed: method=%q payload=%+v err=%v", m2, p2, err)
	}
	m1, p1, err := EncodeAuthLoginRequest(v1Codec, agentMethod, nil)
	if err != nil || m1 != "authenticate" || p1["methodId"] != "oauth-1" {
		t.Fatalf("v1 authenticate failed: method=%q payload=%+v err=%v", m1, p1, err)
	}
	if _, _, err := EncodeAuthLoginRequest(v2Codec, termMethod, nil); err == nil {
		t.Fatal("terminal auth method must be rejected on v2 auth/login")
	}
	if _, _, err := EncodeAuthLoginRequest(v1Codec, termMethod, nil); err == nil {
		t.Fatal("terminal auth method must be rejected on v1 authenticate")
	}

	logoutM, _, err := EncodeAuthLogoutRequest(v2Codec, nil)
	if err != nil || logoutM != "auth/logout" {
		t.Fatalf("v2 auth/logout failed: method=%q err=%v", logoutM, err)
	}
	if _, _, err := EncodeAuthLogoutRequest(v1Codec, nil); err == nil {
		t.Fatal("v1 must reject auth/logout")
	}
}

func TestSessionRecoveryMCPContentBlocksAndConfigOptions(t *testing.T) {
	// 1. 严格按能力选择恢复方法（不按版本号硬切）。
	if got := SelectSessionRecoveryMethods(AgentCapabilities{Session: SessionCapabilities{Baseline: true, Resume: true}}); !slices.Equal(got, []string{"session/resume"}) {
		t.Fatalf("v2 resume-only caps = %v", got)
	}
	if got := SelectSessionRecoveryMethods(AgentCapabilities{Session: SessionCapabilities{Load: true}}); !slices.Equal(got, []string{"session/load"}) {
		t.Fatalf("v1 load-only caps = %v", got)
	}
	if got := SelectSessionRecoveryMethods(AgentCapabilities{Session: SessionCapabilities{Resume: true, Load: true}}); !slices.Equal(got, []string{"session/resume", "session/load"}) {
		t.Fatalf("dual caps = %v", got)
	}
	if got := SelectSessionRecoveryMethods(AgentCapabilities{}); !slices.Equal(got, []string{"session/resume", "session/load"}) {
		t.Fatalf("legacy unadvertised caps = %v", got)
	}

	// 2. session/resume 的 replayFrom 仅发于 v2 session/resume，additionalDirectories 按能力门控。
	v2Codec := NewWireCodecForVersion(ProtocolVersionV2)
	v1Codec := NewWireCodecForVersion(ProtocolVersionV1)
	capsWithDirs := AgentCapabilities{Session: SessionCapabilities{Baseline: true, Resume: true, AdditionalDirectories: true}}
	capsNoDirs := AgentCapabilities{Session: SessionCapabilities{Load: true}}

	r2, err := EncodeSessionResumeRequest(v2Codec, capsWithDirs, "session/resume", SessionResumeParams{
		SessionID:             "s-1",
		CWD:                   "/work/repo",
		AdditionalDirectories: []string{"/work/extra"},
		ReplayFrom:            &ReplayFrom{Type: "start"},
	})
	if err != nil {
		t.Fatalf("encode v2 resume: %v", err)
	}
	if _, hasReplay := r2["replayFrom"]; !hasReplay {
		t.Fatalf("v2 session/resume must include replayFrom: %+v", r2)
	}
	if _, hasDirs := r2["additionalDirectories"]; !hasDirs {
		t.Fatalf("v2 session/resume must include additionalDirectories when supported: %+v", r2)
	}

	r1, err := EncodeSessionResumeRequest(v1Codec, capsNoDirs, "session/load", SessionResumeParams{
		SessionID:             "s-1",
		CWD:                   "/work/repo",
		AdditionalDirectories: []string{"/work/extra"},
		ReplayFrom:            &ReplayFrom{Type: "start"},
	})
	if err != nil {
		t.Fatalf("encode v1 load: %v", err)
	}
	if _, hasReplay := r1["replayFrom"]; hasReplay {
		t.Fatalf("v1 session/load must not include replayFrom: %+v", r1)
	}
	if _, hasDirs := r1["additionalDirectories"]; hasDirs {
		t.Fatalf("additionalDirectories must be omitted when capability absent: %+v", r1)
	}

	// 3. 三档 MCP 编码：v1 Stdio 不带 type 且必填 args/env 数组，v2 Stdio 带 type: "stdio"。
	srvs := []MCPServer{
		NewHTTPMCPServer("plume-http", "http://127.0.0.1:1234/mcp", nil),
		NewACPMCPServer("plume-acp", "srv-1"),
		NewStdioMCPServer("plume-stdio", "/bin/plume-plugin", nil, nil),
	}
	mcpV1, err := EncodeMCPServers(v1Codec, srvs)
	if err != nil || len(mcpV1) != 3 {
		t.Fatalf("encode v1 mcp: len=%d err=%v", len(mcpV1), err)
	}
	if _, hasType := mcpV1[2]["type"]; hasType {
		t.Fatalf("v1 stdio mcp server must omit type field: %+v", mcpV1[2])
	}
	if mcpV1[2]["args"] == nil || mcpV1[2]["env"] == nil {
		t.Fatalf("v1 stdio mcp server must include non-nil args and env: %+v", mcpV1[2])
	}
	mcpV2, err := EncodeMCPServers(v2Codec, srvs)
	if err != nil || mcpV2[2]["type"] != "stdio" || mcpV2[1]["type"] != "acp" || mcpV2[1]["serverId"] != "srv-1" {
		t.Fatalf("v2 mcp servers mismatch: %+v err=%v", mcpV2, err)
	}

	// 4. ContentBlock 覆盖 text/image/audio/resource/resource_link 五种类型。
	sz := int64(4096)
	blocks := []ContentBlock{
		{Type: ContentTypeText, Text: "hello"},
		{Type: ContentTypeImage, Data: "YWJj", MimeType: "image/png"},
		{Type: ContentTypeAudio, Data: "ZGVm", MimeType: "audio/wav"},
		{Type: ContentTypeResource, Resource: &EmbeddedResource{URI: "file:///a.go", MimeType: "text/plain", Text: "package a"}},
		{Type: ContentTypeResourceLink, Name: "spec.md", URI: "file:///spec.md", Title: "Spec", MimeType: "text/markdown", Size: &sz},
	}
	encBlocks, err := EncodeContentBlocks(blocks)
	if err != nil || len(encBlocks) != 5 || encBlocks[4]["type"] != ContentTypeResourceLink || encBlocks[4]["name"] != "spec.md" {
		t.Fatalf("encode content blocks failed: %+v err=%v", encBlocks, err)
	}

	// 5. ConfigOption 解码兼容 v1 id/group 与 v2 configId/groupId + boolean，以及 set_config_option 编码与排序。
	cfgRaw := json.RawMessage(`[
		{"id":"model","name":"Model","category":"model","type":"select","currentValue":"m1","options":[{"group":"g1","name":"Fast","options":[{"value":"m1","name":"M1"},{"value":"m2","name":"M2"}]}]},
		{"configId":"mode","name":"Mode","category":"mode","type":"select","currentValue":"ask","options":[{"groupId":"modes","name":"Modes","options":[{"value":"ask","name":"Ask"},{"value":"auto","name":"Auto"}]}]},
		{"configId":"thinking","name":"Thinking","category":"thought_level","type":"boolean","currentValue":false}
	]`)
	opts, err := DecodeConfigOptions(cfgRaw)
	if err != nil || len(opts) != 3 {
		t.Fatalf("decode config options: %+v err=%v", opts, err)
	}
	if opts[0].ConfigID != "model" || opts[0].Options[0].GroupID != "g1" || !opts[2].IsBoolean() || opts[2].BoolValue() {
		t.Fatalf("unexpected decoded config options: %+v", opts)
	}

	planned := PlanOrderedConfigUpdates(opts, []ConfigOptionSetValue{
		NewBoolConfigValue("thinking", true),
		NewSelectConfigValue("model", "m1"), // 未变化，应跳过
		NewSelectConfigValue("mode", "auto"),
		NewSelectConfigValue("custom_flag", "on"),
	})
	if len(planned) != 3 || planned[0].ConfigID != "mode" || planned[1].ConfigID != "thinking" || planned[2].ConfigID != "custom_flag" {
		t.Fatalf("unexpected planned config order: %+v", planned)
	}

	setV2Select, err := EncodeSetConfigOptionRequest(v2Codec, "s-1", NewSelectConfigValue("mode", "auto"))
	if err != nil || setV2Select["type"] != "id" || setV2Select["value"] != "auto" {
		t.Fatalf("v2 select set_config_option mismatch: %+v err=%v", setV2Select, err)
	}
	setV1Select, err := EncodeSetConfigOptionRequest(v1Codec, "s-1", NewSelectConfigValue("mode", "auto"))
	if err != nil || setV1Select["value"] != "auto" {
		t.Fatalf("v1 select set_config_option mismatch: %+v err=%v", setV1Select, err)
	}
	if _, hasType := setV1Select["type"]; hasType {
		t.Fatalf("v1 select set_config_option must omit type: %+v", setV1Select)
	}
	setBool, err := EncodeSetConfigOptionRequest(v2Codec, "s-1", NewBoolConfigValue("thinking", true))
	if err != nil || setBool["type"] != "boolean" || setBool["value"] != true {
		t.Fatalf("boolean set_config_option mismatch: %+v err=%v", setBool, err)
	}
}

func TestPermissionElicitationToolMergeAndDialect(t *testing.T) {
	// 1. v1 toolCall 权限请求归一。
	v1PermRaw := json.RawMessage(`{
		"sessionId": "s-1",
		"toolCall": {"toolCallId": "tc-1", "title": "Write main.go", "kind": "edit", "locations": [{"path": "/work/main.go", "line": 10}]},
		"options": [{"optionId": "allow_once", "name": "Allow Once", "kind": "allow_once"}]
	}`)
	p1, err := DecodePermissionRequest(v1PermRaw)
	if err != nil || p1.ToolCall == nil || p1.Subject == nil || p1.Subject.Type != PermissionSubjectToolCall || p1.Title != "Write main.go" {
		t.Fatalf("v1 permission decode failed: %+v err=%v", p1, err)
	}

	// 2. v2 command subject 权限请求归一。
	v2PermRaw := json.RawMessage(`{
		"sessionId": "s-2",
		"title": "Run tests",
		"description": "Execute go test",
		"subject": {"type": "command", "command": "go test ./...", "cwd": "/work/repo", "toolCallId": "tc-2"},
		"options": [{"optionId": "opt-1", "name": "Allow", "kind": "allow_once"}]
	}`)
	p2, err := DecodePermissionRequest(v2PermRaw)
	if err != nil || p2.Subject == nil || p2.Subject.Type != PermissionSubjectCommand || p2.Subject.Command.Command != "go test ./..." {
		t.Fatalf("v2 command permission decode failed: %+v err=%v", p2, err)
	}

	// 3. 权限响应编码。
	selResp, err := EncodePermissionResponse(PermissionOutcome{Outcome: "selected", OptionID: "opt-1"})
	if err != nil {
		t.Fatalf("encode selected permission: %v", err)
	}
	inner, _ := selResp["outcome"].(map[string]any)
	if inner["outcome"] != "selected" || inner["optionId"] != "opt-1" {
		t.Fatalf("unexpected permission response: %+v", selResp)
	}
	if _, err := EncodePermissionResponse(PermissionOutcome{Outcome: "selected"}); err == nil {
		t.Fatal("selected permission without optionId must fail")
	}

	// 4. Elicitation form / url / complete 编解码。
	urlElicitRaw := json.RawMessage(`{"mode":"url","requestId":42,"elicitationId":"el-1","url":"https://auth.example.com/start","message":"Complete sign-in"}`)
	elURL, err := DecodeElicitationCreateRequest(urlElicitRaw)
	if err != nil || elURL.Mode != ElicitationModeURL || elURL.RequestID != "42" || elURL.ElicitationID != "el-1" {
		t.Fatalf("url elicitation decode failed: %+v err=%v", elURL, err)
	}
	elComp, err := DecodeElicitationCompleteNotification(json.RawMessage(`{"elicitationId":"el-1"}`))
	if err != nil || elComp.ElicitationID != "el-1" {
		t.Fatalf("elicitation/complete decode failed: %+v err=%v", elComp, err)
	}
	elResp, err := EncodeElicitationCreateResponse(ElicitationResult{Action: "accept", Content: map[string]any{"q1": "yes"}})
	if err != nil || elResp["action"] != "accept" {
		t.Fatalf("elicitation response encode failed: %+v err=%v", elResp, err)
	}

	// 5. ToolCall 增量合并保留旧 locations 并在更新 rawInput/status 时无损累加。
	var merged ToolCall
	v2Codec := NewWireCodecForVersion(ProtocolVersionV2)
	upd1, err := DecodeToolCallUpdate(v2Codec, json.RawMessage(`{"toolCallId":"tc-9","name":"edit_file","status":"pending","locations":[{"path":"/a.go"}],"rawInput":{"path":"/a.go"}}`))
	if err != nil {
		t.Fatalf("decode upd1: %v", err)
	}
	upd2, err := DecodeToolCallUpdate(v2Codec, json.RawMessage(`{"toolCallId":"tc-9","status":"in_progress","rawInput":{"preview":"ok"}}`))
	if err != nil {
		t.Fatalf("decode upd2: %v", err)
	}
	merged.ApplyUpdate(upd1)
	merged.ApplyUpdate(upd2)
	if merged.Name != "edit_file" || merged.Status != "in_progress" || len(merged.Locations) != 1 || merged.RawInput["path"] != "/a.go" || merged.RawInput["preview"] != "ok" {
		t.Fatalf("ToolCall incremental merge mismatch: %+v", merged)
	}

	// 5b. 非对象 rawInput（如字符串/数组，符合 Schema "rawInput": {}）不得导致权限或工具更新解码失败。
	nonObjPerm, err := DecodePermissionRequest(json.RawMessage(`{
		"sessionId": "s-3",
		"toolCall": {"toolCallId": "tc-str", "title": "Run", "rawInput": "git status"},
		"options": [{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"}]
	}`))
	if err != nil || nonObjPerm.ToolCall == nil || nonObjPerm.ToolCall.RawInput["_raw"] != "git status" {
		t.Fatalf("non-object rawInput decode failed: %+v err=%v", nonObjPerm, err)
	}

	// 6. BaseDialect.ResolveSystemPromptDelivery 消费归一化 Capabilities。
	deliv := ResolveSystemPromptDelivery(BaseDialect{}, &InitializeResult{
		Capabilities: AgentCapabilities{Session: SessionCapabilities{SystemPrompt: true}},
	}, "follow rules")
	if deliv.V2Param == nil || deliv.V2Param.Mode != "append" || len(deliv.V2Param.Content) != 1 {
		t.Fatalf("expected native systemPrompt delivery: %+v", deliv)
	}
}

type stubMetaDialect struct {
	BaseDialect
	meta map[string]any
}

func (d stubMetaDialect) ClientCapabilitiesMeta() map[string]any { return d.meta }

func TestWave3CDialectMetaExtraFieldsNullClearAndEffortOrder(t *testing.T) {
	// 1. B1: ClientCapabilitiesDialect 浅合并至 initialize capabilities._meta，不改原 map。
	origCaps := DefaultClientCapabilities()
	origCaps.Meta = map[string]any{"explicit": "keep"}
	dialect := stubMetaDialect{meta: map[string]any{
		"opencode/child-session-updates": true,
		"explicit":                       "overridden-by-caller",
	}}
	v2Init, err := EncodeInitializeRequestForDialect(ProtocolVersionV2, Implementation{Name: "plume", Version: "0.3.0"}, origCaps, dialect, nil)
	if err != nil {
		t.Fatalf("EncodeInitializeRequestForDialect: %v", err)
	}
	capsMap, _ := v2Init["capabilities"].(map[string]any)
	metaMap, _ := capsMap["_meta"].(map[string]any)
	if metaMap["opencode/child-session-updates"] != true || metaMap["explicit"] != "keep" {
		t.Fatalf("unexpected merged clientCapabilities._meta: %+v", metaMap)
	}
	if _, leaked := origCaps.Meta["opencode/child-session-updates"]; leaked {
		t.Fatal("MergeDialectClientCapabilitiesMeta mutated caller caps.Meta")
	}

	// 2. B1: PermissionOutcome.ExtraFields 编入顶层且禁止覆盖保留键 "outcome"。
	permResp, err := EncodePermissionResponse(PermissionOutcome{
		Outcome:  "selected",
		OptionID: "proceed_once",
		ExtraFields: map[string]any{
			"answers": map[string]string{"0": "yes"},
			"outcome": "forged",
		},
	})
	if err != nil {
		t.Fatalf("EncodePermissionResponse with ExtraFields: %v", err)
	}
	outObj, ok := permResp["outcome"].(map[string]any)
	if !ok || outObj["outcome"] != "selected" || outObj["optionId"] != "proceed_once" {
		t.Fatalf("reserved outcome key was overwritten: %+v", permResp)
	}
	answers, _ := permResp["answers"].(map[string]string)
	if answers["0"] != "yes" {
		t.Fatalf("ExtraFields answers missing: %+v", permResp)
	}

	// 3. B2: ToolCallUpdate 区分 v2 显式 null 清空与 v1 显式 null 保持原值不变。
	v2Codec := NewWireCodecForVersion(ProtocolVersionV2)
	v1Codec := NewWireCodecForVersion(ProtocolVersionV1)
	var tc ToolCall
	uInit, err := DecodeToolCallUpdate(v2Codec, json.RawMessage(`{"toolCallId":"tc-null","name":"bash","title":"Run","kind":"execute","status":"running","rawInput":{"cmd":"ls"},"locations":[{"path":"/a.go"}],"content":[{"type":"text","text":"hi"}]}`))
	if err != nil {
		t.Fatalf("decode init tool call: %v", err)
	}
	tc.ApplyUpdate(uInit)
	// v1 显式 null 绝不清空字段。
	uV1Null, err := DecodeToolCallUpdate(v1Codec, json.RawMessage(`{"toolCallId":"tc-null","title":null,"locations":null,"rawInput":null}`))
	if err != nil {
		t.Fatalf("decode v1 null update: %v", err)
	}
	tc.ApplyUpdate(uV1Null)
	if tc.Title != "Run" || len(tc.Locations) != 1 || tc.RawInput["cmd"] != "ls" {
		t.Fatalf("v1 explicit null must preserve existing fields: %+v", tc)
	}
	// v2 显式 null 精确清空对应字段，省略字段保持不变。
	uClear, err := DecodeToolCallUpdate(v2Codec, json.RawMessage(`{"toolCallId":"tc-null","title":null,"locations":null,"rawInput":null}`))
	if err != nil {
		t.Fatalf("decode null-clear update: %v", err)
	}
	tc.ApplyUpdate(uClear)
	if tc.Title != "" || tc.Locations != nil || tc.RawInput != nil {
		t.Fatalf("v2 explicit null must clear fields: %+v", tc)
	}
	if tc.Name != "bash" || tc.Kind != "execute" || tc.Status != "running" || len(tc.Content) != 1 {
		t.Fatalf("omitted fields must be preserved: %+v", tc)
	}

	// 4. B6: PlanOrderedConfigUpdates 将 effortLevel / effort_level 排在 model 之后、普通项之前。
	ordered := PlanOrderedConfigUpdates(nil, []ConfigOptionSetValue{
		NewSelectConfigValue("zeta_flag", "1"),
		NewSelectConfigValue("effortLevel", "high"),
		NewSelectConfigValue("model", "claude-4"),
		NewSelectConfigValue("mode", "ask"),
	})
	if len(ordered) != 4 || ordered[0].ConfigID != "mode" || ordered[1].ConfigID != "model" || ordered[2].ConfigID != "effortLevel" || ordered[3].ConfigID != "zeta_flag" {
		t.Fatalf("unexpected effortLevel config order: %+v", ordered)
	}
}
