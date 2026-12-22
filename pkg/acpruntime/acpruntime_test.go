package acpruntime

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestCompareSemverAndParseVersion(t *testing.T) {
	if got := ParseVersionOutput("gemini-cli v0.68.2-beta.1 (linux)"); got != "0.68.2-beta.1" {
		t.Fatalf("ParseVersionOutput=%q want 0.68.2-beta.1", got)
	}
	if got := ParseVersionOutput("1.5.22"); got != "1.5.22" {
		t.Fatalf("ParseVersionOutput=%q want 1.5.22", got)
	}
	cmp, err := CompareSemver("1.5.22", "1.5.21")
	if err != nil || cmp <= 0 {
		t.Fatalf("expected 1.5.22 > 1.5.21, got cmp=%d err=%v", cmp, err)
	}
	cmp, err = CompareSemver("0.68.0-rc.1", "0.68.0")
	if err != nil || cmp >= 0 {
		t.Fatalf("expected prerelease < release, got cmp=%d err=%v", cmp, err)
	}
}

func TestSettingsValidationAndSingleEngineUI(t *testing.T) {
	if _, err := ValidateOverridePath("relative/bin"); err == nil {
		t.Fatal("expected relative override path rejected")
	}
	if _, err := ValidateOverridePath("/usr/local/../bin/agy"); err == nil {
		t.Fatal("expected traversal override path rejected")
	}
	if got, err := ValidateOverridePath("/opt/homebrew/bin/gemini"); err != nil || got != "/opt/homebrew/bin/gemini" {
		t.Fatalf("valid path failed: got=%q err=%v", got, err)
	}
	if _, err := ValidateAutoTitleMode("invalid"); err == nil {
		t.Fatal("expected invalid auto title mode rejected")
	}
	if _, err := ValidateDisconnectMaxRetries(9); err == nil {
		t.Fatal("expected disconnect max retries > 5 rejected")
	}
	if got, err := ValidateDisconnectMaxRetries(0); err != nil || got != DefaultDisconnectMaxRetries {
		t.Fatalf("expected 0 normalized to default %d, got %d err=%v", DefaultDisconnectMaxRetries, got, err)
	}
	if !defaultSettings().DisconnectRecoveryEnabled || defaultSettings().DisconnectMaxRetries != DefaultDisconnectMaxRetries {
		t.Fatalf("unexpected default disconnect recovery settings: %+v", defaultSettings())
	}
	if _, err := ValidateSSEStallThresholdSec(30); err == nil {
		t.Fatal("expected threshold < 60 rejected")
	}
	if _, err := ValidateSSEStallMaxRetries(9); err == nil {
		t.Fatal("expected max retries > 5 rejected")
	}

	// 验证不支持 autoTitle 和 SSE stall recovery 的精简单引擎设置页不会暴露无关控件。
	thinDoc := BuildNativeSettingsDocument(NativeSettingsState{
		SlotID: "gemini-settings",
		Engine: EngineSpec{
			ID:                       "gemini",
			DisplayName:              "Gemini CLI (ACP)",
			Binary:                   "gemini",
			MinVersion:               "0.68.0",
			SupportsAutoTitle:        false,
			SupportsSSEStallRecovery: false,
			AuthGuideZh:              "终端运行 `gemini` 后执行 `/auth`。",
		},
		Locale: "zh-Hans",
		CLI:    VersionCheckResult{Found: true, Supported: true, Version: "0.70.0", Path: "/opt/bin/gemini"},
	})
	rawThin, _ := json.Marshal(thinDoc)
	thinStr := string(rawThin)
	if !strings.Contains(thinStr, FieldOverridePath) {
		t.Fatalf("expected override_path field in thin engine settings: %s", thinStr)
	}
	if !strings.Contains(thinStr, FieldDisconnectRecoveryEnabled) || !strings.Contains(thinStr, FieldDisconnectMaxRetries) {
		t.Fatalf("expected disconnect recovery fields in all ACP engine settings: %s", thinStr)
	}
	if strings.Contains(thinStr, FieldAutoTitleMode) {
		t.Fatalf("unexpected auto_title_mode field in Gemini settings")
	}
	if strings.Contains(thinStr, FieldSSEStallRecoveryEnabled) {
		t.Fatalf("unexpected sse_stall_recovery_enabled field in Gemini settings")
	}

	// 验证完整引擎（带 autoTitle、SSE stall recovery 与 Quota）全部正确渲染。
	fullDoc := BuildNativeSettingsDocument(NativeSettingsState{
		SlotID: "antigravity-settings",
		Engine: EngineSpec{
			ID:                       "antigravity",
			DisplayName:              "Antigravity (ACP)",
			Binary:                   "agy",
			MinVersion:               "1.5.22",
			SupportsAutoTitle:        true,
			SupportsSSEStallRecovery: true,
		},
		Locale: "en",
		CLI:    VersionCheckResult{Found: true, Supported: true, Version: "1.6.0", Path: "/usr/local/bin/agy"},
		QuotaKPI: &enginekit.KPISpec{
			Key:   "Antigravity quota",
			Value: "85% left",
			Tone:  uischema.ToneSuccess,
		},
		QuotaSection: &enginekit.QuotaSectionSpec{
			ActionID: ActionQueryUsage,
		},
	})
	rawFull, _ := json.Marshal(fullDoc)
	fullStr := string(rawFull)
	for _, want := range []string{FieldOverridePath, FieldAutoTitleMode, FieldSSEStallRecoveryEnabled, "Antigravity quota"} {
		if !strings.Contains(fullStr, want) {
			t.Fatalf("expected %q in full engine settings doc", want)
		}
	}
}

func TestNormalizeToolAndTodosAndFileMentions(t *testing.T) {
	norm := NormalizeToolUpdate(map[string]any{
		"toolCallId": "tc-1",
		"name":       "Run run_command",
		"kind":       "execute",
		"status":     "completed",
		"rawInput": map[string]any{
			"CommandLine": "/bin/zsh -lc 'echo hello'",
			"Cwd":         "/tmp/proj",
		},
		"rawOutput": map[string]any{
			"stdout":   "hello",
			"exitCode": float64(2),
		},
	})
	if norm.ToolName != "bash" {
		t.Fatalf("ToolName=%q want bash", norm.ToolName)
	}
	if got, _ := norm.RawInput["command"].(string); got != "echo hello" {
		t.Fatalf("unwrapped command=%q want 'echo hello'", got)
	}
	if !norm.IsError || norm.Status != "failed" {
		t.Fatalf("non-zero exit code should flip status to failed/isError, got status=%q isErr=%v", norm.Status, norm.IsError)
	}

	todos := ConvertPlanEntriesToTodos([]acpkit.PlanEntry{
		{Content: "Inspect", Status: "completed"},
		{Content: "Edit", Status: "cancelled"},
	})
	if len(todos) != 2 || todos[0]["status"] != "completed" || todos[1]["status"] != "skipped" {
		t.Fatalf("unexpected converted todos: %+v", todos)
	}

	tmpDir := t.TempDir()
	okFile := filepath.Join(tmpDir, "notes.md")
	if err := os.WriteFile(okFile, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(tmpDir, "escape.txt")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}

	links := ExtractFileMentionResourceLinks("check @notes.md, @notes.md and @escape.txt", tmpDir, nil, nil)
	if len(links) != 1 || links[0].Name != "notes.md" || links[0].Type != "resource_link" {
		t.Fatalf("expected only safe deduplicated notes.md link, got %+v", links)
	}
}

func TestSingleEngineDiscoveryAndMismatchRejection(t *testing.T) {
	cfg := Config{
		Identity: pluginapi.Identity{
			ID:      "com.plumeai.demo",
			Version: "0.1.0",
			API:     APIVersionRange,
		},
		Engine: EngineSpec{
			ID:                "demo",
			DisplayName:       "Demo (ACP)",
			Binary:            "demo-cli",
			KeepsEverySession: true,
		},
		Hooks: EngineHooks{
			DiscoverModels: func(_ context.Context, _ string, cli VersionCheckResult, _ SpawnFunc) (DiscoveredCatalog, bool, error) {
				return DiscoveredCatalog{
					SchemaVersion:  CatalogCacheSchemaVersion,
					EngineID:       "demo",
					Fingerprint:    cli.Fingerprint,
					Version:        "1.0.0",
					DefaultModelID: "default",
					Models:         []DiscoveredModel{{ID: "default", Name: "Default", SupportsVision: true}},
					FetchedAtMs:    time.Now().UnixMilli(),
				}, true, nil
			},
		},
		Options: Options{
			Resolve: func(_ context.Context, _ enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
				return enginekit.ResolveResult{Found: true, Path: "/usr/local/bin/demo-cli", Fingerprint: "fp-demo-1", Platform: "darwin-arm64"}, nil
			},
		},
	}

	srv, plug, err := NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()
	if srv.Identity().ID != "com.plumeai.demo" {
		t.Fatalf("unexpected identity: %+v", srv.Identity())
	}

	// 跨引擎 ID 请求必须被明确拒绝。
	if _, err := plug.listModels(context.Background(), pluginapi.EngineModelsRequest{EngineID: "other"}, nil); err == nil {
		t.Fatal("expected foreign engineID rejected")
	}

	// 本引擎合成默认目录可返回且不写入持久化缓存。
	resp, err := plug.listModels(context.Background(), pluginapi.EngineModelsRequest{EngineID: "demo"}, nil)
	if err != nil {
		t.Fatalf("listModels failed: %v", err)
	}
	if len(resp.Models) != 1 || resp.Models[0].ModelID != "default" || resp.Models[0].EngineID != "demo" {
		t.Fatalf("unexpected models: %+v", resp.Models)
	}
	if _, ok := plug.catalogCache.Peek(); ok {
		t.Fatal("synthetic default catalog must not be cached")
	}

	// 不支持 steer 的引擎在入口立即秒拒。
	steerResp, err := plug.steerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{TurnID: "t1", Text: "hi"}, nil)
	if err != nil || steerResp.Accepted {
		t.Fatalf("expected steer rejected when SupportsSteer=false, got resp=%+v err=%v", steerResp, err)
	}
}

func TestStreamHooksAndNoticeRedaction(t *testing.T) {
	st := newTurnStreamState(
		"com.plumeai.demo",
		context.Background(),
		pluginsdk.EngineTurnRun{},
		EngineSpec{ID: "demo", DisplayName: "Demo (ACP)", InsertParagraphBreakAfterUsage: true},
		EngineHooks{
			ShouldDropToolUpdate: func(upd acpkit.RawSessionUpdate) bool {
				meta, _ := upd["_meta"].(map[string]any)
				return meta["phase"] == "preparing"
			},
			HandleSessionInfoMeta: func(meta map[string]any, knownWin int) SessionInfoMetaResult {
				if pct, ok := meta["pct"].(float64); ok && knownWin > 0 {
					return SessionInfoMetaResult{HasContextEst: true, ContextUsed: int(float64(knownWin) * pct / 100), ContextWindow: knownWin}
				}
				return SessionInfoMetaResult{}
			},
		},
		acpkit.ApprovalBridgeContext{},
	)
	defer st.dispose()
	st.seedContextWindow(100000)

	// 验证 preparing 占位被丢弃，不进入 tools 映射。
	st.handleSessionUpdate(acpkit.RawSessionUpdate{
		"sessionUpdate": "tool_call",
		"toolCallId":    "tc-prep",
		"_meta":         map[string]any{"phase": "preparing"},
	})
	if st.activeForegroundToolCount() != 0 {
		t.Fatal("preparing placeholder must be dropped")
	}

	// 验证 HandleSessionInfoMeta 正确折算真实窗口并更新 peakContextTokens。
	st.handleSessionUpdate(acpkit.RawSessionUpdate{
		"sessionUpdate": "session_info_update",
		"_meta":         map[string]any{"pct": float64(42)},
	})
	if st.peakTokens() != 42000 {
		t.Fatalf("peakTokens=%d want 42000", st.peakTokens())
	}

	// 验证令牌脱敏。
	redacted := RedactVerificationTokens(`{"validation_url": "https://accounts.google.com/v3/signin/continue?plt=SECRET123"}`)
	if strings.Contains(redacted, "SECRET123") {
		t.Fatalf("expected token redacted, got %q", redacted)
	}
}

// fakePipeProcess 供离线测试短命令输出解析。
type fakePipeProcess struct {
	stdout string
	stderr string
	err    error
}

func (f *fakePipeProcess) Stdin() io.WriteCloser         { return nopWriteCloser{} }
func (f *fakePipeProcess) CloseStdin() error             { return nil }
func (f *fakePipeProcess) Stdout() io.ReadCloser         { return io.NopCloser(strings.NewReader(f.stdout)) }
func (f *fakePipeProcess) Stderr() io.ReadCloser         { return io.NopCloser(strings.NewReader(f.stderr)) }
func (f *fakePipeProcess) PID() int                      { return 1 }
func (f *fakePipeProcess) TempDir() string               { return "" }
func (f *fakePipeProcess) Wait() error                   { return f.err }
func (f *fakePipeProcess) Terminate(time.Duration) error { return nil }
func (f *fakePipeProcess) Kill() error                   { return nil }
func (f *fakePipeProcess) ResolvedCWD() string           { return "" }

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

func TestRunShortCommandAndModelListParsing(t *testing.T) {
	out, _, err := RunShortCommandOutput(context.Background(), func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return &fakePipeProcess{stdout: "model-a\nmodel-truncated...\nmodel-b\n"}, nil
	}, enginekit.ProcessSpec{Binary: "qwen", Args: []string{"--list-models"}}, time.Second, 4096)
	if err != nil {
		t.Fatalf("RunShortCommandOutput failed: %v", err)
	}
	models := ParseModelListLines(out, true)
	if len(models) != 2 || models[0].ID != "model-a" || models[1].ID != "model-b" {
		t.Fatalf("unexpected parsed models: %+v", models)
	}
}

func TestStrictActionDecodingAndRecheckClearsAuthWarning(t *testing.T) {
	// 1. 仅接受标准 uischema.ActionEvent，拒绝旧版扁平 JSON 兜底。
	flatReq := pluginapi.UIActionRequest{
		SurfaceID: "demo-settings",
		ActionID:  ActionSaveSettings,
		Payload:   json.RawMessage(`{"override_path":"/opt/bin/demo","overridePath":"/old/bin/demo"}`),
	}
	if vals := decodeActionValues(flatReq); len(vals) != 0 {
		t.Fatalf("legacy flat payload must not be decoded, got %+v", vals)
	}

	// 2. 携带非法 camelCase 键的 ActionEvent 同样被严格 uischema 解码器拒绝。
	camelPayload, err := json.Marshal(uischema.ActionEvent{
		DocumentID: "demo-settings",
		Slot:       uischema.SlotNativeSettings,
		Revision:   1,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			"overridePath": json.RawMessage(`"/ignored/camel"`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if vals := decodeActionValues(pluginapi.UIActionRequest{
		SurfaceID: "demo-settings",
		ActionID:  ActionSaveSettings,
		Payload:   camelPayload,
	}); len(vals) != 0 {
		t.Fatalf("legacy camelCase payload must be rejected, got %+v", vals)
	}

	// 3. 标准 ActionEvent 的合法 snake_case 字段正常解码。
	evPayload, err := json.Marshal(uischema.ActionEvent{
		DocumentID: "demo-settings",
		Slot:       uischema.SlotNativeSettings,
		Revision:   1,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			FieldOverridePath: json.RawMessage(`"/opt/bin/demo"`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	vals := decodeActionValues(pluginapi.UIActionRequest{
		SurfaceID: "demo-settings",
		ActionID:  ActionSaveSettings,
		Payload:   evPayload,
	})
	if got, _ := vals[FieldOverridePath].(string); got != "/opt/bin/demo" {
		t.Fatalf("expected %s decoded, got %+v", FieldOverridePath, vals)
	}

	// 3. ActionRecheck 必须清理遗留 authWarning，避免重新登录后告警常驻。
	plug := NewPlugin(Config{
		Identity: pluginapi.Identity{ID: "com.plumeai.demo", Version: "0.1.0", API: APIVersionRange},
		Engine:   EngineSpec{ID: "demo", DisplayName: "Demo (ACP)", Binary: "demo"},
		Options: Options{
			Resolve: func(_ context.Context, _ enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
				return enginekit.ResolveResult{Found: true, Path: "/opt/bin/demo", Fingerprint: "fp-1"}, nil
			},
		},
	})
	defer plug.DisposeAll()
	plug.setAuthWarning("unauthorized: please login")
	if err := plug.handleUIAction(context.Background(), pluginapi.UIActionRequest{ActionID: ActionRecheck}, nil); err != nil {
		t.Fatalf("ActionRecheck failed: %v", err)
	}
	plug.mu.Lock()
	warn := plug.authWarning
	plug.mu.Unlock()
	if warn != "" {
		t.Fatalf("expected ActionRecheck to clear authWarning, got %q", warn)
	}
}

func TestGenericMetaNamespaceAndVerificationGating(t *testing.T) {
	// 通用命名空间解析（零引擎名硬编码）。
	norm := NormalizeToolUpdate(map[string]any{
		"toolCallId": "tc-ns",
		"_meta": map[string]any{
			"customEngine": map[string]any{"toolName": "read_file"},
		},
	})
	if norm.ToolName != "read" {
		t.Fatalf("expected namespaced toolName normalized to read, got %q", norm.ToolName)
	}
	if !IsStaleCompactionUsage(map[string]any{"_meta": map[string]any{"customEngine": map[string]any{"compactionUsageIsStale": true}}}) {
		t.Fatal("expected generic namespaced compactionUsageIsStale detected")
	}

	// 未注册 ExtractVerificationURL 的引擎不应被 #3501 验证规则归类。
	if n := ParseRPCErrorNotice("Verification required (#3501)", nil); n != nil && n.IsVerificationRequired {
		t.Fatalf("engine without verification hook must not classify #3501 as verification_required: %+v", n)
	}
	if n := ParseRPCErrorNotice("Verification required (#3501)", func(any) string { return "https://accounts.google.com/ok" }); n == nil || !n.IsVerificationRequired || n.VerificationURL == "" {
		t.Fatalf("engine with verification hook must classify #3501, got %+v", n)
	}
}

func TestTurnStreamObserveInvokeSubagentCorrelatesRelayedTools(t *testing.T) {
	var (
		mu     sync.Mutex
		events []pluginapi.EngineTurnEvent
	)
	st := newTurnStreamState(
		"com.plumeai.antigravity",
		context.Background(),
		pluginsdk.EngineTurnRun{},
		EngineSpec{ID: "antigravity", DisplayName: "Antigravity (ACP)"},
		EngineHooks{
			ExtractSubagentParentID: func(toolCallID string, _ acpkit.RawSessionUpdate) (string, bool) {
				childID, _, ok := strings.Cut(toolCallID, ":")
				return childID, ok && childID != ""
			},
		},
		acpkit.ApprovalBridgeContext{},
	)
	defer st.dispose()
	// 用内存 emitter 替换真实宿主发射通道，捕获完整子代理工具流。
	st.subagent = acpkit.NewSubagentTranslator("antigravity", 15*time.Millisecond, acpkit.SubagentEmitter{
		OnStart: func(toolCallID, toolName string, toolInput map[string]any) {
			rawIn, _ := json.Marshal(toolInput)
			mu.Lock()
			events = append(events,
				pluginapi.EngineTurnEvent{Kind: "tool_use_start", ToolCallID: toolCallID, ToolName: toolName, ToolInput: rawIn},
				pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: toolCallID, ToolName: toolName, ToolInput: rawIn},
			)
			mu.Unlock()
		},
		OnUpdateStart: func(toolCallID, toolName string, toolInput map[string]any) {
			rawIn, _ := json.Marshal(toolInput)
			mu.Lock()
			events = append(events, pluginapi.EngineTurnEvent{Kind: "tool_start", ToolCallID: toolCallID, ToolName: toolName, ToolInput: rawIn})
			mu.Unlock()
		},
		OnDelta: func(toolCallID, delta string) {
			mu.Lock()
			events = append(events, pluginapi.EngineTurnEvent{Kind: "tool_output_delta", ToolCallID: toolCallID, ToolName: "subagent", ToolOutput: delta})
			mu.Unlock()
		},
		OnDone: func(toolCallID, toolName, output string, isErr bool) {
			mu.Lock()
			events = append(events, pluginapi.EngineTurnEvent{Kind: "tool_done", ToolCallID: toolCallID, ToolName: toolName, ToolOutput: output, IsError: isErr})
			mu.Unlock()
		},
	})

	// 1. 先由主会话调用 invoke_subagent 并在完成结果中返回 conversationId。
	st.handleToolEvent(acpkit.RawSessionUpdate{
		"sessionUpdate": "tool_call",
		"toolCallId":    "call-invoke-1",
		"toolName":      "invoke_subagent",
		"status":        "in_progress",
		"rawInput": map[string]any{
			"Role":     "Business Reviewer",
			"TypeName": "research",
			"Prompt":   "审查重要业务规则与场景对照\n列出所有偏差",
			"Model":    "inherit",
		},
	})
	st.handleToolEvent(acpkit.RawSessionUpdate{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    "call-invoke-1",
		"toolName":      "invoke_subagent",
		"status":        "completed",
		"rawOutput": map[string]any{
			"conversationId": "d7daf9d7-1111-2222",
			"status":         "launched",
		},
	})

	// 2. 紧随其后的中继子工具经历 pending(空占位应丢弃) -> pending -> in_progress -> completed。
	st.handleToolEvent(acpkit.RawSessionUpdate{
		"sessionUpdate": "tool_call",
		"toolCallId":    "d7daf9d7-1111-2222:cmd-1",
		"title":         "tool",
		"status":        "pending",
	})
	for _, status := range []string{"pending", "in_progress", "completed"} {
		st.handleToolEvent(acpkit.RawSessionUpdate{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "d7daf9d7-1111-2222:cmd-1",
			"title":         "git show HEAD:opsx.mjs",
			"status":        status,
		})
	}
	st.finishAll()

	mu.Lock()
	defer mu.Unlock()
	if len(events) < 3 {
		t.Fatalf("expected subagent events emitted, got %+v", events)
	}
	if events[0].Kind != "tool_use_start" || len(events[0].ToolInput) == 0 {
		t.Fatalf("tool_use_start must carry initial ToolInput, got %+v", events[0])
	}
	var startIn map[string]any
	if err := json.Unmarshal(events[0].ToolInput, &startIn); err != nil {
		t.Fatalf("decode start ToolInput: %v", err)
	}
	if startIn["agent"] != "Business Reviewer" || startIn["label"] != "Business Reviewer" ||
		startIn["description"] != "审查重要业务规则与场景对照" || startIn["prompt"] != "审查重要业务规则与场景对照\n列出所有偏差" {
		t.Fatalf("invoke_subagent metadata not propagated to subagent start: %+v", startIn)
	}
	if _, hasModel := startIn["model"]; hasModel {
		t.Fatalf("sentinel model=inherit must be omitted, got %+v", startIn)
	}
	doneEv := events[len(events)-1]
	if doneEv.Kind != "tool_done" || doneEv.ToolOutput != "[completed] git show HEAD:opsx.mjs" {
		t.Fatalf("expected single deduplicated completed line in final output, got %+v", doneEv)
	}
}
