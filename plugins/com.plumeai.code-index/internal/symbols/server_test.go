package symbols

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestServiceSymbolToolAndUIRPCFlow(t *testing.T) {
	wsA := seedSampleWorkspace(t)
	wsB := t.TempDir()
	dataDir := t.TempDir()

	svc, err := NewService(ServiceOptions{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer svc.Close()

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(wsA),
		plugintest.WithSessionID("sess-1"),
		plugintest.WithCapabilityHandler(pluginapi.CapProjectsList, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action != "list" && req.Action != "" {
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported projects.list action")
			}
			raw, _ := json.Marshal(pluginapi.ProjectsListResponse{
				Projects: []pluginapi.ProjectInfo{
					{ID: "p-a", Name: "Alpha", Path: wsA},
					{ID: "p-b", Name: "Beta", Path: wsB},
				},
				Total: 2,
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			switch req.Action {
			case "active":
				raw, _ := json.Marshal(pluginapi.ActiveSessionContext{
					SessionID: "sess-1",
					ProjectID: "p-a",
					CWD:       wsA,
				})
				return pluginapi.CapabilityResult{Data: raw}, nil
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported sessions.read action")
			}
		}),
	)

	// 1. Agent symbol tool call with alias parameter (`name` -> `query`).
	out, err := h.CallTool(ToolName, map[string]any{
		"name": "RefreshAccessToken",
		"lang": "go",
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if out.Result.IsError {
		t.Fatalf("unexpected tool error: %s", out.Result.Content)
	}
	if !strings.Contains(out.Result.Content, "internal/auth/token.go:3") ||
		!strings.Contains(out.Result.Content, "TokenStore.RefreshAccessToken") ||
		!strings.Contains(out.Result.Content, "func (s *TokenStore) RefreshAccessToken() error { return nil }") {
		t.Fatalf("unexpected tool output (expected hydrated signature): %s", out.Result.Content)
	}

	// 2. Real tsxhost lifecycle: MountUI must succeed before ui.rpc calls.
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "settings:code-index",
		SlotID:    SettingsSlotID,
		Kind:      pluginapi.UISlotSettings,
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("MountUI failed: %v", err)
	}
	t.Cleanup(func() {
		if err := h.UnmountUI(pluginapi.UIUnmountBody{
			SurfaceID: "settings:code-index",
			MountSeq:  1,
		}); err != nil {
			t.Errorf("UnmountUI failed: %v", err)
		}
	})

	// UI bootstrap returns projects, active workspace, and warm cached stats from tool call above.
	bootResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "settings:code-index",
		Method:    rpcMethodBootstrap,
		SessionID: "sess-1",
		Args:      json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("bootstrap RPC failed: %v", err)
	}
	var boot bootstrapResponse
	if err := json.Unmarshal(bootResp.Result, &boot); err != nil {
		t.Fatalf("decode bootstrap: %v", err)
	}
	if len(boot.Projects) != 2 || boot.WorkspaceRoot != wsA || boot.WorkspaceName != "Alpha" {
		t.Fatalf("unexpected bootstrap workspace: %+v", boot)
	}
	if boot.Stats == nil || !boot.Stats.CacheHit || boot.Stats.SymbolCount < 3 {
		t.Fatalf("expected cached stats in bootstrap, got %+v", boot.Stats)
	}

	// 3. Interactive search rejects 1-char query gracefully without RPC failure.
	shortArgs, _ := json.Marshal(map[string]any{"workspaceRoot": wsA, "query": "r"})
	shortResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "settings:code-index",
		Method:    rpcMethodSearch,
		Args:      shortArgs,
	})
	if err != nil {
		t.Fatalf("short search RPC failed: %v", err)
	}
	var shortOut struct {
		TooShort bool   `json:"tooShort"`
		Message  string `json:"message"`
	}
	if err := json.Unmarshal(shortResp.Result, &shortOut); err != nil || !shortOut.TooShort || shortOut.Message == "" {
		t.Fatalf("expected tooShort response, got %s", string(shortResp.Result))
	}

	// 4. Interactive search finds hits and symbols.openFile dispatches openPanel file_preview with line & gestureToken.
	searchArgs, _ := json.Marshal(map[string]any{"workspaceRoot": wsA, "query": "renderWorkspace"})
	searchResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "settings:code-index",
		Method:    rpcMethodSearch,
		Args:      searchArgs,
	})
	if err != nil {
		t.Fatalf("search RPC failed: %v", err)
	}
	var searchOut SearchResult
	if err := json.Unmarshal(searchResp.Result, &searchOut); err != nil || len(searchOut.Hits) == 0 {
		t.Fatalf("expected hits in search response, err=%v raw=%s", err, string(searchResp.Result))
	}
	if searchOut.Hits[0].Symbol.Signature != "" {
		t.Fatalf("interactive settings search must not hydrate/store full signatures, got %q", searchOut.Hits[0].Symbol.Signature)
	}

	openArgs, _ := json.Marshal(map[string]any{
		"workspaceRoot": wsA,
		"file":          "web/app.ts",
		"line":          1,
		"gestureToken":  "tok-123",
	})
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "settings:code-index",
		Method:    rpcMethodOpenFile,
		SessionID: "sess-1",
		Args:      openArgs,
	}); err != nil {
		t.Fatalf("openFile RPC failed: %v", err)
	}
	acts := h.HostActions()
	if len(acts) != 1 {
		t.Fatalf("expected 1 host action, got %d", len(acts))
	}
	act := acts[0]
	wantRoot, err := filepath.EvalSymlinks(wsA)
	if err != nil {
		wantRoot = wsA
	}
	wantPath := filepath.Join(wantRoot, "web", "app.ts")
	if act.Kind != uischema.HostActionOpenPanel || act.Target != "file_preview" || act.GestureToken != "tok-123" {
		t.Fatalf("unexpected host action: %+v", act)
	}
	if gotPath, _ := act.Payload["path"].(string); gotPath != wantPath {
		t.Fatalf("unexpected preview path: got=%q want=%q", gotPath, wantPath)
	}
	if gotLine, _ := act.Payload["line"].(float64); int(gotLine) != 1 {
		t.Fatalf("unexpected preview line: %#v", act.Payload["line"])
	}

	// 5. Path traversal attempt in symbols.openFile must be rejected.
	badOpenArgs, _ := json.Marshal(map[string]any{
		"workspaceRoot": wsA,
		"file":          "../secret.txt",
		"line":          1,
		"gestureToken":  "tok-bad",
	})
	if _, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "settings:code-index",
		Method:    rpcMethodOpenFile,
		Args:      badOpenArgs,
	}); err == nil {
		t.Fatal("path traversal in symbols.openFile must be rejected")
	}
}

func TestBootstrapListsAllProjectsWithoutActiveSessionWorkspace(t *testing.T) {
	wsA := seedSampleWorkspace(t)
	wsB := t.TempDir()

	svc, err := NewService(ServiceOptions{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer svc.Close()

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapProjectsList, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action != "list" && req.Action != "" {
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported projects.list action")
			}
			raw, _ := json.Marshal(pluginapi.ProjectsListResponse{
				Projects: []pluginapi.ProjectInfo{
					{ID: "p-a", Name: "Alpha", Path: wsA},
					{ID: "p-b", Name: "Beta", Path: wsB},
				},
				Total: 2,
			})
			return pluginapi.CapabilityResult{Data: raw}, nil
		}),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			switch req.Action {
			case "active":
				raw, _ := json.Marshal(pluginapi.ActiveSessionContext{})
				return pluginapi.CapabilityResult{Data: raw}, nil
			default:
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported sessions.read action")
			}
		}),
	)

	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "settings:code-index",
		SlotID:    SettingsSlotID,
		Kind:      pluginapi.UISlotSettings,
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("MountUI failed: %v", err)
	}

	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "settings:code-index",
		Method:    rpcMethodBootstrap,
		Args:      json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("bootstrap RPC failed: %v", err)
	}
	var boot bootstrapResponse
	if err := json.Unmarshal(resp.Result, &boot); err != nil {
		t.Fatalf("decode bootstrap: %v", err)
	}
	if len(boot.Projects) != 2 || boot.WorkspaceRoot != wsA || boot.WorkspaceName != "Alpha" {
		t.Fatalf("expected all projects returned and fallback to projects[0], got %+v", boot)
	}
}
