// server_test.go 通过 plugintest 真双工管道端到端验证 com.plumeai.review 纯契约插件的
// 清单声明、review_brief 工具与顶层守卫、原话与已批准计划注入、BriefDetails 与 StartPaneItem 发布、
// /review 命令与无 delegate 阻断、设置切换与旧偏好一次性迁移、文件预览 HostAction 以及会话删除/归档清理。
package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

var allReviewCaps = []pluginapi.Capability{
	pluginapi.CapSessionsRead,
	pluginapi.CapScratchWrite,
	pluginapi.CapToolsList,
	pluginapi.CapStoreRead,
	pluginapi.CapStoreWrite,
	pluginapi.CapUIPublish,
	pluginapi.CapUIHostAction,
}

func waitForPublishedUI(
	t *testing.T,
	h *plugintest.Harness,
	desc string,
	match func(pub pluginapi.UIPublishBody, doc uischema.Document) bool,
) (pluginapi.UIPublishBody, uischema.Document) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()

	for {
		pubs := h.PublishedUIs()
		for i := len(pubs) - 1; i >= 0; i-- {
			if len(pubs[i].Document) == 0 {
				continue
			}
			doc, err := uischema.DecodeDocument(pubs[i].Document)
			if err != nil {
				t.Fatalf("invalid published UI document (%s): %v raw=%s", desc, err, string(pubs[i].Document))
			}
			if match(pubs[i], doc) {
				return pubs[i], doc
			}
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for published UI: %s (total=%d)", desc, len(h.PublishedUIs()))
			return pluginapi.UIPublishBody{}, uischema.Document{}
		}
	}
}

func mustMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json failed: %v", err)
	}
	return raw
}

func TestManifestDefaultsAndExternalPortabilityValidation(t *testing.T) {
	srv, m := NewServer(pluginapi.Identity{}, nil)
	if srv.Identity().ID != PluginID || srv.Identity().Version != PluginVersion {
		t.Fatalf("unexpected default server identity: %+v", srv.Identity())
	}
	if m.ManifestVersion != pluginapi.ManifestVersion || m.ID != PluginID || m.Version != PluginVersion {
		t.Fatalf("unexpected default manifest header: %+v", m)
	}
	if m.Runtime != pluginapi.RuntimeNativeBin || m.Activation.Mode != pluginapi.ActivationOnDemand {
		t.Fatalf("unexpected runtime/activation: runtime=%q act=%+v", m.Runtime, m.Activation)
	}

	wantCaps := make(map[pluginapi.Capability]bool, len(allReviewCaps))
	for _, c := range allReviewCaps {
		wantCaps[c] = false
	}
	for _, cg := range m.Capabilities {
		if _, ok := wantCaps[cg.Name]; ok {
			wantCaps[cg.Name] = true
		}
	}
	for capName, seen := range wantCaps {
		if !seen {
			t.Fatalf("manifest missing required capability %q", capName)
		}
	}

	if len(m.Tools) != 1 || m.Tools[0].Name != BriefToolName || !m.Tools[0].TopLevelOnly || m.Tools[0].ReadOnly {
		t.Fatalf("unexpected manifest tools: %+v", m.Tools)
	}
	if err := pluginapi.ValidateJSONSchema(m.Tools[0].InputSchema); err != nil {
		t.Fatalf("review_brief inputSchema invalid: %v", err)
	}
	if len(m.Commands) != 1 || m.Commands[0].Name != "review" || m.Commands[0].Prefix != "/" || m.Commands[0].Usage != reviewCommandUsage {
		t.Fatalf("unexpected manifest commands: %+v", m.Commands)
	}
	wantEvents := map[pluginapi.EventHook]bool{
		pluginapi.EventSessionDeleted:  false,
		pluginapi.EventSessionArchived: false,
	}
	for _, ev := range m.Events {
		if _, ok := wantEvents[ev]; ok {
			wantEvents[ev] = true
		}
	}
	for ev, seen := range wantEvents {
		if !seen {
			t.Fatalf("manifest missing event hook %q", ev)
		}
	}

	var hasCard, hasSettings, hasStartPane bool
	for _, sl := range m.UISlots {
		switch sl.Kind {
		case pluginapi.UISlotToolCard:
			if sl.ID == toolCardSlotID &&
				sl.Presentation == pluginapi.PresentationTSX &&
				sl.Entry == toolCardEntry &&
				len(sl.Tools) == 1 && sl.Tools[0] == BriefToolName {
				hasCard = true
			}
		case pluginapi.UISlotNativeSettings:
			if sl.ID == settingsDocID {
				hasSettings = true
			}
		case pluginapi.UISlotStartPaneItem:
			if sl.ID == startPaneSlotID {
				hasStartPane = true
			}
		}
	}
	if !hasCard || !hasSettings || !hasStartPane {
		t.Fatalf("manifest uiSlots incomplete: card=%v settings=%v startPane=%v slots=%+v", hasCard, hasSettings, hasStartPane, m.UISlots)
	}

	// 外部市场清单缺少对应 TSX uiAssets 时必须被 ParseManifest 拒绝，补齐后通过校验。
	_, extM := NewServer(pluginapi.Identity{ID: "market.code-review", Version: "1.2.3"}, nil)
	extM.Artifacts = map[string]pluginapi.Artifact{
		"linux-amd64": {
			Path:   "bin/linux-amd64/plugin",
			SHA256: strings.Repeat("a", 64),
			Size:   2048,
		},
	}
	rawRejected, err := json.Marshal(extM)
	if err != nil {
		t.Fatalf("marshal rejected external manifest: %v", err)
	}
	if _, err := pluginapi.ParseManifest(rawRejected); err == nil {
		t.Fatal("external manifest missing tsx uiAssets must be rejected by ParseManifest")
	}
	extM.UIAssets = append(extM.UIAssets, pluginapi.AssetDigest{
		Path:   toolCardEntry,
		SHA256: strings.Repeat("b", 64),
		Size:   128,
	})
	rawExt, err := json.Marshal(extM)
	if err != nil {
		t.Fatalf("marshal external manifest: %v", err)
	}
	if _, err := pluginapi.ParseManifest(rawExt); err != nil {
		t.Fatalf("external manifest with tsx entry and uiAssets validation failed: %v", err)
	}
}

func TestBriefToolWritesIntentSummaryCardStartPaneAndRejectsNonTopLevel(t *testing.T) {
	var (
		scratchMu      sync.Mutex
		writtenContent string
		writtenName    string
	)
	const fakeWrittenPath = "scratch/s-top/review/intent.md"

	srv, _ := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion}, nil)
	h := plugintest.New(t, srv,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessionID("s-top"),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{
				ID:                "s-top",
				Title:             "Main Review Session",
				IsTopLevel:        true,
				UserUtterances:    []string{"请重构鉴权中间件并重点检查并发安全", "同时验证上下文取消路径"},
				ApprovedPlanTitle: "Auth Middleware Refactor Plan",
				ApprovedPlanFile:  "plans/plan-auth.md",
			},
			pluginsdk.SessionSummary{
				ID:         "s-child",
				Title:      "Subagent Session",
				IsTopLevel: false,
			},
		),
		plugintest.WithCapabilityHandler(pluginapi.CapScratchWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct {
				Name    string `json:"name"`
				Content string `json:"content"`
			}
			if err := json.Unmarshal(req.Payload, &in); err != nil {
				return pluginapi.CapabilityResult{}, err
			}
			scratchMu.Lock()
			writtenName = in.Name
			writtenContent = in.Content
			scratchMu.Unlock()
			data, _ := json.Marshal(map[string]string{
				"uri":  "scratch://" + in.Name,
				"path": fakeWrittenPath,
			})
			return pluginapi.CapabilityResult{Data: data}, nil
		}),
	)

	waitForPublishedUI(t, h, "initial native_settings", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		return doc.Slot == uischema.SlotNativeSettings && doc.ID == settingsDocID
	})

	// 1. 非顶层会话调用 review_brief 必须拒绝报错且不得写入临时区。
	childOut, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
		Tool:      BriefToolName,
		SessionID: "s-child",
		Input:     json.RawMessage(`{"background":"child bg","implementation":"child impl"}`),
	})
	if err != nil {
		t.Fatalf("non-top-level CallTool protocol error: %v", err)
	}
	if !childOut.Result.IsError || !strings.Contains(childOut.Result.Content, "top-level") {
		t.Fatalf("expected non-top-level error ToolResult, got %+v", childOut.Result)
	}
	scratchMu.Lock()
	if writtenName != "" {
		scratchMu.Unlock()
		t.Fatalf("non-top-level call must not write scratch file, got %q", writtenName)
	}
	scratchMu.Unlock()

	// 2. 顶层会话正常调用（含柔性数组 decisions 与重复 files）。
	out, err := h.CallTool(BriefToolName, json.RawMessage(`{
		"background": "Fix race condition during OAuth token refresh",
		"decisions": ["Use per-provider singleflight", "Avoid global lock"],
		"implementation": "Added tokenGroup deduplication and context-aware wait",
		"files": ["internal/auth/refresh.go", "internal/auth/refresh_test.go", "internal/auth/refresh.go"],
		"out_of_scope": "Token persistence schema changes",
		"unverified": "Multi-process lock contention",
		"focus": "Deadlock or goroutine leak on canceled context"
	}`))
	if err != nil {
		t.Fatalf("top-level CallTool failed: %v", err)
	}
	if out.Result.IsError {
		t.Fatalf("expected successful ToolResult, got error: %+v", out.Result)
	}

	scratchMu.Lock()
	gotName, gotMD := writtenName, writtenContent
	scratchMu.Unlock()
	if gotName != IntentRelPath {
		t.Fatalf("expected scratch write name %q, got %q", IntentRelPath, gotName)
	}
	for _, want := range []string{
		"# Review Brief",
		"Fix race condition during OAuth token refresh",
		"- Use per-provider singleflight",
		"`internal/auth/refresh.go`",
		"Deadlock or goroutine leak on canceled context",
		"## Session User Utterances",
		"1. 请重构鉴权中间件并重点检查并发安全",
		"2. 同时验证上下文取消路径",
		"## Approved Plan Summary",
		"- Title: Auth Middleware Refactor Plan",
		"- File: `plans/plan-auth.md`",
	} {
		if !strings.Contains(gotMD, want) {
			t.Fatalf("written intent.md missing %q:\n%s", want, gotMD)
		}
	}

	// 3. 核验 Details 仅包含纯净结构化业务字段 BriefDetails，不再内嵌通用 summaryCard。
	var det BriefDetails
	if err := json.Unmarshal(out.Result.Details, &det); err != nil {
		t.Fatalf("unmarshal BriefDetails failed: %v", err)
	}
	if det.Path != fakeWrittenPath || det.RelPath != IntentRelPath || det.FileCount != 2 ||
		det.UserUtterances != 2 || !det.HasApprovedPlan || det.ApprovedPlanTitle != "Auth Middleware Refactor Plan" ||
		det.ApprovedPlanFile != "plans/plan-auth.md" || det.BytesWritten != len(gotMD) ||
		det.Background != "Fix race condition during OAuth token refresh" ||
		det.Focus != "Deadlock or goroutine leak on canceled context" || len(det.Files) != 2 {
		t.Fatalf("unexpected BriefDetails: %+v", det)
	}
	var rawDetMap map[string]any
	if err := json.Unmarshal(out.Result.Details, &rawDetMap); err != nil {
		t.Fatalf("unmarshal raw BriefDetails map failed: %v", err)
	}
	if _, hasLegacy := rawDetMap["summaryCard"]; hasLegacy {
		t.Fatalf("BriefDetails must not contain legacy summaryCard field: %s", string(out.Result.Details))
	}

	// 4. 核验 StartPaneItem 发布。
	pub, doc := waitForPublishedUI(t, h, "start_pane_item review-intent-s-top", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		return doc.Slot == uischema.SlotStartPaneItem && doc.ID == "review-intent-s-top" && !doc.Disabled
	})
	if pub.SurfaceID != "session:s-top:review-intent-s-top" || doc.StartPaneItem == nil {
		t.Fatalf("unexpected StartPaneItem publish: pub=%+v doc=%+v", pub, doc)
	}
	item := doc.StartPaneItem
	if item.Kind != "review" || item.Icon != "file-search" || item.Tone != uischema.ToneInfo ||
		item.TargetPath != IntentRelPath || item.SessionID != "s-top" || item.ActionID != openIntentActionID ||
		item.Badge != "2 个文件" {
		t.Fatalf("unexpected StartPaneItem fields: %+v", item)
	}
}

func TestReviewCommandRolesDynamicDelegateAndBlocking(t *testing.T) {
	var (
		toolsMu      sync.Mutex
		currentTools = []ToolMetaLite{
			{Name: "read", Kind: "view", Builtin: true},
			{Name: "subagent_dispatch", Kind: DelegateToolKind, Plugin: "plume.subagents", Builtin: true},
		}
	)

	srv, _ := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion}, nil)
	h := plugintest.New(t, srv,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessionID("s-main"),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Payload, &in)
			if strings.EqualFold(req.Action, "scratchDir") {
				return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{
					"sessionId":  in.SessionID,
					"scratchDir": "scratch/" + in.SessionID,
				})}, nil
			}
			switch in.SessionID {
			case "s-main":
				return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{
					"session": map[string]any{"id": "s-main", "isTopLevel": true},
				})}, nil
			case "s-sub":
				return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{
					"session": map[string]any{"id": "s-sub", "isTopLevel": false, "parentId": "s-main", "owner": "plume.subagents"},
				})}, nil
			case "s-side":
				return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{
					"session": map[string]any{"id": "s-side", "isTopLevel": false, "parentId": "s-main", "owner": "plume.side-chat"},
				})}, nil
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeNotFound, "session not found")
			}
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapToolsList, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			toolsMu.Lock()
			cp := append([]ToolMetaLite(nil), currentTools...)
			toolsMu.Unlock()
			return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{"tools": cp})}, nil
		}),
	)

	// 1. ListCommands 返回 /review 声明。
	cmdList, err := h.ListCommands()
	if err != nil {
		t.Fatalf("ListCommands failed: %v", err)
	}
	if len(cmdList.Commands) != 1 || cmdList.Commands[0].Name != "review" || cmdList.Commands[0].Usage != reviewCommandUsage {
		t.Fatalf("unexpected ListCommands result: %+v", cmdList)
	}

	// 2. 主会话动态发现 subagent_dispatch，生成带 scratch 路径提示的 medium 编排提示词。
	respMain, err := h.ExecCommand(pluginapi.CommandExecRequest{
		Command:   "review",
		Prefix:    "/",
		SessionID: "s-main",
	})
	if err != nil {
		t.Fatalf("ExecCommand main failed: %v", err)
	}
	if !respMain.Handled || !strings.Contains(respMain.Prompt, "`subagent_dispatch`") ||
		!strings.Contains(respMain.Prompt, "`scratch/s-main/review/intent.md`") ||
		!strings.Contains(respMain.Prompt, "Effort: `medium`") ||
		strings.Contains(respMain.Prompt, "`task`") {
		t.Fatalf("unexpected main /review prompt: %+v", respMain)
	}

	// 3. PR 审阅自动升档 high 且不要求调用 review_brief。
	respPR, err := h.ExecCommand(pluginapi.CommandExecRequest{
		Command:   "review",
		Prefix:    "/",
		Args:      "#88 --comment",
		SessionID: "s-main",
	})
	if err != nil {
		t.Fatalf("ExecCommand PR failed: %v", err)
	}
	if !respPR.Handled || !strings.Contains(respPR.Prompt, "Effort: `high`") ||
		!strings.Contains(respPR.Prompt, "Comment mode: enabled") ||
		strings.Contains(respPR.Prompt, BriefToolName) {
		t.Fatalf("unexpected PR /review prompt: %+v", respPR)
	}

	// 4. 子智能体会话阻断 /review。
	respSub, err := h.ExecCommand(pluginapi.CommandExecRequest{
		Command:   "review",
		Prefix:    "/",
		SessionID: "s-sub",
	})
	if err != nil {
		t.Fatalf("ExecCommand subagent returned error instead of blocked response: %v", err)
	}
	if !respSub.Handled || respSub.Prompt != "" || !strings.Contains(respSub.Output, "主对话") {
		t.Fatalf("expected subagent /review blocked output, got %+v", respSub)
	}

	// 5. 侧边聊天生成 low 力度只读报告提示词。
	respSide, err := h.ExecCommand(pluginapi.CommandExecRequest{
		Command:   "review",
		Prefix:    "/",
		Args:      "--effort high",
		SessionID: "s-side",
	})
	if err != nil {
		t.Fatalf("ExecCommand side-chat failed: %v", err)
	}
	if !respSide.Handled || !strings.Contains(respSide.Prompt, "side-chat") || !strings.Contains(respSide.Prompt, "`low`") || !strings.Contains(respSide.Prompt, "report only") {
		t.Fatalf("unexpected side-chat /review prompt: %+v", respSide)
	}

	// 6. 移除 delegate 工具后，/review 明确阻断并引导开启子智能体。
	toolsMu.Lock()
	currentTools = []ToolMetaLite{{Name: "read", Kind: "view", Builtin: true}}
	toolsMu.Unlock()

	respNoDel, err := h.ExecCommand(pluginapi.CommandExecRequest{
		Command:   "review",
		Prefix:    "/",
		SessionID: "s-main",
	})
	if err != nil {
		t.Fatalf("ExecCommand no-delegate returned error: %v", err)
	}
	if !respNoDel.Handled || respNoDel.Prompt != "" || !strings.Contains(respNoDel.Output, "设置 › 智能体") {
		t.Fatalf("expected no-delegate blocked guidance, got %+v", respNoDel)
	}

	// 7. 非法参数返回 CodeInvalidArgument。
	_, err = h.ExecCommand(pluginapi.CommandExecRequest{
		Command:   "review",
		Prefix:    "/",
		Args:      "--effort ultra",
		SessionID: "s-main",
	})
	var perr *pluginapi.Error
	if !errors.As(err, &perr) || perr.Code != pluginapi.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument for bad /review flag, got %v", err)
	}
}

func TestSettingsMigrationLocaleSwitchAndPreviewHostActions(t *testing.T) {
	var (
		actionsMu sync.Mutex
		actions   []uischema.HostAction
	)

	// 1. KV 为空且 legacySeed=high：一次性迁移写入 KV，并体现在 native_settings 与 /review 默认力度中。
	srv1, _ := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion}, &Settings{DefaultEffort: EffortHigh})
	h1 := plugintest.New(t, srv1,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessionID("s-cfg"),
		plugintest.WithSessions(pluginsdk.SessionSummary{ID: "s-cfg", IsTopLevel: true}),
		plugintest.WithCapabilityHandler(pluginapi.CapToolsList, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{
				"tools": []ToolMetaLite{{Name: "delegate_worker", Kind: DelegateToolKind}},
			})}, nil
		}),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			actionsMu.Lock()
			actions = append(actions, act)
			actionsMu.Unlock()
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	_, setDoc1 := waitForPublishedUI(t, h1, "seeded high native_settings", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		return doc.Slot == uischema.SlotNativeSettings && doc.ID == settingsDocID && len(doc.Nodes) == 3
	})
	if val, _ := setDoc1.Nodes[0].StringValue(); val != string(EffortHigh) {
		t.Fatalf("expected seeded default_effort=high, got %q", val)
	}
	rawKV, ok := h1.StoreValue(settingsKVKey)
	if !ok {
		t.Fatal("expected legacySeed migrated into plugin KV")
	}
	var migrated Settings
	if err := json.Unmarshal(rawKV, &migrated); err != nil || migrated.DefaultEffort != EffortHigh {
		t.Fatalf("unexpected migrated KV settings: raw=%s err=%v", string(rawKV), err)
	}

	// /review 继承迁移后的 high 默认力度。
	cmdHigh, err := h1.ExecCommand(pluginapi.CommandExecRequest{Command: "review", Prefix: "/", SessionID: "s-cfg"})
	if err != nil || !strings.Contains(cmdHigh.Prompt, "Effort: `high`") {
		t.Fatalf("expected /review to use migrated high effort, got resp=%+v err=%v", cmdHigh, err)
	}

	// 2. 通过 ui.action 切换默认力度为 low -> 持久化 KV 并立即刷新 native_settings。
	actPayload := mustMarshalJSON(t, uischema.ActionEvent{
		DocumentID: settingsDocID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   1,
		ActionID:   selectDefaultEffortID,
		Values: map[string]json.RawMessage{
			selectDefaultEffortID: json.RawMessage(`"low"`),
		},
	})
	if err := h1.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: settingsDocID,
		SlotID:    settingsDocID,
		ActionID:  selectDefaultEffortID,
		Payload:   actPayload,
	}); err != nil {
		t.Fatalf("TriggerUIAction(default_effort=low) failed: %v", err)
	}
	waitForPublishedUI(t, h1, "updated low native_settings", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		if doc.Slot != uischema.SlotNativeSettings || doc.ID != settingsDocID || len(doc.Nodes) < 2 {
			return false
		}
		v, _ := doc.Nodes[0].StringValue()
		return v == string(EffortLow) && strings.Contains(doc.Nodes[1].Text, "单路快速扫描")
	})
	rawKV2, _ := h1.StoreValue(settingsKVKey)
	var updated Settings
	if err := json.Unmarshal(rawKV2, &updated); err != nil || updated.DefaultEffort != EffortLow {
		t.Fatalf("expected KV updated to low, got %s err=%v", string(rawKV2), err)
	}

	// 3. 切换语言至 en -> native_settings 同步英文，命令列表同步英文。
	if err := h1.EmitStateSync(pluginapi.StateSyncBody{
		Scope: pluginapi.StateScopeLocale,
		Data:  json.RawMessage(`{"locale":"en"}`),
	}); err != nil {
		t.Fatal(err)
	}
	waitForPublishedUI(t, h1, "english native_settings", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		return doc.Slot == uischema.SlotNativeSettings && doc.Title == "Code Review" &&
			len(doc.Nodes) == 3 && doc.Nodes[0].Label == "Default Review Effort"
	})
	enCmds, err := h1.ListCommands()
	if err != nil || len(enCmds.Commands) != 1 || enCmds.Commands[0].Title != "Code Review" {
		t.Fatalf("expected English command list after locale switch, got %+v err=%v", enCmds, err)
	}

	// 4. 先写入简报，验证 ui.rpc(open_preview) 与 ui.action(open_intent) 触发 HostActionOpenPanel(file_preview)。
	if _, err := h1.CallTool(BriefToolName, json.RawMessage(`{"background":"bg","implementation":"impl","files":["a.go"]}`)); err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	rpcResp, err := h1.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "card:1",
		Method:    openPreviewActionID,
		SessionID: "s-cfg",
		Args:      json.RawMessage(`{"gestureToken":"tok-rpc-1"}`),
	})
	if err != nil {
		t.Fatalf("CallUIRPC(open_preview) failed: %v", err)
	}
	if !strings.Contains(string(rpcResp.Result), "scratch://review/intent.md") {
		t.Fatalf("unexpected open_preview RPC result: %s", string(rpcResp.Result))
	}

	openActPayload := mustMarshalJSON(t, uischema.ActionEvent{
		DocumentID:   "review-intent-s-cfg",
		Slot:         uischema.SlotStartPaneItem,
		Revision:     1,
		ActionID:     openIntentActionID,
		GestureToken: "tok-act-2",
		Values:       map[string]json.RawMessage{},
	})
	if err := h1.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: "session:s-cfg:review-intent-s-cfg",
		SlotID:    string(uischema.SlotStartPaneItem),
		ActionID:  openIntentActionID,
		SessionID: "s-cfg",
		Payload:   openActPayload,
	}); err != nil {
		t.Fatalf("TriggerUIAction(open_intent) failed: %v", err)
	}

	// 缺失真实 gestureToken 时，ui.rpc 与 ui.action 均须严格返回 CodeInvalidArgument，严禁触发宿主动作。
	for _, badArgs := range []json.RawMessage{nil, json.RawMessage(`{"gestureToken":"   "}`)} {
		_, err := h1.CallUIRPC(pluginapi.UIRPCRequest{
			SurfaceID: "card:1",
			Method:    openPreviewActionID,
			SessionID: "s-cfg",
			Args:      badArgs,
		})
		var perr *pluginapi.Error
		if !errors.As(err, &perr) || perr.Code != pluginapi.CodeInvalidArgument {
			t.Fatalf("CallUIRPC(open_preview) without gestureToken must fail with CodeInvalidArgument, args=%s err=%v", string(badArgs), err)
		}
	}
	noTokActPayload := mustMarshalJSON(t, uischema.ActionEvent{
		DocumentID: "review-intent-s-cfg",
		Slot:       uischema.SlotStartPaneItem,
		Revision:   1,
		ActionID:   openIntentActionID,
		Values:     map[string]json.RawMessage{},
	})
	for _, badPayload := range []json.RawMessage{noTokActPayload, json.RawMessage(`{"path":"review/intent.md"}`)} {
		err := h1.TriggerUIAction(pluginapi.UIActionRequest{
			SurfaceID: "session:s-cfg:review-intent-s-cfg",
			SlotID:    string(uischema.SlotStartPaneItem),
			ActionID:  openIntentActionID,
			SessionID: "s-cfg",
			Payload:   badPayload,
		})
		var perr *pluginapi.Error
		if !errors.As(err, &perr) || perr.Code != pluginapi.CodeInvalidArgument {
			t.Fatalf("TriggerUIAction(open_intent) without gestureToken must fail with CodeInvalidArgument, payload=%s err=%v", string(badPayload), err)
		}
	}

	actionsMu.Lock()
	gotActions := append([]uischema.HostAction(nil), actions...)
	actionsMu.Unlock()
	if len(gotActions) != 2 {
		t.Fatalf("expected 2 HostActionOpenPanel calls (missing-token calls must not dispatch), got %d: %+v", len(gotActions), gotActions)
	}
	for i, wantTok := range []string{"tok-rpc-1", "tok-act-2"} {
		act := gotActions[i]
		if act.Kind != uischema.HostActionOpenPanel || act.Target != filePreviewTarget ||
			act.GestureToken != wantTok || act.Payload["path"] != "scratch://review/intent.md" {
			t.Fatalf("host action[%d] mismatch: %+v", i, act)
		}
	}

	// 5. KV 已有记录时，legacySeed 绝不覆盖已有偏好，且 MountUI 重推设置文档。
	srv2, _ := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion}, &Settings{DefaultEffort: EffortHigh})
	h2 := plugintest.New(t, srv2,
		plugintest.WithCapabilities(pluginapi.CapStoreRead, pluginapi.CapStoreWrite, pluginapi.CapUIPublish),
		plugintest.WithStore(map[string]any{
			settingsKVKey: Settings{DefaultEffort: EffortLow},
		}),
	)
	_, setDoc2 := waitForPublishedUI(t, h2, "existing KV wins over legacySeed", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		return doc.Slot == uischema.SlotNativeSettings && doc.ID == settingsDocID
	})
	if v, _ := setDoc2.Nodes[0].StringValue(); v != string(EffortLow) {
		t.Fatalf("expected existing KV default_effort=low to win over legacySeed=high, got %q", v)
	}
	beforeMount := len(h2.PublishedUIs())
	if err := h2.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "ext:com.plumeai.review:settings",
		SlotID:    settingsDocID,
		Kind:      pluginapi.UISlotNativeSettings,
	}); err != nil {
		t.Fatalf("MountUI(native_settings) failed: %v", err)
	}
	if len(h2.PublishedUIs()) <= beforeMount {
		t.Fatal("expected MountUI(native_settings) to republish settings doc")
	}
}

func TestSessionDeletedAndArchivedClearBriefCacheAndStartPaneItem(t *testing.T) {
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion}, nil)
	h := plugintest.New(t, srv,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{ID: "s-del", IsTopLevel: true},
			pluginsdk.SessionSummary{ID: "s-arch", IsTopLevel: true},
		),
	)

	// 为两个会话各发布一条 StartPaneItem。
	for _, sid := range []string{"s-del", "s-arch"} {
		out, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
			Tool:      BriefToolName,
			SessionID: sid,
			Input:     json.RawMessage(`{"background":"brief for ` + sid + `","implementation":"impl","files":["x.go"]}`),
		})
		if err != nil || out.Result.IsError {
			t.Fatalf("CallTool(%s) failed: out=%+v err=%v", sid, out, err)
		}
		waitForPublishedUI(t, h, "active start pane "+sid, func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
			return doc.Slot == uischema.SlotStartPaneItem && doc.ID == "review-intent-"+sid && !doc.Disabled
		})
	}

	// 1. 删除 s-del：立即发布 Disabled=true 空节点文档清理 StartPaneItem。
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionDeleted,
		EventID:   "ev-del-1",
		SessionID: "s-del",
	}); err != nil {
		t.Fatal(err)
	}
	clearDelPub, clearDelDoc := waitForPublishedUI(t, h, "clear s-del start pane", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		return doc.Slot == uischema.SlotStartPaneItem && doc.ID == "review-intent-s-del" && doc.Disabled
	})
	if clearDelPub.SurfaceID != "session:s-del:review-intent-s-del" || len(clearDelDoc.Nodes) != 0 {
		t.Fatalf("unexpected clear publish for s-del: pub=%+v doc=%+v", clearDelPub, clearDelDoc)
	}
	// 删除后 open_preview RPC 应回退为默认相对路径 review/intent.md（而非旧缓存路径 scratch://review/intent.md）。
	rpcAfterDel, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "card:del",
		Method:    openPreviewActionID,
		SessionID: "s-del",
		Args:      json.RawMessage(`{"gestureToken":"tok-del-1"}`),
	})
	if err != nil {
		t.Fatalf("open_preview after delete failed: %v", err)
	}
	var rpcRes struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(rpcAfterDel.Result, &rpcRes); err != nil || rpcRes.Path != IntentRelPath {
		t.Fatalf("expected cleared brief cache to fall back to %q, got %q (raw=%s)", IntentRelPath, rpcRes.Path, string(rpcAfterDel.Result))
	}

	// 2. 取消归档（archived:false）不得误清 s-arch；归档（archived:true）立即清理。
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionArchived,
		EventID:   "ev-unarch-1",
		SessionID: "s-arch",
		Payload:   json.RawMessage(`{"archived":false}`),
	}); err != nil {
		t.Fatal(err)
	}
	// 发送一次同步 RPC 作为屏障，确认前序异步事件已被处理且未清理 s-arch 缓存。
	rpcBeforeArch, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "card:arch",
		Method:    openPreviewActionID,
		SessionID: "s-arch",
		Args:      json.RawMessage(`{"gestureToken":"tok-arch-1"}`),
	})
	if err != nil || !strings.Contains(string(rpcBeforeArch.Result), "scratch://review/intent.md") {
		t.Fatalf("archived=false must not clear cached brief: res=%s err=%v", string(rpcBeforeArch.Result), err)
	}

	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionArchived,
		EventID:   "ev-arch-2",
		SessionID: "s-arch",
		Payload:   json.RawMessage(`{"archived":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	clearArchPub, clearArchDoc := waitForPublishedUI(t, h, "clear s-arch start pane", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		return doc.Slot == uischema.SlotStartPaneItem && doc.ID == "review-intent-s-arch" && doc.Disabled
	})
	if clearArchPub.SurfaceID != "session:s-arch:review-intent-s-arch" || len(clearArchDoc.Nodes) != 0 {
		t.Fatalf("unexpected clear publish for s-arch: pub=%+v doc=%+v", clearArchPub, clearArchDoc)
	}
}

func TestServerConcurrentCallsAndLifecycleRace(t *testing.T) {
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion}, nil)
	h := plugintest.New(t, srv,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{ID: "s-r0", IsTopLevel: true},
			pluginsdk.SessionSummary{ID: "s-r1", IsTopLevel: true},
			pluginsdk.SessionSummary{ID: "s-r2", IsTopLevel: true},
			pluginsdk.SessionSummary{ID: "s-r3", IsTopLevel: true},
		),
		plugintest.WithCapabilityHandler(pluginapi.CapToolsList, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{
				"tools": []ToolMetaLite{{Name: "delegate_worker", Kind: DelegateToolKind}},
			})}, nil
		}),
	)

	efforts := []Effort{EffortLow, EffortMedium, EffortHigh}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sid := "s-r" + string(rune('0'+idx))
			for j := 0; j < 4; j++ {
				if out, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
					Tool:      BriefToolName,
					SessionID: sid,
					Input:     json.RawMessage(`{"background":"race check","implementation":"concurrent writes","files":["a.go"]}`),
				}); err != nil || out.Result.IsError {
					t.Errorf("CallTool(%s) failed: out=%+v err=%v", sid, out, err)
					return
				}
				if resp, err := h.ExecCommand(pluginapi.CommandExecRequest{
					Command:   "review",
					Prefix:    "/",
					SessionID: sid,
				}); err != nil || !resp.Handled || !strings.Contains(resp.Prompt, "`delegate_worker`") {
					t.Errorf("ExecCommand(%s) failed: resp=%+v err=%v", sid, resp, err)
					return
				}
				eff := efforts[(idx+j)%len(efforts)]
				payload := mustMarshalJSON(t, uischema.ActionEvent{
					DocumentID: settingsDocID,
					Slot:       uischema.SlotNativeSettings,
					Revision:   uint64(j + 1),
					ActionID:   selectDefaultEffortID,
					Values: map[string]json.RawMessage{
						selectDefaultEffortID: mustMarshalJSON(t, string(eff)),
					},
				})
				if err := h.TriggerUIAction(pluginapi.UIActionRequest{
					SurfaceID: settingsDocID,
					SlotID:    settingsDocID,
					ActionID:  selectDefaultEffortID,
					Payload:   payload,
				}); err != nil {
					t.Errorf("TriggerUIAction failed: %v", err)
					return
				}
			}
			if err := h.EmitSessionEvent(pluginapi.SessionEventBody{
				Event:     string(pluginapi.EventSessionDeleted),
				SessionID: sid,
			}); err != nil {
				t.Errorf("EmitSessionEvent failed: %v", err)
			}
		}(i)
	}
	wg.Wait()
}

func TestBriefToolPublishesCardUpdatedWithMountSeq(t *testing.T) {
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion}, nil)
	h := plugintest.New(t, srv,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessions(
			pluginsdk.SessionSummary{ID: "s-card", IsTopLevel: true},
		),
	)

	// 1. 先挂载 review-brief-card（携带 callId 与 MountSeq=7），再执行 review_brief。
	mountCtx := mustMarshalJSON(t, map[string]any{"callId": "call-brief-1"})
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "card-brief-1",
		SlotID:    toolCardSlotID,
		Kind:      pluginapi.UISlotToolCard,
		SessionID: "s-card",
		MountSeq:  7,
		Context:   mountCtx,
	}); err != nil {
		t.Fatalf("MountUI(card-brief-1) failed: %v", err)
	}

	out, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
		CallID:    "call-brief-1",
		Tool:      BriefToolName,
		SessionID: "s-card",
		Input:     json.RawMessage(`{"background":"audit auth flow","implementation":"add guard","files":["auth.go","auth_test.go"]}`),
	})
	if err != nil || out.Result.IsError {
		t.Fatalf("CallTool(review_brief) failed: out=%+v err=%v", out, err)
	}

	waitCardEvent := func(wantSurf string, wantSeq uint64) briefCardEventPayload {
		t.Helper()
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		deadline := time.NewTimer(3 * time.Second)
		defer deadline.Stop()
		for {
			for _, pub := range h.PublishedUIs() {
				if pub.SurfaceID == wantSurf && pub.Event == cardUpdatedEvent && pub.MountSeq == wantSeq {
					var p briefCardEventPayload
					if err := json.Unmarshal(pub.Payload, &p); err != nil {
						t.Fatalf("decode card.updated payload failed: %v raw=%s", err, string(pub.Payload))
					}
					return p
				}
			}
			select {
			case <-ticker.C:
			case <-deadline.C:
				t.Fatalf("timed out waiting for card.updated surface=%s mountSeq=%d", wantSurf, wantSeq)
			}
		}
	}

	ev1 := waitCardEvent("card-brief-1", 7)
	if !ev1.Done || ev1.CallID != "call-brief-1" || ev1.SessionID != "s-card" || ev1.Background != "audit auth flow" || ev1.FileCount != 2 {
		t.Fatalf("unexpected card.updated payload after tool call: %+v", ev1)
	}

	// 2. 工具完成后新挂载同一会话的卡片表面（MountSeq=9），应立即补发缓存 BriefDetails。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "card-brief-2",
		SlotID:    toolCardSlotID,
		Kind:      pluginapi.UISlotToolCard,
		SessionID: "s-card",
		MountSeq:  9,
	}); err != nil {
		t.Fatalf("MountUI(card-brief-2) failed: %v", err)
	}
	ev2 := waitCardEvent("card-brief-2", 9)
	if !ev2.Done || ev2.SessionID != "s-card" || ev2.Implementation != "add guard" || ev2.FileCount != 2 {
		t.Fatalf("unexpected cached card.updated payload on mount: %+v", ev2)
	}
}

func TestReviewPlanBodyAutoSubmitPreviewSIDAndCallIsolation(t *testing.T) {
	var writtenMarkdown string
	srv, manifest := NewServer(pluginapi.Identity{ID: PluginID, Version: PluginVersion}, &Settings{DefaultEffort: EffortHigh})
	for _, slot := range manifest.UISlots {
		if slot.Icon != "file-search" {
			t.Fatalf("expected file-search icon on slot %s, got %q", slot.ID, slot.Icon)
		}
	}

	h := plugintest.New(t, srv,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessionID("s-fix"),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if strings.EqualFold(req.Action, "scratchDir") {
				return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{"scratchDir": "scratch/s-fix"})}, nil
			}
			return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{
				"session": map[string]any{
					"id":                "s-fix",
					"isTopLevel":        true,
					"projectName":       "Plume",
					"approvedPlanTitle": "Refactor Auth",
					"approvedPlanFile":  "plans/auth.md",
					"approvedPlanBody":  "Step 1: validate token\nStep 2: rotate keys",
					"approvedPlanNotes": "Keep zero downtime",
				},
			})}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapScratchWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var in struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(req.Payload, &in)
			writtenMarkdown = in.Content
			return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{"path": "scratch/s-fix/review/intent.md"})}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapToolsList, func(_ context.Context, _ pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			return pluginapi.CapabilityResult{Data: mustMarshalJSON(t, map[string]any{
				"tools": []ToolMetaLite{{Name: "task", Kind: DelegateToolKind}},
			})}, nil
		}),
	)

	// 1. 设置页文档应带当前默认力度徽标，命令列表副标题应带动态档位与中英文关键词。
	waitForPublishedUI(t, h, "settings badge high", func(_ pluginapi.UIPublishBody, doc uischema.Document) bool {
		return doc.Slot == uischema.SlotNativeSettings && doc.Badge == "深度"
	})
	cmds, err := h.ListCommands()
	if err != nil || len(cmds.Commands) != 1 || !strings.Contains(cmds.Commands[0].Description, "深度") || !strings.Contains(cmds.Commands[0].Description, "审阅") {
		t.Fatalf("expected dynamic effort & keywords in command decl, got %+v err=%v", cmds, err)
	}

	// 2. /review 成功响应 Data 包含 autoSubmit=true；阻塞响应 Data 包含 toastType=error。
	execResp, err := h.ExecCommand(pluginapi.CommandExecRequest{
		Command:   reviewCommandName,
		Prefix:    "/",
		Args:      "HEAD~1",
		SessionID: "s-fix",
	})
	if err != nil || !execResp.Handled || execResp.Prompt == "" {
		t.Fatalf("ExecCommand(/review) failed: resp=%+v err=%v", execResp, err)
	}
	var execData map[string]any
	if err := json.Unmarshal(execResp.Data, &execData); err != nil || execData["autoSubmit"] != true {
		t.Fatalf("expected autoSubmit=true in /review response data, got %s err=%v", string(execResp.Data), err)
	}

	// 3. review_brief 回填 ApprovedPlanBody 与 Notes 至 intent.md。
	if _, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
		CallID:    "call-ok-1",
		Tool:      BriefToolName,
		SessionID: "s-fix",
		Input:     json.RawMessage(`{"background":"bg","implementation":"impl","files":["auth.go"]}`),
	}); err != nil {
		t.Fatalf("CallTool(review_brief) failed: %v", err)
	}
	if !strings.Contains(writtenMarkdown, "Step 1: validate token") || !strings.Contains(writtenMarkdown, "Keep zero downtime") {
		t.Fatalf("expected approved plan body and notes in intent.md, got:\n%s", writtenMarkdown)
	}

	// 4. 挂载不同 callId（如早期失败卡）时，绝不能用 call-ok-1 的成功简报覆盖它。
	beforePubs := len(h.PublishedUIs())
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "card-failed-old",
		SlotID:    toolCardSlotID,
		Kind:      pluginapi.UISlotToolCard,
		SessionID: "s-fix",
		MountSeq:  1,
		Context:   json.RawMessage(`{"callId":"call-failed-0"}`),
	}); err != nil {
		t.Fatalf("MountUI(card-failed-old) failed: %v", err)
	}
	for _, pub := range h.PublishedUIs()[beforePubs:] {
		if pub.SurfaceID == "card-failed-old" {
			t.Fatalf("mismatched callId surface must not receive another call's brief: %+v", pub)
		}
	}

	// 5. openFilePreview 必须透传 sessionId。
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "card-ok-1",
		Method:    openPreviewActionID,
		SessionID: "s-fix",
		Args:      json.RawMessage(`{"gestureToken":"tok-sid-1"}`),
	}); err != nil {
		t.Fatalf("CallUIRPC(open_preview) failed: %v", err)
	}
	actions := h.HostActions()
	if len(actions) == 0 || actions[len(actions)-1].Payload["sessionId"] != "s-fix" {
		t.Fatalf("expected sessionId in HostActionOpenPanel payload, got %+v", actions)
	}
}
