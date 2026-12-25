package lsp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.code-index/internal/lsp/transport"
)

func TestMockLSPHelperProcess(t *testing.T) {
	if os.Getenv("PLUME_PLUGIN_MOCK_LSP") != "1" {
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
			var diags []Diagnostic
			if strings.Contains(body, "BROKEN_MANY") {
				for i := 0; i < 12; i++ {
					diags = append(diags, Diagnostic{
						Range:    Range{Start: Position{Line: 1, Character: i}, End: Position{Line: 1, Character: i + 1}},
						Severity: SeverityError,
						Source:   "mockgo",
						Message:  "undefined symbol",
					})
				}
				diags = append(diags, Diagnostic{
					Range:    Range{Start: Position{Line: 0, Character: 0}, End: Position{Line: 0, Character: 1}},
					Severity: SeverityWarning,
					Source:   "mockgo",
					Message:  "mock warning",
				})
			} else if strings.Contains(body, "BROKEN") {
				diags = append(diags, Diagnostic{
					Range:    Range{Start: Position{Line: 1, Character: 8}, End: Position{Line: 1, Character: 14}},
					Severity: SeverityError,
					Source:   "mockgo",
					Message:  "undefined identifier BROKEN",
				})
			}
			<-connReady
			_ = conn.Notify("textDocument/publishDiagnostics", PublishDiagnosticsParams{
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
			var p TextDocumentPositionParams
			_ = json.Unmarshal(params, &p)
			return []Location{{URI: p.TextDocument.URI, Range: Range{Start: Position{Line: 1, Character: 5}, End: Position{Line: 1, Character: 12}}}}, nil
		case "textDocument/hover":
			return Hover{Contents: json.RawMessage(`{"kind":"markdown","value":"func oldName()"}`)}, nil
		case "textDocument/rename":
			var p RenameParams
			_ = json.Unmarshal(params, &p)
			return WorkspaceEdit{
				Changes: map[string][]TextEdit{
					p.TextDocument.URI: {{
						Range:   Range{Start: Position{Line: 1, Character: 5}, End: Position{Line: 1, Character: 12}},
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

func mockGoOverride(t *testing.T) map[Language]ServerSpec {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return map[Language]ServerSpec{
		LangGo: {
			Language: LangGo,
			Name:     "mock-gopls",
			Command:  exe,
			Args:     []string{"-test.run=^TestMockLSPHelperProcess$"},
			Env:      append(os.Environ(), "PLUME_PLUGIN_MOCK_LSP=1"),
		},
	}
}

func TestManagerReadOpsPostWriteDiagnosticsAndSessionDetach(t *testing.T) {
	ws := t.TempDir()
	goFile := filepath.Join(ws, "sample.go")
	if err := os.WriteFile(goFile, []byte("package sample\nfunc oldName() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(Options{
		ServerOverrides:  mockGoOverride(t),
		StartupTimeout:   5 * time.Second,
		PostWriteTimeout: 2 * time.Second,
	})
	defer func() { _ = mgr.CloseAll(context.Background()) }()

	mgr.AttachSession("sess-1", ws)

	// 1. Read-only definition & hover succeed.
	defRes := mgr.ExecuteReadTool(context.Background(), ToolRequest{
		Operation: OpDefinition,
		Path:      "sample.go",
		Symbol:    "oldName",
	}, ExecuteOptions{WorkspaceRoot: ws})
	if defRes.IsError || !strings.Contains(defRes.Output, "sample.go:2:6") {
		t.Fatalf("unexpected definition result: %+v", defRes)
	}

	hoverRes := mgr.ExecuteReadTool(context.Background(), ToolRequest{
		Operation: OpHover,
		Path:      "sample.go",
		Symbol:    "oldName",
	}, ExecuteOptions{WorkspaceRoot: ws})
	if hoverRes.IsError || !strings.Contains(hoverRes.Output, "func oldName()") {
		t.Fatalf("unexpected hover result: %+v", hoverRes)
	}

	// 2. lsp read tool rejects rename explicitly.
	badRename := mgr.ExecuteReadTool(context.Background(), ToolRequest{
		Operation: OpRename,
		Path:      "sample.go",
		Symbol:    "oldName",
		NewName:   "newName",
	}, ExecuteOptions{WorkspaceRoot: ws})
	if !badRename.IsError || !strings.Contains(badRename.Output, "lsp_rename") {
		t.Fatalf("expected read tool to reject rename, got %+v", badRename)
	}

	// 3. Post-write diagnostics filters warnings and caps errors to 10.
	broken := filepath.Join(ws, "broken.go")
	if err := os.WriteFile(broken, []byte("package sample\nvar _ = BROKEN_MANY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diagRes, err := mgr.CollectPostWriteDiagnostics(context.Background(), ws, "broken.go", "")
	if err != nil {
		t.Fatalf("CollectPostWriteDiagnostics: %v", err)
	}
	if !strings.Contains(diagRes.Formatted, "共 12 条错误") || !strings.Contains(diagRes.Formatted, "另有 2 条未展示") {
		t.Fatalf("unexpected post-write diagnostics: %+v", diagRes)
	}
	if strings.Contains(diagRes.Formatted, "mock warning") {
		t.Fatalf("warnings must be filtered out: %s", diagRes.Formatted)
	}

	// 3b. English locale outputs English diagnostics & tool summary.
	diagEn, err := mgr.CollectPostWriteDiagnostics(context.Background(), ws, "broken.go", "en-US")
	if err != nil {
		t.Fatalf("CollectPostWriteDiagnostics en-US: %v", err)
	}
	if !strings.Contains(diagEn.Formatted, "12 errors") || !strings.Contains(diagEn.Formatted, "2 more omitted") {
		t.Fatalf("expected English post-write diagnostics, got: %+v", diagEn)
	}
	defEn := mgr.ExecuteReadTool(context.Background(), ToolRequest{
		Operation: OpDefinition,
		Path:      "sample.go",
		Symbol:    "oldName",
	}, ExecuteOptions{WorkspaceRoot: ws, Locale: "en-US"})
	if defEn.IsError || !strings.Contains(defEn.Output, "Found 1 definition") || defEn.Summary != "LSP oldName" {
		t.Fatalf("expected English definition output, got: %+v", defEn)
	}

	// 4. Probe reports active PID and DetachSession releases server.
	statuses := mgr.ProbeServers(ws)
	foundRunning := false
	for _, st := range statuses {
		if st.Language == LangGo && st.Found && st.RunningPID > 0 {
			foundRunning = true
		}
	}
	if !foundRunning {
		t.Fatalf("expected active Go server PID in ProbeServers, got %+v", statuses)
	}

	mgr.DetachSession("sess-1")
	if active := mgr.ActiveServers(); len(active) != 0 {
		t.Fatalf("expected all servers stopped after last session detached, got %+v", active)
	}
}

func TestSecurityBoundaryRejectsEscapeAndSecrets(t *testing.T) {
	ws := t.TempDir()
	outside := filepath.Join(t.TempDir(), "leak.go")
	if err := os.WriteFile(outside, []byte("package x\nfunc Secret() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(ws, ".env")
	if err := os.WriteFile(envFile, []byte("API_KEY=sk-12345678901234567890\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := readWorkspaceSourceFile(ws, outside, copyForLocale("")); err == nil {
		t.Fatal("expected outside workspace file rejected")
	}
	if _, _, err := readWorkspaceSourceFile(ws, ".env", copyForLocale("")); err == nil {
		t.Fatal("expected secret .env file rejected")
	}
}
