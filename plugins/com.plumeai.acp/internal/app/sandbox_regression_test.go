package app

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestComputeTurnSandboxWorkspaceAndReadOnlyIsolation(t *testing.T) {
	ws := "/Users/tester/work/demo"
	settings := NormalizedSettings{SandboxMode: "workspace-write"}
	wantAgy := antigravity.AgyAppDataAllowWriteDir

	// 1. 常规可写回合：放行项目目录与 ~/.gemini/antigravity-cli（由宿主用真实 HOME 展开），绝不放开整个 ~/.gemini。
	modeRW, dirsRW, keyRW := computeTurnSandbox(settings, ws, nil, false)
	if modeRW != "workspace-write" {
		t.Fatalf("expected workspace-write, got %q", modeRW)
	}
	if !slices.Contains(dirsRW, ws) || !slices.Contains(dirsRW, wantAgy) {
		t.Fatalf("expected both workspace and %q in allowWriteDirs, got %v", wantAgy, dirsRW)
	}

	// 2. ReadOnly / Plan 回合：独立分池，且 AllowWriteDirs 仅含 ~/.gemini/antigravity-cli、绝不含项目目录。
	modeRO, dirsRO, keyRO := computeTurnSandbox(settings, ws, nil, true)
	if modeRO != "workspace-write" {
		t.Fatalf("expected workspace-write with isolated-empty for ReadOnly persistence, got %q", modeRO)
	}
	if slices.Contains(dirsRO, ws) {
		t.Fatalf("ReadOnly turn must NOT grant write access to workspace %q, got %v", ws, dirsRO)
	}
	if !slices.Contains(dirsRO, wantAgy) {
		t.Fatalf("ReadOnly turn must allow %q for session DB persistence, got %v", wantAgy, dirsRO)
	}
	if keyRO == keyRW {
		t.Fatalf("ReadOnly turn must isolate profileKey from RW turn: keyRO=%q keyRW=%q", keyRO, keyRW)
	}

	// 3. 用户在额外敏感目录黑名单中显式封禁 ~/.gemini 或 ~/.gemini/antigravity-cli 时，不放行该目录。
	_, dirsBlocked1, _ := computeTurnSandbox(NormalizedSettings{
		SandboxMode:       "workspace-write",
		ExtraBlockedRoots: []string{"~/.gemini"},
	}, ws, nil, false)
	if slices.Contains(dirsBlocked1, wantAgy) {
		t.Fatalf("expected ~/.gemini in ExtraBlockedRoots to block %q, got %v", wantAgy, dirsBlocked1)
	}
	_, dirsBlocked2, _ := computeTurnSandbox(NormalizedSettings{
		SandboxMode:       "workspace-write",
		ExtraBlockedRoots: []string{"/Users/tester/.gemini/antigravity-cli"},
	}, ws, nil, false)
	if slices.Contains(dirsBlocked2, wantAgy) {
		t.Fatalf("expected absolute antigravity-cli in ExtraBlockedRoots to block %q, got %v", wantAgy, dirsBlocked2)
	}

	// 4. 显式选择 none 或 read-only 档位时严格尊重用户配置。
	modeNone, dirsNone, _ := computeTurnSandbox(NormalizedSettings{SandboxMode: "none"}, ws, nil, false)
	if modeNone != "none" || len(dirsNone) != 0 {
		t.Fatalf("expected none with empty dirs, got mode=%q dirs=%v", modeNone, dirsNone)
	}
	modeStrictRO, dirsStrictRO, _ := computeTurnSandbox(NormalizedSettings{SandboxMode: "read-only"}, ws, nil, false)
	if modeStrictRO != "read-only" || len(dirsStrictRO) != 0 {
		t.Fatalf("expected read-only with empty dirs, got mode=%q dirs=%v", modeStrictRO, dirsStrictRO)
	}

	// 5. full 权限模式（非只读、默认 workspace-write）自动切至 none 沙箱并独立分池，但 ReadOnly 与显式 read-only 沙箱仍严格保留。
	modeFull, dirsFull, keyFull := computeTurnSandboxForMode(settings, ws, nil, false, "full")
	if modeFull != "none" || len(dirsFull) != 0 || keyFull == keyRW {
		t.Fatalf("expected full mode to switch workspace-write to none with distinct pool key, got mode=%q dirs=%v key=%q (rw=%q)", modeFull, dirsFull, keyFull, keyRW)
	}
	modeFullRO, dirsFullRO, _ := computeTurnSandboxForMode(settings, ws, nil, true, "full")
	if modeFullRO != "workspace-write" || slices.Contains(dirsFullRO, ws) {
		t.Fatalf("ReadOnly must override full mode sandbox relaxation, got mode=%q dirs=%v", modeFullRO, dirsFullRO)
	}
	modeFullStrictRO, _, _ := computeTurnSandboxForMode(NormalizedSettings{SandboxMode: "read-only"}, ws, nil, false, "full")
	if modeFullStrictRO != "read-only" {
		t.Fatalf("explicit read-only sandbox setting must be respected even in full mode, got %q", modeFullStrictRO)
	}
}

func TestHostStdioAdapterSpawnWithSeedsEncodesWirePayload(t *testing.T) {
	srv, plugin, err := NewServer(Options{TitleTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer plugin.DisposeAll()

	var gotPayload map[string]any
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithTimeout(5*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, action string, raw json.RawMessage) (json.RawMessage, error) {
			if action == "spawn" {
				if err := json.Unmarshal(raw, &gotPayload); err != nil {
					t.Errorf("unmarshal spawn payload: %v", err)
				}
				return nil, pluginapi.NewError(pluginapi.CodePermissionDenied, "stop-after-capture")
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)
	// 默认 native_only 下不触发 spawn。
	_, _, err = h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-title-skip",
		SessionID: "sess-title-skip",
		EngineID:  antigravity.EngineID,
		Action:    "title",
		Text:      "默认模式不应拉起临时进程",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn(title, native_only) failed: %v", err)
	}
	if gotPayload != nil {
		t.Fatalf("expected no spawn in default native_only mode, got %#v", gotPayload)
	}

	// 显式切为 dedicated 后验证 TempDirSeedFiles 线协议透传。
	savePayload, _ := json.Marshal(uischema.ActionEvent{
		DocumentID: ui.SettingsSlotID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   1,
		ActionID:   ui.ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ui.FieldSandboxMode:      json.RawMessage(`"workspace-write"`),
			ui.FieldPermissionPolicy: json.RawMessage(`"follow"`),
			ui.FieldAutoTitleMode:    json.RawMessage(`"dedicated"`),
		},
	})
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: ui.SettingsSlotID,
		SlotID:    ui.SettingsSlotID,
		ActionID:  ui.ActionSaveSettings,
		Payload:   savePayload,
	}); err != nil {
		t.Fatalf("saveSettings(dedicated) failed: %v", err)
	}

	_, _, err = h.RunEngineTurn(pluginapi.EngineTurnRequest{
		TurnID:    "turn-title-seed",
		SessionID: "sess-title-seed",
		EngineID:  antigravity.EngineID,
		Action:    "title",
		Text:      "测试隔离起名种子文件",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn(title) failed: %v", err)
	}
	if gotPayload == nil {
		t.Fatal("expected spawn capability called during title turn")
	}
	if tempDir, _ := gotPayload["tempDir"].(bool); !tempDir {
		t.Fatalf("expected tempDir=true in wire payload, got %#v", gotPayload)
	}
	seeds, ok := gotPayload["tempDirSeedFiles"].([]any)
	if !ok || len(seeds) == 0 {
		t.Fatalf("expected tempDirSeedFiles encoded in wire payload, got %#v", gotPayload)
	}
}
