package magpie

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestPluginEndToEndProtocolFlow(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(CredentialsPath(dir), []byte(`{
  "defaultModel": "magpie/openai/gpt-5",
  "magpie": {
    "baseUrl": "http://127.0.0.1:3425",
    "apiKey": "magpie-live-secret",
    "models": [
      {"id": "openai/gpt-5", "name": "GPT-5", "context": 256000, "output": 32000}
    ]
  }
}`), 0o600); err != nil {
		t.Fatalf("seed credentials: %v", err)
	}
	if err := os.WriteFile(InstructionsPath(dir), []byte("Always answer concisely."), 0o600); err != nil {
		t.Fatalf("seed AGENTS.md: %v", err)
	}
	if err := os.WriteFile(MCPConfigPath(dir), []byte(`{
  "mcpServers": {
    "docs": {"command": "npx", "args": ["-y", "docs-mcp"]}
  }
}`), 0o600); err != nil {
		t.Fatalf("seed mcp.json: %v", err)
	}

	var (
		mu             sync.Mutex
		defaultModel   = "anthropic/claude-sonnet"
		syncedRequests []pluginapi.MCPSyncRequest
		clipboardText  string
	)
	p, err := New(Options{
		DataDir:      dir,
		HomeDir:      dir,
		PollInterval: 40 * time.Millisecond,
		Logf:         func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("New plugin: %v", err)
	}

	fh := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapProviderDefaultModel, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			switch req.Action {
			case pluginapi.ProviderDefaultModelActionGet:
				mu.Lock()
				cur := defaultModel
				mu.Unlock()
				raw, _ := json.Marshal(pluginapi.ProviderDefaultModelPayload{ModelID: cur})
				return pluginapi.CapabilityResult{Data: raw}, nil
			case pluginapi.ProviderDefaultModelActionSet:
				var body pluginapi.ProviderDefaultModelPayload
				if err := json.Unmarshal(req.Payload, &body); err != nil {
					return pluginapi.CapabilityResult{}, err
				}
				mu.Lock()
				defaultModel = body.ModelID
				mu.Unlock()
				raw, _ := json.Marshal(pluginapi.ProviderDefaultModelPayload{ModelID: body.ModelID})
				return pluginapi.CapabilityResult{Data: raw}, nil
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported action")
			}
		}),
		plugintest.WithServiceHandler(pluginapi.MCPServiceName, func(_ context.Context, req pluginapi.ServiceCallRequest) (pluginapi.ServiceCallResponse, error) {
			if req.Method != pluginapi.MCPServiceMethodSync {
				return pluginapi.ServiceCallResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown method")
			}
			var syncReq pluginapi.MCPSyncRequest
			if err := json.Unmarshal(req.Payload, &syncReq); err != nil {
				return pluginapi.ServiceCallResponse{}, err
			}
			mu.Lock()
			syncedRequests = append(syncedRequests, syncReq)
			mu.Unlock()
			return pluginapi.ServiceCallResponse{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapClipboardWrite, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			var body struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(req.Payload, &body)
			mu.Lock()
			clipboardText = body.Text
			mu.Unlock()
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
		}),
	)

	// 1. 启动后应写出 Agent 文件夹、同步默认模型并同步强类型 MCP。
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(syncedRequests) > 0 && defaultModel == "magpie/openai/gpt-5"
	}, "startup default model & external MCP sync")

	if _, err := os.Stat(filepath.Join(AgentDir(dir), "plume.agent.js")); err != nil {
		t.Fatalf("expected plume.agent.js created on startup: %v", err)
	}
	mu.Lock()
	firstSync := syncedRequests[0]
	mu.Unlock()
	if firstSync.SourceLabel != SourceLabel || len(firstSync.Servers) != 1 || firstSync.Servers[0].Name != "docs" {
		t.Fatalf("unexpected initial MCP sync: %+v", firstSync)
	}

	// 2. provider.list 返回脱敏供应商，provider.token 返回实时密钥。
	listResp, err := fh.ListProviders()
	if err != nil {
		t.Fatalf("ListProviders: %v", err)
	}
	if len(listResp.Providers) != 1 || listResp.Providers[0].ID != ProviderID {
		t.Fatalf("unexpected providers: %+v", listResp.Providers)
	}
	tokResp, err := fh.FetchProviderToken(pluginapi.ProviderTokenRequest{ProviderID: ProviderID})
	if err != nil || tokResp.Token != "magpie-live-secret" {
		t.Fatalf("FetchProviderToken = (%+v, %v), want magpie-live-secret", tokResp, err)
	}

	// 3. model.context 拦截器实时读取 AGENTS.md 并插在 conventions 段之前。
	mcPayload, _ := json.Marshal(modelContextPayload{
		Sections: []promptSection{
			{ID: "sys", Category: "identity", Text: "sys"},
			{ID: "repo", Category: "conventions", Text: "repo rules"},
		},
	})
	mcResp, err := fh.Intercept(pluginapi.HookInterceptRequest{
		Hook:    pluginapi.InterceptModelContext,
		Phase:   pluginapi.PhaseBefore,
		Payload: mcPayload,
	})
	if err != nil {
		t.Fatalf("Intercept model.context: %v", err)
	}
	var patch modelContextPatch
	if err := json.Unmarshal(mcResp.Patch, &patch); err != nil {
		t.Fatalf("unmarshal model.context patch: %v", err)
	}
	if len(patch.Sections) != 3 || patch.Sections[1].ID != InstructionsSectionID {
		t.Fatalf("unexpected model.context sections: %+v", patch.Sections)
	}

	// 4. native_settings 挂载后发布合法 uischema 文档，点击复制按钮写入剪贴板。
	if err := fh.MountUI(pluginapi.UIMountRequest{
		SurfaceID: SettingsSurfaceID,
		SlotID:    SettingsSurfaceID,
		Kind:      pluginapi.UISlotNativeSettings,
	}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return len(fh.PublishedUIs()) > 0
	}, "native_settings publish")
	pubs := fh.PublishedUIs()
	var doc uischema.Document
	if err := json.Unmarshal(pubs[len(pubs)-1].Document, &doc); err != nil {
		t.Fatalf("unmarshal published settings doc: %v", err)
	}
	if err := doc.Validate(); err != nil {
		t.Fatalf("published settings doc invalid: %v", err)
	}

	if err := fh.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: SettingsSurfaceID,
		SlotID:    SettingsSurfaceID,
		ActionID:  "copy_agent_dir",
	}); err != nil {
		t.Fatalf("TriggerUIAction copy_agent_dir: %v", err)
	}
	mu.Lock()
	gotClip := clipboardText
	mu.Unlock()
	if gotClip != AgentDir(dir) {
		t.Fatalf("clipboard = %q, want %q", gotClip, AgentDir(dir))
	}

	// 5. Magpie 删掉 mcp.json 后监听循环自动以空切片清空托管 MCP。
	if err := os.Remove(MCPConfigPath(dir)); err != nil {
		t.Fatalf("remove mcp.json: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(syncedRequests) >= 2 && len(syncedRequests[len(syncedRequests)-1].Servers) == 0
	}, "mcp.json removal triggers empty sync")

	// 6. 设置页删除供应商应移除 credentials.json 中的 magpie 块并恢复原默认模型。
	if err := fh.RemoveProvider(pluginapi.ProviderRemoveRequest{ProviderID: ProviderID}); err != nil {
		t.Fatalf("RemoveProvider: %v", err)
	}
	mu.Lock()
	gotDefault := defaultModel
	mu.Unlock()
	if gotDefault != "anthropic/claude-sonnet" {
		t.Fatalf("default model after remove = %q, want anthropic/claude-sonnet", gotDefault)
	}
	afterList, err := fh.ListProviders()
	if err != nil || len(afterList.Providers) != 0 {
		t.Fatalf("expected 0 providers after remove, got (%+v, %v)", afterList.Providers, err)
	}
}

func TestPluginMCPPermissionDeniedShownCleanlyInUI(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(MCPConfigPath(dir), []byte(`{"mcpServers":{"s1":{"command":"echo"}}}`), 0o600); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}

	p, err := New(Options{
		DataDir:     dir,
		HomeDir:     dir,
		DisablePoll: true,
		Logf:        func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	fh := plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithServiceHandler(pluginapi.MCPServiceName, func(_ context.Context, _ pluginapi.ServiceCallRequest) (pluginapi.ServiceCallResponse, error) {
			return pluginapi.ServiceCallResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, "external mcp management requires explicit user authorization")
		}),
	)

	waitUntil(t, 2*time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.lastMCPStatus == mcpSyncAuthDenied
	}, "mcpSyncAuthDenied state")

	if err := fh.MountUI(pluginapi.UIMountRequest{
		SurfaceID: SettingsSurfaceID,
		SlotID:    SettingsSurfaceID,
		Kind:      pluginapi.UISlotNativeSettings,
	}); err != nil {
		t.Fatalf("MountUI: %v", err)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return len(fh.PublishedUIs()) > 0
	}, "ui published after denied")

	doc := BuildSettingsDocument(pluginapi.LocaleEn, ViewState{
		AgentDir:        "~/.plume-mygo/plugin-data/com.plumeai.magpie/plume",
		CredentialsPath: "~/.plume-mygo/plugin-data/com.plumeai.magpie/credentials.json",
		MCPCount:        1,
		MCPStatus:       mcpSyncAuthDenied,
	})
	if err := doc.Validate(); err != nil {
		t.Fatalf("english settings doc invalid: %v", err)
	}
}

func TestManifestDeclaresPlumeMCPInject(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Version != PluginVersion {
		t.Fatalf("manifest version = %q, want PluginVersion %q", m.Version, PluginVersion)
	}
	hasExternalMCPCap := false
	for _, c := range m.Capabilities {
		if c.Name == pluginapi.CapMCPExternalManage {
			hasExternalMCPCap = true
			break
		}
	}
	if !hasExternalMCPCap {
		t.Fatalf("manifest must declare %q capability", pluginapi.CapMCPExternalManage)
	}
	if !slices.Contains(m.Inject, pluginapi.MCPServiceName) {
		t.Fatalf("manifest must declare inject %q to call plume.mcp/sync, got inject=%v", pluginapi.MCPServiceName, m.Inject)
	}
}

func TestPluginMCPNonAuthPermissionDeniedShownAsError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(MCPConfigPath(dir), []byte(`{"mcpServers":{"s1":{"command":"echo"}}}`), 0o600); err != nil {
		t.Fatalf("write mcp.json: %v", err)
	}

	p, err := New(Options{
		DataDir:     dir,
		HomeDir:     dir,
		DisablePoll: true,
		Logf:        func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_ = plugintest.New(t, p.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithServiceHandler(pluginapi.MCPServiceName, func(_ context.Context, _ pluginapi.ServiceCallRequest) (pluginapi.ServiceCallResponse, error) {
			return pluginapi.ServiceCallResponse{}, pluginapi.NewError(
				pluginapi.CodePermissionDenied,
				`plugin "com.plumeai.magpie" did not declare inject dependency on service "plume.mcp"`,
			)
		}),
	)

	waitUntil(t, 2*time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.lastMCPReady
	}, "initial mcp sync finished")

	p.mu.Lock()
	status := p.lastMCPStatus
	errText := p.lastMCPErr
	p.mu.Unlock()
	if status != mcpSyncError {
		t.Fatalf("non-authorization permission_denied must map to mcpSyncError, got status=%v", status)
	}
	if !strings.Contains(errText, "inject") {
		t.Fatalf("expected original error message preserved, got %q", errText)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, label string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", label)
}
