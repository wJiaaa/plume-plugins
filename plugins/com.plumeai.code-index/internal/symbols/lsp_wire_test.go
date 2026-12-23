package symbols

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.code-index/internal/lsp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.code-index/internal/lsp/transport"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestMockServiceLSPHelper(t *testing.T) {
	if os.Getenv("PLUME_SYMBOL_INDEX_MOCK_LSP") != "1" {
		return
	}
	var conn *transport.Conn
	conn = transport.NewConn(os.Stdin, os.Stdout, func(method string, params json.RawMessage) {
		if method == "textDocument/didOpen" || method == "textDocument/didChange" || method == "textDocument/didSave" {
			var p struct {
				TextDocument struct {
					URI  string `json:"uri"`
					Text string `json:"text"`
				} `json:"textDocument"`
				Text string `json:"text"`
			}
			_ = json.Unmarshal(params, &p)
			body := p.Text
			if body == "" {
				body = p.TextDocument.Text
			}
			var diags []lsp.Diagnostic
			if strings.Contains(body, "BROKEN") {
				diags = append(diags, lsp.Diagnostic{
					Range:    lsp.Range{Start: lsp.Position{Line: 1, Character: 8}, End: lsp.Position{Line: 1, Character: 14}},
					Severity: lsp.SeverityError,
					Source:   "mockgo",
					Message:  "undefined identifier BROKEN",
				})
			}
			_ = conn.Notify("textDocument/publishDiagnostics", lsp.PublishDiagnosticsParams{
				URI:         p.TextDocument.URI,
				Diagnostics: diags,
			})
		}
	}, func(method string, params json.RawMessage) (any, *transport.RPCError) {
		switch method {
		case "initialize":
			return map[string]any{"capabilities": map[string]any{}}, nil
		case "shutdown":
			return nil, nil
		case "textDocument/definition":
			var p lsp.TextDocumentPositionParams
			_ = json.Unmarshal(params, &p)
			return []lsp.Location{{URI: p.TextDocument.URI, Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 12}}}}, nil
		case "textDocument/rename":
			var p lsp.RenameParams
			_ = json.Unmarshal(params, &p)
			return lsp.WorkspaceEdit{
				Changes: map[string][]lsp.TextEdit{
					p.TextDocument.URI: {{
						Range:   lsp.Range{Start: lsp.Position{Line: 1, Character: 5}, End: lsp.Position{Line: 1, Character: 12}},
						NewText: p.NewName,
					}},
				},
			}, nil
		default:
			return nil, nil
		}
	})
	<-conn.Done()
	os.Exit(0)
}

func mockServiceLSPOverride(t *testing.T) map[lsp.Language]lsp.ServerSpec {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return map[lsp.Language]lsp.ServerSpec{
		lsp.LangGo: {
			Language: lsp.LangGo,
			Name:     "mock-gopls",
			Command:  exe,
			Args:     []string{"-test.run=^TestMockServiceLSPHelper$"},
			Env:      append(os.Environ(), "PLUME_SYMBOL_INDEX_MOCK_LSP=1"),
		},
	}
}

func TestServiceLSPToolsRenameCommitInterceptorAndProbeRPC(t *testing.T) {
	ws := t.TempDir()
	goPath := filepath.Join(ws, "sample.go")
	origBody := "package sample\nfunc oldName() {}\n"
	if err := os.WriteFile(goPath, []byte(origBody), 0o600); err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(ServiceOptions{
		DataDir: t.TempDir(),
		LSPOptions: lsp.Options{
			ServerOverrides:  mockServiceLSPOverride(t),
			StartupTimeout:   5 * time.Second,
			PostWriteTimeout: 2 * time.Second,
		},
	})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer svc.Close()

	canonGoPath, err := filepath.EvalSymlinks(goPath)
	if err != nil {
		canonGoPath = goPath
	}

	h := plugintest.New(t, svc.Server(),
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(ws),
		plugintest.WithSessionID("sess-lsp"),
	)
	h.SetWorkspaceFile(canonGoPath, origBody)

	// 1. Read-only lsp tool definition query.
	defOut, err := h.CallTool(lsp.ReadToolName, map[string]any{
		"operation": "definition",
		"path":      "sample.go",
		"symbol":    "oldName",
	})
	if err != nil || defOut.Result.IsError || !strings.Contains(defOut.Result.Content, "sample.go:2:6") {
		t.Fatalf("unexpected lsp definition output: err=%v res=%+v", err, defOut.Result)
	}

	// 2. lsp_rename preview mode does not modify workspace.
	prevOut, err := h.CallTool(lsp.RenameToolName, map[string]any{
		"path":     "sample.go",
		"symbol":   "oldName",
		"new_name": "newName",
	})
	if err != nil || prevOut.Result.IsError || !strings.Contains(prevOut.Result.Content, "重命名预览") {
		t.Fatalf("unexpected lsp_rename preview: err=%v res=%+v", err, prevOut.Result)
	}

	// 3. lsp_rename apply=true commits via host CAS FileReadLock + FileCommit.
	applyOut, err := h.CallTool(lsp.RenameToolName, map[string]any{
		"path":     "sample.go",
		"symbol":   "oldName",
		"new_name": "newName",
		"apply":    true,
	})
	if err != nil || applyOut.Result.IsError || !strings.Contains(applyOut.Result.Content, "完成重命名") {
		t.Fatalf("unexpected lsp_rename apply: err=%v res=%+v", err, applyOut.Result)
	}
	if got, _, ok := h.WorkspaceFile(canonGoPath); !ok || !strings.Contains(got, "func newName() {}") {
		t.Fatalf("expected host workspace file updated via FileCommit, ok=%v got=%q", ok, got)
	}

	// 4. tool.execute(after) appends Error diagnostics on successful write and ignores failed write.
	brokenPath := filepath.Join(ws, "broken.go")
	if err := os.WriteFile(brokenPath, []byte("package sample\nvar _ = BROKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	afterPayload, _ := json.Marshal(map[string]any{
		"tool":   "write",
		"cwd":    ws,
		"input":  map[string]any{"path": "broken.go"},
		"output": map[string]any{"isError": false},
	})
	icResp, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptToolExecute,
		Phase:     pluginapi.PhaseAfter,
		SessionID: "sess-lsp",
		Payload:   afterPayload,
	})
	if err != nil {
		t.Fatalf("CallIntercept failed: %v", err)
	}
	var patch struct {
		AppendContent string `json:"appendContent"`
	}
	if err := json.Unmarshal(icResp.Patch, &patch); err != nil || !strings.Contains(patch.AppendContent, "undefined identifier BROKEN") {
		t.Fatalf("expected post-write diagnostics patch, got raw=%s err=%v", string(icResp.Patch), err)
	}

	failedPayload, _ := json.Marshal(map[string]any{
		"tool":   "write",
		"cwd":    ws,
		"input":  map[string]any{"path": "broken.go"},
		"output": map[string]any{"isError": true},
	})
	icFailResp, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptToolExecute,
		Phase:     pluginapi.PhaseAfter,
		SessionID: "sess-lsp",
		Payload:   failedPayload,
	})
	if err != nil || len(icFailResp.Patch) > 0 {
		t.Fatalf("failed write must not append diagnostics, got err=%v patch=%s", err, string(icFailResp.Patch))
	}

	// 5. lsp.probe UI RPC returns 5 languages including active mock-gopls PID.
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "settings:code-index",
		SlotID:    SettingsSlotID,
		Kind:      pluginapi.UISlotSettings,
		MountSeq:  1,
	}); err != nil {
		t.Fatalf("MountUI failed: %v", err)
	}
	probeArgs, _ := json.Marshal(map[string]any{"workspaceRoot": ws})
	probeResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{
		SurfaceID: "settings:code-index",
		Method:    rpcMethodLSPProbe,
		Args:      probeArgs,
	})
	if err != nil {
		t.Fatalf("lsp.probe RPC failed: %v", err)
	}
	var probed lspProbeResponse
	if err := json.Unmarshal(probeResp.Result, &probed); err != nil || len(probed.Servers) != 5 {
		t.Fatalf("expected 5 language probe entries, err=%v got=%+v", err, probed)
	}
	goActive := false
	for _, st := range probed.Servers {
		if st.Language == lsp.LangGo && st.Found && st.RunningPID > 0 {
			goActive = true
		}
	}
	if !goActive {
		t.Fatalf("expected active Go server PID in lsp.probe, got %+v", probed.Servers)
	}

	// 6. session.deleted hook detaches and shuts down active LSP servers.
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionDeleted,
		EventID:   "ev-del-1",
		SessionID: "sess-lsp",
	}); err != nil {
		t.Fatalf("EmitHook session.deleted failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(svc.LSP().ActiveServers()) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if active := svc.LSP().ActiveServers(); len(active) != 0 {
		t.Fatalf("expected LSP servers cleaned after session.deleted, got %+v", active)
	}
}

func TestServiceLSPRenameRejectsMissingServer(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "app.go"), []byte("package app\nfunc oldName() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(ServiceOptions{
		DataDir: t.TempDir(),
		LSPOptions: lsp.Options{
			LookPath: func(string, lsp.Language, lsp.ServerCandidate, []string) (string, bool) { return "", false },
		},
	})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer svc.Close()

	h := plugintest.New(t, svc.Server(), plugintest.WithAllCapabilities(), plugintest.WithCWD(ws))
	res, err := h.CallTool(lsp.RenameToolName, map[string]any{
		"path":     "app.go",
		"symbol":   "oldName",
		"new_name": "renamed",
		"apply":    true,
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if !res.Result.IsError || !strings.Contains(res.Result.Content, "拒绝执行 rename") {
		t.Fatalf("expected rename hard-rejected when server missing, got %+v", res.Result)
	}
}
