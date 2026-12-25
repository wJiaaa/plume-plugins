// e2e_test.go 基于 plugintest 端到端验证 Codex 纯 Go 原生插件引擎、审批/问答、原生 UI 文档校验、动作交互与 ui.rpc 兼容。
package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/engine"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

type fakeCodexProcess struct {
	id      string
	pid     int
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter
	exitCh  chan struct{}
	once    sync.Once
	writeMu sync.Mutex
}

func (p *fakeCodexProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeCodexProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeCodexProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakeCodexProcess) PID() int              { return p.pid }
func (p *fakeCodexProcess) ResolvedCWD() string   { return "/tmp/isolated" }
func (p *fakeCodexProcess) TempDir() string       { return "" }
func (p *fakeCodexProcess) Wait() error {
	<-p.exitCh
	return nil
}
func (p *fakeCodexProcess) CloseStdin() error             { return p.stdinW.Close() }
func (p *fakeCodexProcess) Terminate(time.Duration) error { p.finish(); return nil }
func (p *fakeCodexProcess) Kill() error                   { p.finish(); return nil }

func (p *fakeCodexProcess) writeStdout(raw []byte) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_, _ = p.stdoutW.Write(raw)
}

func (p *fakeCodexProcess) finish() {
	p.once.Do(func() {
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinW.Close()
		close(p.exitCh)
	})
}

type fakeCodexRuntime struct {
	mu         sync.Mutex
	nextProc   int
	nextTurn   int
	activeTurn string
	procs      map[string]*fakeCodexProcess
	steerCh    chan string
	turnReady  chan string
	holdTurn   bool
	onFrame    func(procID, method string, id any, params map[string]any) bool
}

func newFakeCodexRuntime() *fakeCodexRuntime {
	return &fakeCodexRuntime{
		procs:     make(map[string]*fakeCodexProcess),
		steerCh:   make(chan string, 2),
		turnReady: make(chan string, 2),
	}
}

func (f *fakeCodexRuntime) Resolve(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{
		Found:       true,
		Path:        "/usr/local/bin/codex",
		Fingerprint: "codex-fp-1",
		Platform:    "darwin",
	}, nil
}

func (f *fakeCodexRuntime) Spawn(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
	f.mu.Lock()
	f.nextProc++
	pid := 4000 + f.nextProc
	procID := fmt.Sprintf("codex-%d", f.nextProc)
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	p := &fakeCodexProcess{
		id:      procID,
		pid:     pid,
		stdinR:  stdinR,
		stdinW:  stdinW,
		stdoutR: stdoutR,
		stdoutW: stdoutW,
		stderrR: stderrR,
		stderrW: stderrW,
		exitCh:  make(chan struct{}),
	}
	f.procs[procID] = p
	f.mu.Unlock()

	if len(spec.Args) > 0 && spec.Args[0] == "--version" {
		go func() {
			p.writeStdout([]byte("codex-cli 0.155.0\n"))
			p.finish()
		}()
		return p, nil
	}

	go func() {
		defer func() { _ = stdinR.Close() }()
		sc := bufio.NewScanner(stdinR)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			rawLine := strings.TrimSpace(sc.Text())
			if rawLine == "" {
				continue
			}
			var frame map[string]any
			if json.Unmarshal([]byte(rawLine), &frame) != nil {
				continue
			}
			method, _ := frame["method"].(string)
			id := frame["id"]
			params, _ := frame["params"].(map[string]any)
			go f.handleFrame(procID, method, id, params)
		}
	}()
	return p, nil
}

func (f *fakeCodexRuntime) handleFrame(procID, method string, id any, params map[string]any) {
	if f.onFrame != nil && f.onFrame(procID, method, id, params) {
		return
	}
	switch method {
	case protocol.MethodInitialize:
		f.emitJSON(procID, map[string]any{
			"id": id,
			"result": map[string]any{
				"userAgent": "codex-app-server/0.155.0",
				"codexHome": "/Users/test/.codex",
			},
		})
	case protocol.MethodModelList:
		f.emitJSON(procID, map[string]any{
			"id": id,
			"result": map[string]any{
				"data": []any{
					map[string]any{
						"id":                        "gpt-5-codex",
						"model":                     "gpt-5-codex",
						"displayName":               "GPT-5 Codex",
						"contextWindow":             200000,
						"defaultReasoningEffort":    "medium",
						"supportedReasoningEfforts": []any{"low", "medium", "high"},
						"inputModalities":           []any{"text", "image"},
					},
				},
			},
		})
	case protocol.MethodAccountRateLimitsRead:
		f.emitJSON(procID, map[string]any{
			"id": id,
			"result": map[string]any{
				"rateLimits": map[string]any{
					"planType":  "pro",
					"primary":   map[string]any{"usedPercent": 25, "windowDurationMins": 300, "resetsAt": time.Now().Add(2 * time.Hour).Unix()},
					"secondary": map[string]any{"usedPercent": 40, "windowDurationMins": 10080, "resetsAt": time.Now().Add(48 * time.Hour).Unix()},
					"credits":   map[string]any{"hasCredits": true, "balance": "$15.00"},
				},
			},
		})
	case protocol.MethodThreadStart:
		f.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"thread": map[string]any{"id": "thr-e2e", "model": "gpt-5-codex"}}})
	case protocol.MethodTurnStart:
		f.mu.Lock()
		f.nextTurn++
		codexTurnID := fmt.Sprintf("ct-%d", f.nextTurn)
		f.activeTurn = codexTurnID
		hold := f.holdTurn
		f.mu.Unlock()
		f.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"turn": map[string]any{"id": codexTurnID}}})
		f.emitJSON(procID, map[string]any{"method": "turn/started", "params": map[string]any{"threadId": "thr-e2e", "turn": map[string]any{"id": codexTurnID}}})
		if hold {
			f.turnReady <- codexTurnID
			msg := <-f.steerCh
			f.emitJSON(procID, map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": "thr-e2e", "turnId": codexTurnID, "itemId": "m1", "delta": "steered:" + msg}})
			f.emitJSON(procID, map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "thr-e2e", "turn": map[string]any{"id": codexTurnID, "status": "completed"}}})
			return
		}
		f.emitJSON(procID, map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{"threadId": "thr-e2e", "turnId": codexTurnID, "tokenUsage": map[string]any{"modelContextWindow": 380000, "last": map[string]any{"totalTokens": 12000}}}})
		f.emitJSON(procID, map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": "thr-e2e", "turnId": codexTurnID, "itemId": "m1", "delta": "hello from codex"}})
		f.emitJSON(procID, map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "thr-e2e", "turn": map[string]any{"id": codexTurnID, "status": "completed"}}})
	case protocol.MethodTurnSteer:
		f.mu.Lock()
		codexTurnID := f.activeTurn
		f.mu.Unlock()
		f.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{"turnId": codexTurnID}})
		text := ""
		if inputs, ok := params["input"].([]any); ok && len(inputs) > 0 {
			if rec, ok := inputs[0].(map[string]any); ok {
				text, _ = rec["text"].(string)
			}
		}
		f.steerCh <- text
	case protocol.MethodSkillsList:
		f.emitJSON(procID, map[string]any{
			"id": id,
			"result": map[string]any{
				"data": []any{
					map[string]any{
						"cwd": "/repo",
						"skills": []any{
							map[string]any{"name": "review-pr", "description": "Review pull request", "enabled": true},
							map[string]any{"name": "disabled-skill", "description": "Should skip", "enabled": false},
						},
					},
				},
			},
		})
	case protocol.MethodThreadCompactStart:
		tid, _ := params["threadId"].(string)
		f.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{}})
		f.emitJSON(procID, map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{"threadId": tid, "tokenUsage": map[string]any{"modelContextWindow": 200000, "last": map[string]any{"totalTokens": 12000}}}})
		f.emitJSON(procID, map[string]any{"method": "thread/compacted", "params": map[string]any{"threadId": tid, "turnId": "cmp-1"}})
	case protocol.MethodThreadUnsubscribe:
		f.emitJSON(procID, map[string]any{"id": id, "result": map[string]any{}})
	default:
		if id != nil {
			f.emitJSON(procID, map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "method not found: " + method}})
		}
	}
}

func (f *fakeCodexRuntime) emitJSON(procID string, obj any) {
	f.mu.Lock()
	p := f.procs[procID]
	f.mu.Unlock()
	if p == nil {
		return
	}
	raw, _ := json.Marshal(obj)
	p.writeStdout(append(raw, '\n'))
}

func TestCodexPluginE2EEngineNativeUIAndRPC(t *testing.T) {
	rt := newFakeCodexRuntime()
	p, err := New(Options{ResolveBinary: rt.Resolve, SpawnProcess: rt.Spawn, DisableIdleTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Shutdown("test_done")

	h := plugintest.New(t, p.Server(), plugintest.WithAllCapabilities())

	// 1. 模型列举。
	modelsResp, err := h.ListEngineModels("codex")
	if err != nil || len(modelsResp.Models) != 1 || modelsResp.Models[0].ModelID != "gpt-5-codex" {
		t.Fatalf("ListEngineModels failed: %+v err=%v", modelsResp, err)
	}

	// 2. 挂载 native_settings 并严格校验发布文档。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: NativeSettingsID,
		SlotID:    string(uischema.SlotNativeSettings),
		Kind:      pluginapi.UISlotKind(uischema.SlotNativeSettings),
	}); err != nil {
		t.Fatal(err)
	}
	settingsDoc, rev := latestPublishedDoc(t, h, NativeSettingsID)
	if err := settingsDoc.Validate(); err != nil {
		t.Fatalf("native_settings doc.Validate failed: %v", err)
	}

	// 3. 验证通过原生设置页提交非法 extraArgs（含 --yolo）时被内联拦截、不落盘且保留草稿。
	badEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ControlOverridePath:  json.RawMessage(`""`),
			ControlDefaultEffort: json.RawMessage(`"high"`),
			ControlFastMode:      json.RawMessage(`true`),
			ControlAutoMarkRead:  json.RawMessage(`true`),
			ControlExtraArgs:     json.RawMessage(`"--yolo"`),
		},
	}
	if err := uischema.ValidateAction(settingsDoc, badEv); err != nil {
		t.Fatalf("ValidateAction(badEv) failed: %v", err)
	}
	rawBad, _ := json.Marshal(badEv)
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  ActionSaveSettings,
		Payload:   rawBad,
	}); err != nil {
		t.Fatal(err)
	}
	if _, exists := h.SettingValue(engine.SettingsKeyExtraArgs); exists {
		t.Fatal("blocked --yolo extraArgs must not be persisted")
	}
	invalidDoc, rev := latestPublishedDoc(t, h, NativeSettingsID)
	rawInvalidDoc, _ := json.Marshal(invalidDoc)
	if !strings.Contains(string(rawInvalidDoc), "禁止覆盖审批或沙箱安全策略参数") {
		t.Fatalf("expected inline validation error in native_settings doc, got %s", string(rawInvalidDoc))
	}

	// 4. 提交合法偏好配置，触发保存、重启、provider.changed 与 notify。
	goodEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ControlOverridePath:  json.RawMessage(`""`),
			ControlDefaultEffort: json.RawMessage(`"high"`),
			ControlFastMode:      json.RawMessage(`true`),
			ControlAutoMarkRead:  json.RawMessage(`true`),
			ControlExtraArgs:     json.RawMessage(`"--profile work"`),
		},
	}
	if err := uischema.ValidateAction(invalidDoc, goodEv); err != nil {
		t.Fatalf("ValidateAction(goodEv) failed: %v", err)
	}
	rawGood, _ := json.Marshal(goodEv)
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  ActionSaveSettings,
		Payload:   rawGood,
	}); err != nil {
		t.Fatal(err)
	}
	if rawEff, ok := h.SettingValue(engine.SettingsKeyDefaultEffort); !ok || string(rawEff) != `"high"` {
		t.Fatalf("expected defaultEffort=high saved, got %s (ok=%v)", rawEff, ok)
	}
	if len(h.ProviderChanges()) == 0 {
		t.Fatal("expected provider.changed notification after save_settings")
	}

	// 5. 手动查询配额并同时验证 rail_meter 文档结构与 refresh 动作合法性。
	quotaDocPrev, rev := latestPublishedDoc(t, h, NativeSettingsID)
	quotaEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionReadQuota,
		Values: map[string]json.RawMessage{
			ControlOverridePath:  json.RawMessage(`""`),
			ControlDefaultEffort: json.RawMessage(`"high"`),
			ControlFastMode:      json.RawMessage(`true`),
			ControlAutoMarkRead:  json.RawMessage(`true`),
			ControlExtraArgs:     json.RawMessage(`"--profile work"`),
		},
	}
	if err := uischema.ValidateAction(quotaDocPrev, quotaEv); err != nil {
		t.Fatalf("ValidateAction(read_quota) failed: %v", err)
	}
	rawQuota, _ := json.Marshal(quotaEv)
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  ActionReadQuota,
		Payload:   rawQuota,
	}); err != nil {
		t.Fatal(err)
	}
	var (
		railDoc uischema.Document
		railRev uint64
	)
	winDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(winDeadline) {
		pubs := h.PublishedUIs()
		found := false
		for i := len(pubs) - 1; i >= 0; i-- {
			if pubs[i].SurfaceID == RailMeterID {
				if doc, derr := uischema.DecodeDocument(pubs[i].Document); derr == nil && len(doc.Nodes) >= 3 {
					refreshReady := false
					for _, n := range doc.Nodes {
						if n.Kind == uischema.NodeButton && n.ID == "refresh" && !n.Disabled {
							refreshReady = true
							break
						}
					}
					if refreshReady {
						railDoc, railRev = doc, pubs[i].Revision
						found = true
						break
					}
				}
			}
		}
		if found {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := railDoc.Validate(); err != nil {
		t.Fatalf("rail_meter doc.Validate failed: %v", err)
	}
	if len(railDoc.Nodes) < 3 {
		t.Fatalf("expected rail_meter rings + credits + refresh button, got %+v", railDoc.Nodes)
	}
	railRefreshEv := uischema.ActionEvent{
		DocumentID: RailMeterID,
		Slot:       uischema.SlotRailMeter,
		Revision:   railRev,
		ActionID:   "refresh",
		Values:     map[string]json.RawMessage{},
	}
	if err := uischema.ValidateAction(railDoc, railRefreshEv); err != nil {
		t.Fatalf("ValidateAction(rail_meter refresh) failed: %v", err)
	}
	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: "ext:" + PluginID + ":" + NativeSettingsID}); err != nil {
		t.Fatalf("UnmountUI prefixed surface failed: %v", err)
	}

	// 6. 执行单回合推理与运行中 SteerTurn。
	res, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID: "turn-e2e-1", EngineID: "codex", ModelID: "gpt-5-codex", Text: "hello",
	})
	if err != nil || res.StopReason != "done" || res.Text != "hello from codex" || len(evs) == 0 {
		t.Fatalf("RunEngineTurn failed: res=%+v evs=%d err=%v", res, len(evs), err)
	}
	sawProviderChanged := false
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	obsDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(obsDeadline) {
		for _, ch := range h.ProviderChanges() {
			if ch.Reason == "codex_context_window_observed" {
				sawProviderChanged = true
				break
			}
		}
		if sawProviderChanged {
			break
		}
		<-tick.C
	}
	if !sawProviderChanged {
		t.Fatalf("expected provider.changed(codex_context_window_observed), got %+v", h.ProviderChanges())
	}
	updatedModels, err := h.ListEngineModels("codex")
	if err != nil || len(updatedModels.Models) != 1 || updatedModels.Models[0].ContextWindow != 380000 {
		t.Fatalf("expected ListEngineModels to reflect observed ContextWindow=380000, got %+v err=%v", updatedModels, err)
	}

	rt.mu.Lock()
	rt.holdTurn = true
	rt.mu.Unlock()
	turnDone := make(chan pluginapi.EngineTurnResult, 1)
	go func() {
		r, _, _ := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID: "turn-e2e-steer", EngineID: "codex", ModelID: "gpt-5-codex", Text: "start",
		})
		turnDone <- r
	}()
	select {
	case <-rt.turnReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn ready before steer")
	}
	steerResp, err := h.SteerEngineTurn(pluginapi.EngineTurnSteerRequest{
		TurnID: "turn-e2e-steer", EngineID: "codex", Text: "pivot now",
	})
	if err != nil || !steerResp.Accepted {
		t.Fatalf("SteerEngineTurn failed: %+v err=%v", steerResp, err)
	}
	select {
	case r := <-turnDone:
		if r.StopReason != "done" || r.Text != "steered:pivot now" {
			t.Fatalf("unexpected steered turn result: %+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for steered turn completion")
	}
}

func latestPublishedDoc(t *testing.T, h *plugintest.Harness, surfaceID string) (uischema.Document, uint64) {
	t.Helper()
	pubs := h.PublishedUIs()
	for i := len(pubs) - 1; i >= 0; i-- {
		if pubs[i].SurfaceID == surfaceID && len(pubs[i].Document) > 0 {
			doc, err := uischema.DecodeDocument(pubs[i].Document)
			if err != nil {
				t.Fatalf("DecodeDocument(%s) failed: %v", surfaceID, err)
			}
			return doc, pubs[i].Revision
		}
	}
	t.Fatalf("no published UI document found for surface %q", surfaceID)
	return uischema.Document{}, 0
}

func TestBuildNativeSettingsDocumentDashboardContract(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	ver := "0.155.0"
	pid := 4200
	home := "/Users/test/.codex"
	ua := "codex-app-server/0.155.0"
	plan := "pro"
	bal := "$15.00"
	win5h := 300.0
	win7d := 10080.0
	reset5h := float64(now.Add(2 * time.Hour).Unix())
	reset7d := float64(now.Add(48 * time.Hour).Unix())

	// 1. 正常状态：顶部恰有 3 个 KPI、无常驻 Callout、3 个标准 Tab 分段，进度条以剩余百分比表示。
	normalDoc := BuildNativeSettingsDocument(SettingsSnapshot{
		CLI:         engine.CLIInfo{Found: true, Path: "/usr/local/bin/codex", Version: &ver},
		HostStatus:  host.Status{State: "running", PID: &pid, CodexHome: &home, UserAgent: &ua},
		ActiveTurns: 1,
		Form:        SettingsFormDraft{DefaultEffort: "medium", FastMode: true},
		Models:      []pluginapi.EngineModel{{ModelID: "gpt-5-codex", Name: "GPT-5 Codex", ContextWindow: 200000}},
		RateLimits: &protocol.AccountRateLimitSnapshot{
			PlanType:  &plan,
			Primary:   &protocol.AccountRateLimitWindow{UsedPercent: 38, WindowDurationMins: &win5h, ResetsAt: &reset5h},
			Secondary: &protocol.AccountRateLimitWindow{UsedPercent: 80, WindowDurationMins: &win7d, ResetsAt: &reset7d},
			Credits:   &protocol.AccountCreditsSnapshot{HasCredits: true, Balance: &bal},
		},
		RateLimitsAtMs: now.UnixMilli(),
		NowMs:          now.UnixMilli(),
	})
	if err := normalDoc.Validate(); err != nil {
		t.Fatalf("normal doc.Validate failed: %v", err)
	}
	if rawNormal, err := json.Marshal(normalDoc); err != nil {
		t.Fatalf("marshal normal doc failed: %v", err)
	} else if _, err := uischema.DecodeDocument(rawNormal); err != nil {
		t.Fatalf("DecodeDocument(normal) failed: %v", err)
	}
	if normalDoc.Badge != "" {
		t.Fatalf("expected empty top-level Badge, got %q", normalDoc.Badge)
	}

	var (
		tabs             []string
		preambleKVs      []uischema.Node
		preambleCallouts int
		preambleEndRow   bool
		seenFirstTab     bool
		progressNodes    []uischema.Node
	)
	for _, n := range normalDoc.Nodes {
		if n.Kind == uischema.NodeDivider && n.Label != "" {
			seenFirstTab = true
			tabs = append(tabs, n.Label)
			continue
		}
		if !seenFirstTab {
			switch n.Kind {
			case uischema.NodeKV:
				preambleKVs = append(preambleKVs, n)
			case uischema.NodeCallout:
				preambleCallouts++
			case uischema.NodeRow:
				if n.Align == "end" && len(n.Children) == 1 && n.Children[0].ID == ActionRestartServer {
					preambleEndRow = true
				}
			}
		}
		if n.Kind == uischema.NodeProgress {
			progressNodes = append(progressNodes, n)
		}
	}
	if len(preambleKVs) != 3 {
		t.Fatalf("expected 3 preamble KPI KVs, got %d", len(preambleKVs))
	}
	if preambleKVs[0].Value != "v0.155.0" || preambleKVs[1].Value != "5h 剩 62%" || preambleKVs[2].Value != "1" {
		t.Fatalf("unexpected KPI values: %+v", preambleKVs)
	}
	if preambleCallouts != 0 {
		t.Fatalf("expected 0 preamble callouts in normal state, got %d", preambleCallouts)
	}
	if !preambleEndRow {
		t.Fatal("expected preamble quick action row with Align=end and ActionRestartServer")
	}
	wantTabs := []string{"偏好与安全", "配额与模型", "运行诊断"}
	if strings.Join(tabs, "|") != strings.Join(wantTabs, "|") {
		t.Fatalf("unexpected tabs: got %v, want %v", tabs, wantTabs)
	}
	if len(progressNodes) != 2 {
		t.Fatalf("expected 2 quota progress nodes, got %d", len(progressNodes))
	}
	if v, ok := progressNodes[0].NumberValue(); !ok || v != 62 || strings.Contains(progressNodes[0].Label, "已用") {
		t.Fatalf("expected primary progress value=62 without '已用' in label, got %+v", progressNodes[0])
	}

	// 2. 最坏情况：25 个模型、鉴权失败、运行错误、表单错误与双配额窗口，必须严格通过校验且总节点数远低于 128。
	manyModels := make([]pluginapi.EngineModel, 0, 25)
	for i := 0; i < 25; i++ {
		manyModels = append(manyModels, pluginapi.EngineModel{
			ModelID:       fmt.Sprintf("gpt-5-codex-%02d", i),
			Name:          fmt.Sprintf("GPT-5 Codex %02d", i),
			ContextWindow: 200000,
		})
	}
	worstDoc := BuildNativeSettingsDocument(SettingsSnapshot{
		CLI:                    engine.CLIInfo{Found: true, Path: "/usr/local/bin/codex", Version: &ver},
		HostStatus:             host.Status{State: "running", PID: &pid, CodexHome: &home, UserAgent: &ua},
		ActiveTurns:            3,
		Models:                 manyModels,
		ModelsFromCache:        true,
		ModelsError:            "使用缓存模型目录：最近一次拉取超时",
		RateLimits:             &protocol.AccountRateLimitSnapshot{PlanType: &plan, Primary: &protocol.AccountRateLimitWindow{UsedPercent: 95, WindowDurationMins: &win5h}, Secondary: &protocol.AccountRateLimitWindow{UsedPercent: 80, WindowDurationMins: &win7d}},
		RateLimitsAtMs:         now.UnixMilli(),
		RateLimitsAuthRequired: true,
		RateLimitsError:        "登录已过期",
		RuntimeError:           "共享进程重启异常",
		Form: SettingsFormDraft{
			OverridePath:     "/bad/path",
			OverridePathErr:  "无效路径",
			DefaultEffort:    "ultra",
			DefaultEffortErr: "档位不支持",
			FastMode:         true,
			ExtraArgsText:    "--yolo",
			ExtraArgsErr:     "禁止覆盖安全策略参数",
			FeedbackTone:     uischema.ToneDanger,
			FeedbackMessage:  "配置校验未通过",
		},
		NowMs: now.UnixMilli(),
	})
	if err := worstDoc.Validate(); err != nil {
		t.Fatalf("worst-case doc.Validate failed: %v", err)
	}
	rawWorst, err := json.Marshal(worstDoc)
	if err != nil {
		t.Fatalf("marshal worst-case doc failed: %v", err)
	}
	if _, err := uischema.DecodeDocument(rawWorst); err != nil {
		t.Fatalf("DecodeDocument(worst-case) failed: %v", err)
	}
	if !strings.Contains(string(rawWorst), "`codex login`") {
		t.Fatal("expected backtick-wrapped `codex login` command in auth warning")
	}
}
