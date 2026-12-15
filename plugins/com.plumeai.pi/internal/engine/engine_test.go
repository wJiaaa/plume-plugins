package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestFilterSafeExtraArgsAndModelIDCodec(t *testing.T) {
	filtered := host.FilterSafeExtraArgs([]string{
		"--mode", "json",
		"--approve",
		"--no-extensions",
		"--session", "/tmp/x.jsonl",
		"--yolo",
		"--offline",
		"--models", "anthropic/*",
	})
	got := strings.Join(filtered, " ")
	if got != "--offline --models anthropic/*" {
		t.Fatalf("unexpected filtered extra args: %q", got)
	}

	for _, tc := range []struct {
		provider string
		id       string
		wantEnc  string
	}{
		{"anthropic", "claude-sonnet-4-5", "anthropic/claude-sonnet-4-5"},
		{"magpie", "opencode-go/deepseek-v4.1-flash", "magpie/opencode-go/deepseek-v4.1-flash"},
		{"openrouter", "openrouter/auto", "openrouter/openrouter/auto"},
	} {
		enc := EncodeModelID(tc.provider, tc.id)
		if enc != tc.wantEnc {
			t.Fatalf("EncodeModelID(%q, %q) = %q, want %q", tc.provider, tc.id, enc, tc.wantEnc)
		}
		prov, mid, ok := SplitModelID(enc)
		if !ok || prov != tc.provider || mid != tc.id {
			t.Fatalf("SplitModelID(%q) = (%q, %q, %v), want (%q, %q, true)", enc, prov, mid, ok, tc.provider, tc.id)
		}
	}

	// 验证三态 ProjectTrust 与 LoadUserExtensions 启动参数组合。
	sessDefault := strings.Join(host.BuildSessionLaunchArgs(host.SessionLaunchArgsOptions{
		ProjectTrust: "no-approve",
		BridgePath:   "/tmp/bridge.mjs",
	}), " ")
	if !strings.Contains(sessDefault, "--no-approve") || strings.Contains(sessDefault, "-ne") || !strings.Contains(sessDefault, "-e /tmp/bridge.mjs") {
		t.Fatalf("unexpected default session args: %q", sessDefault)
	}
	sessSaved := strings.Join(host.BuildSessionLaunchArgs(host.SessionLaunchArgsOptions{
		ProjectTrust: "saved",
		BridgePath:   "/tmp/bridge.mjs",
	}), " ")
	if strings.Contains(sessSaved, "--approve") || strings.Contains(sessSaved, "--no-approve") {
		t.Fatalf("saved trust policy must omit --approve/--no-approve, got: %q", sessSaved)
	}
	sessDisabledExt := strings.Join(host.BuildSessionLaunchArgs(host.SessionLaunchArgsOptions{
		ProjectTrust:          "approve",
		BridgePath:            "/tmp/bridge.mjs",
		DisableUserExtensions: true,
	}), " ")
	if !strings.Contains(sessDisabledExt, "--approve") || !strings.Contains(sessDisabledExt, "-ne -e builtin:mcp -e /tmp/bridge.mjs") {
		t.Fatalf("disabled user extensions must keep builtin:mcp and bridge, got: %q", sessDisabledExt)
	}
	discDisabled := strings.Join(host.BuildDiscoveryLaunchArgs("saved", true, nil), " ")
	if strings.Contains(discDisabled, "--approve") || strings.Contains(discDisabled, "--no-approve") || !strings.Contains(discDisabled, "-ne") {
		t.Fatalf("unexpected discovery args with saved+disabledExt: %q", discDisabled)
	}

	// 验证 thinkingLevelMap 精准映射思考强度选项（对齐真实 Pi 1.8.0 模型元数据）。
	low, high, maxLv := "low", "high", "max"
	mapped, ok := MapPiModel(protocol.PiModel{
		ID:            "opencode-go/glm-5.3-flash",
		Name:          "GLM-5.3-Flash",
		Provider:      "magpie",
		Reasoning:     true,
		ContextWindow: 1000000,
		Input:         []string{"text", "image"},
		ThinkingLevelMap: map[string]*string{
			"off": nil, "minimal": nil, "low": &low, "medium": nil, "high": &high, "xhigh": nil, "max": &maxLv,
		},
	})
	if !ok || mapped.ModelID != "magpie/opencode-go/glm-5.3-flash" || !mapped.SupportsImages {
		t.Fatalf("unexpected MapPiModel result: %+v ok=%v", mapped, ok)
	}
	if len(mapped.ThinkingOptions) != 3 || mapped.ThinkingOptions[0].ID != "low" || !mapped.ThinkingOptions[0].IsDefault || mapped.ThinkingOptions[2].ID != "max" {
		t.Fatalf("expected thinkingLevelMap filtered to [low(default), high, max], got %+v", mapped.ThinkingOptions)
	}
}

func TestEndToEndDiscoveryTurnSteerCompactRevertFork(t *testing.T) {
	rt := newFakePiRuntime()
	store := newMemKV()
	settings := protocol.DefaultPluginSettings()
	getSettings := func(context.Context) (protocol.PluginSettings, error) { return settings, nil }

	pool := host.New(host.Options{
		Spawn:              rt.Spawn,
		GetSettings:        getSettings,
		BridgeDir:          t.TempDir(),
		DisableIdleTimeout: true,
	})
	defer pool.Dispose()

	disc := NewDiscoveryService(DiscoveryOptions{
		ResolveBinary: rt.ResolveBinary,
		Spawn:         rt.Spawn,
		Pool:          pool,
		Store:         store,
		GetSettings:   getSettings,
	})
	coord := NewSessionCoordinator(SessionOptions{
		Pool:        pool,
		Discovery:   disc,
		GetSettings: getSettings,
	})

	// 1. 模型发现 + 缓存命中 + Force 穿透 + 隐藏私有斜杠命令
	res1, err := disc.ListModels(context.Background(), false)
	if err != nil || len(res1.Models) != 2 || res1.FromCache {
		t.Fatalf("first ListModels failed: res=%+v err=%v", res1, err)
	}
	if len(res1.Commands) != 1 || res1.Commands[0].Name != "fix-tests" {
		t.Fatalf("expected internal __plume_* commands filtered, got %+v", res1.Commands)
	}
	res2, err := disc.ListModels(context.Background(), false)
	if err != nil || !res2.FromCache {
		t.Fatalf("second ListModels should hit cache: res=%+v err=%v", res2, err)
	}
	res3, err := disc.ListModels(context.Background(), true)
	if err != nil || res3.FromCache {
		t.Fatalf("force ListModels should bypass cache: res=%+v err=%v", res3, err)
	}

	// 2. 标准回合 + 宿主统一审批转发 + 上下文估算 + 持久化绑定
	rt.needApproval = true
	stores := map[string]*memKV{}
	turn1 := &fakeTurnRun{
		stores: stores,
		req: pluginapi.EngineTurnRequest{
			TurnID:         "t-1",
			SessionID:      "sess-1",
			EngineID:       EngineID,
			ModelID:        "anthropic/claude-sonnet-4-5",
			Text:           "hello pi",
			CWD:            t.TempDir(),
			PermissionMode: "ask",
		},
	}
	out1 := coord.RunTurn(context.Background(), turn1)
	if out1.StopReason != "done" || out1.Text != "Hello from Pi" || out1.InputTokens != 300 {
		t.Fatalf("unexpected standard turn result: %+v", out1)
	}
	turn1.mu.Lock()
	gotApprovals := append([]pluginsdk.ApproveRequest(nil), turn1.approveReqs...)
	turn1.mu.Unlock()
	if len(gotApprovals) != 1 || gotApprovals[0].Op != pluginapi.ApproveOpBash || gotApprovals[0].Enforcement != pluginapi.EnforcementUnsandboxed {
		t.Fatalf("expected 1 unsandboxed bash approval delegated to host, got %+v", gotApprovals)
	}
	rt.needApproval = false

	// 3. 实时插话 (Steer) + 取消 (Cancel)
	rt.holdStreamCh = make(chan struct{})
	turn2 := &fakeTurnRun{
		stores: stores,
		req: pluginapi.EngineTurnRequest{
			TurnID:         "t-2",
			SessionID:      "sess-1",
			EngineID:       EngineID,
			Text:           "long task",
			CWD:            turn1.req.CWD,
			PermissionMode: "auto",
		},
	}
	res2Ch := make(chan pluginapi.EngineTurnResult, 1)
	go func() {
		res2Ch <- coord.RunTurn(context.Background(), turn2)
	}()

	deadline := time.Now().Add(2 * time.Second)
	var steerResp pluginapi.EngineTurnSteerResponse
	for time.Now().Before(deadline) {
		steerResp = coord.SteerTurn(context.Background(), pluginapi.EngineTurnSteerRequest{
			TurnID:         "t-2",
			SessionID:      "sess-1",
			EngineID:       EngineID,
			Text:           "focus on tests",
			PermissionMode: "auto",
		})
		if steerResp.Accepted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !steerResp.Accepted {
		t.Fatalf("expected steer accepted, got %+v", steerResp)
	}
	coord.CancelTurn(pluginapi.EngineTurnCancelBody{TurnID: "t-2", SessionID: "sess-1"})
	select {
	case abortedRes := <-res2Ch:
		if abortedRes.StopReason != "aborted" {
			t.Fatalf("expected aborted stopReason, got %+v", abortedRes)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cancelled turn")
	}
	rt.holdStreamCh = nil

	// 4. Compact / Title / Revert / Fork
	compactOut := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: stores,
		req:    pluginapi.EngineTurnRequest{TurnID: "t-c", SessionID: "sess-1", EngineID: EngineID, Action: "compact"},
	})
	if compactOut.StopReason != "done" || compactOut.Text != "Compacted conversation" {
		t.Fatalf("unexpected compact result: %+v", compactOut)
	}

	titleOut := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: stores,
		req:    pluginapi.EngineTurnRequest{TurnID: "t-title", SessionID: "sess-1", EngineID: EngineID, Action: "title", Text: "Help me build Pi plugin"},
	})
	if titleOut.StopReason != "done" || titleOut.Text != "Build Pi Engine" {
		t.Fatalf("unexpected title result: %+v", titleOut)
	}

	revOut := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: stores,
		req:    pluginapi.EngineTurnRequest{TurnID: "t-rev", SessionID: "sess-1", EngineID: EngineID, Action: "revert", KeepTurns: 1, CWD: turn1.req.CWD},
	})
	if revOut.StopReason != "done" || rt.revertedTo != "a1" {
		t.Fatalf("expected revert to parent a1, got res=%+v revertedTo=%q", revOut, rt.revertedTo)
	}

	forkOut := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: stores,
		req: pluginapi.EngineTurnRequest{
			TurnID:          "t-fork",
			SessionID:       "sess-2",
			SourceSessionID: "sess-1",
			EngineID:        EngineID,
			Action:          "fork",
			KeepTurns:       1,
		},
	})
	if forkOut.StopReason != "done" {
		t.Fatalf("unexpected fork result: %+v", forkOut)
	}
	rawDst, ok, _ := stores["sess-2"].Get(context.Background(), SessionBindingStoreKey)
	if !ok || !strings.Contains(string(rawDst), "pi-forked-session.jsonl") {
		t.Fatalf("expected forked session file persisted in dst store, got %s", string(rawDst))
	}
}

func TestThirdPartyExtensionUIRouterAndCancelSafety(t *testing.T) {
	var (
		uiResps []protocol.ExtensionUIResponse
		uiMu    sync.Mutex
		uiCh    = make(chan struct{}, 8)
	)
	proc := newFakePiProcess("ext-ui-proc", 2999, t.TempDir(), func(_ *fakePiProcess, line string) {
		var resp protocol.ExtensionUIResponse
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &resp) == nil && resp.Type == "extension_ui_response" {
			uiMu.Lock()
			uiResps = append(uiResps, resp)
			uiMu.Unlock()
			uiCh <- struct{}{}
		}
	})
	defer proc.finish(nil)

	client, err := protocol.NewClient(protocol.ClientOptions{Proc: proc})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close(nil)

	run := &fakeTurnRun{stores: map[string]*memKV{}}
	var warnings, infos, titles []string
	router := NewExtensionUIRouter(ExtensionUIRouterOptions{
		Run:            run,
		Client:         client,
		CWD:            t.TempDir(),
		OnWarning:      func(msg string) { warnings = append(warnings, msg) },
		OnInfo:         func(msg string) { infos = append(infos, msg) },
		OnSessionTitle: func(title string) { titles = append(titles, title) },
	})

	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "n1", Method: protocol.UIMethodNotify, NotifyType: "warning", Message: "Extension rate limited"})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "n2", Method: protocol.UIMethodNotify, NotifyType: "info", Message: "Extension synced"})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "t1", Method: protocol.UIMethodSetTitle, Title: "  Refactor Auth Flow  "})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d1", Method: protocol.UIMethodSelect, Title: "Choose mode", Options: []string{"fast", "safe"}})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d2", Method: protocol.UIMethodInput, Title: "Enter tag", Placeholder: "v1"})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d3", Method: protocol.UIMethodEditor, Title: "Edit notes", Prefill: "line1"})
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d4", Method: protocol.UIMethodConfirm, Title: "Proceed?", Message: "Run custom extension step"})

	// 中止后收到新的对话框请求必须立即返回 cancelled: true，绝不阻塞。
	router.AbortAll()
	router.Handle(context.Background(), protocol.ExtensionUIRequest{ID: "d5", Method: protocol.UIMethodSelect, Title: "After abort", Options: []string{"a"}})

	for i := 0; i < 5; i++ {
		select {
		case <-uiCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for extension_ui_response %d/5", i+1)
		}
	}

	if len(warnings) != 1 || warnings[0] != "Extension rate limited" {
		t.Fatalf("expected warning routed, got %#v", warnings)
	}
	if len(infos) != 1 || infos[0] != "Extension synced" {
		t.Fatalf("expected info routed, got %#v", infos)
	}
	if len(titles) != 1 || titles[0] != "Refactor Auth Flow" {
		t.Fatalf("expected setTitle routed to session_title, got %#v", titles)
	}

	run.mu.Lock()
	if len(run.approveReqs) != 1 || run.approveReqs[0].Op != pluginapi.ApproveOpConfirm || !run.approveReqs[0].ForceHuman {
		run.mu.Unlock()
		t.Fatalf("generic confirm must call Approve(ApproveOpConfirm, ForceHuman=true), got %+v", run.approveReqs)
	}
	run.mu.Unlock()

	uiMu.Lock()
	defer uiMu.Unlock()
	if len(uiResps) != 5 {
		t.Fatalf("expected 5 extension_ui_response records, got %d: %+v", len(uiResps), uiResps)
	}
	if uiResps[0].ID != "d1" || uiResps[0].Value != "ok" {
		t.Fatalf("select response mismatch: %+v", uiResps[0])
	}
	if uiResps[3].ID != "d4" || uiResps[3].Confirmed == nil || !*uiResps[3].Confirmed {
		t.Fatalf("confirm response mismatch: %+v", uiResps[3])
	}
	if uiResps[4].ID != "d5" || !uiResps[4].Cancelled {
		t.Fatalf("post-abort dialog must reply cancelled=true, got %+v", uiResps[4])
	}
}
