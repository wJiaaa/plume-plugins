package symbols

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	connReady := make(chan struct{})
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
			<-connReady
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
	close(connReady)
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

	// 5b. session.archived(archived=false，且 cwd 已剥离) 必须保留温热 LSP 服务，绝不误杀。
	unarchPayload, _ := json.Marshal(pluginapi.SessionArchivedPayload{Archived: false, CWD: ""})
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionArchived,
		EventID:   "ev-unarch-1",
		SessionID: "sess-lsp",
		Payload:   unarchPayload,
	}); err != nil {
		t.Fatalf("EmitHook session.archived(false) failed: %v", err)
	}
	if err := h.Ping(context.Background()); err != nil {
		t.Fatalf("Ping barrier after unarchive failed: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if active := svc.LSP().ActiveServers(); len(active) == 0 {
		t.Fatalf("session.archived(false) must keep warm LSP server alive")
	}

	// 6. session.archived(archived=true) 解绑并关闭活跃 LSP 服务。
	archPayload, _ := json.Marshal(pluginapi.SessionArchivedPayload{Archived: true})
	if err := h.EmitHook(pluginapi.HookEvent{
		Name:      pluginapi.EventSessionArchived,
		EventID:   "ev-arch-1",
		SessionID: "sess-lsp",
		Payload:   archPayload,
	}); err != nil {
		t.Fatalf("EmitHook session.archived(true) failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(svc.LSP().ActiveServers()) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if active := svc.LSP().ActiveServers(); len(active) != 0 {
		t.Fatalf("expected LSP servers cleaned after session.archived(true), got %+v", active)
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

func TestServiceOnShutdownClosesActiveLSPBeforeOK(t *testing.T) {
	ws := t.TempDir()
	goPath := filepath.Join(ws, "sample.go")
	if err := os.WriteFile(goPath, []byte("package sample\nfunc oldName() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stoppedCount atomic.Int32
	var stoppedMu sync.Mutex
	var stoppedReasons []string

	svc, err := NewService(ServiceOptions{
		DataDir: t.TempDir(),
		LSPOptions: lsp.Options{
			ServerOverrides: mockServiceLSPOverride(t),
			StartupTimeout:  5 * time.Second,
			OnServerStopped: func(_ string, _ lsp.Language, reason string) {
				stoppedMu.Lock()
				stoppedReasons = append(stoppedReasons, reason)
				stoppedMu.Unlock()
				stoppedCount.Add(1)
			},
		},
	})
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	defer svc.Close()

	hostToPlugR, hostToPlugW := io.Pipe()
	plugToHostR, plugToHostW := io.Pipe()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- svc.Server().RunStream(context.Background(), hostToPlugR, plugToHostW)
		_ = plugToHostW.Close()
	}()
	defer func() {
		_ = hostToPlugW.Close()
		_ = hostToPlugR.Close()
		_ = plugToHostR.Close()
	}()

	br := bufio.NewReader(plugToHostR)
	writeReq := func(id string, op pluginapi.Op, timeoutMs int, body any) {
		t.Helper()
		raw, merr := json.Marshal(body)
		if merr != nil {
			t.Fatalf("marshal %s body: %v", op, merr)
		}
		if werr := pluginapi.WriteFrame(hostToPlugW, pluginapi.Envelope{
			V:         pluginapi.ProtocolVersion,
			Kind:      pluginapi.KindRequest,
			ID:        id,
			Op:        op,
			TimeoutMs: timeoutMs,
			Body:      raw,
		}); werr != nil {
			t.Fatalf("write frame %s: %v", id, werr)
		}
	}

	// 1. Hello handshake negotiates v2.13.
	writeReq("h:1", pluginapi.OpHello, 2000, pluginapi.HelloRequest{
		PluginID:       PluginID,
		PluginVersion:  DefaultVersion,
		ManifestSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		API:            pluginapi.HostAPIRange,
		Nonce:          "0123456789abcdef0123456789abcdef",
	})
	helloFrame, err := pluginapi.ReadFrame(br)
	if err != nil || helloFrame.OK == nil || !*helloFrame.OK {
		t.Fatalf("hello failed: frame=%+v err=%v", helloFrame, err)
	}
	hr, err := pluginapi.DecodeHelloResponse(helloFrame.Body)
	if err != nil || hr.Selected.Major != 2 || hr.Selected.Minor != 13 {
		t.Fatalf("expected v2.13 negotiated, got %+v err=%v", hr, err)
	}

	// 2. Invoke lsp read tool to start a live language server child process.
	writeReq("h:2", pluginapi.OpToolCall, 5000, pluginapi.ToolCall{
		CallID:    "call-lsp-shutdown",
		Tool:      lsp.ReadToolName,
		SessionID: "sess-shutdown",
		CWD:       ws,
		Input:     json.RawMessage(`{"operation":"definition","path":"sample.go","symbol":"oldName"}`),
	})
	toolFrame, err := pluginapi.ReadFrame(br)
	if err != nil || toolFrame.ID != "h:2" || toolFrame.OK == nil || !*toolFrame.OK {
		t.Fatalf("lsp tool call failed: frame=%+v err=%v", toolFrame, err)
	}
	active := svc.LSP().ActiveServers()
	if len(active) != 1 || active[0].PID <= 0 {
		t.Fatalf("expected 1 active LSP server before shutdown, got %+v", active)
	}

	// 3. Send OpShutdown and assert OnShutdown closes active LSP servers before replying OK with zero outbound RPCs.
	writeReq("h:3", pluginapi.OpShutdown, 2000, map[string]any{})
	gotShutdownOK := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f, rerr := pluginapi.ReadFrame(br)
		if rerr != nil {
			t.Fatalf("read frame waiting for shutdown OK: %v", rerr)
		}
		if f.Kind == pluginapi.KindRequest {
			t.Fatalf("OnShutdown must not emit outbound host RPC, got %+v", f)
		}
		if f.ID == "h:3" {
			if f.OK == nil || !*f.OK {
				t.Fatalf("shutdown reply not ok: %+v", f)
			}
			if got := stoppedCount.Load(); got != 1 {
				t.Fatalf("expected active LSP closed before shutdown OK, stoppedCount=%d", got)
			}
			if rem := svc.LSP().ActiveServers(); len(rem) != 0 {
				t.Fatalf("expected 0 active LSP servers when shutdown OK arrived, got %+v", rem)
			}
			stoppedMu.Lock()
			reasons := append([]string(nil), stoppedReasons...)
			stoppedMu.Unlock()
			if len(reasons) != 1 || reasons[0] != "manager_closed" {
				t.Fatalf("expected stop reason manager_closed, got %v", reasons)
			}
			gotShutdownOK = true
			break
		}
	}
	if !gotShutdownOK {
		t.Fatal("did not receive OpShutdown OK frame")
	}

	select {
	case serr := <-serveDone:
		if serr != nil {
			t.Fatalf("RunStream returned error after OpShutdown: %v", serr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunStream did not exit after OpShutdown")
	}

	// 4. Subsequent Service.Close() after OnShutdown must remain idempotent.
	svc.Close()
}
