package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func TestBuildBridgeApproveRequestMappingAndFailClosedPaths(t *testing.T) {
	ws := t.TempDir()

	// 1. read / write / bash / MCP 工具结构化映射，统一携带 EnforcementUnsandboxed，不做服务名免审。
	readReq := BuildBridgeApproveRequest(bridge.ApprovalRequest{
		ToolName:   "read",
		ToolCallID: "tc-read",
		Input:      map[string]any{"path": "main.go"},
	}, ws)
	if readReq.Op != pluginapi.ApproveOpRead || readReq.Enforcement != pluginapi.EnforcementUnsandboxed ||
		!reflect.DeepEqual(readReq.Paths, []string{"main.go"}) || readReq.CWD != ws || readReq.ToolName != "read" {
		t.Fatalf("unexpected read approve request: %+v", readReq)
	}
	if readReq.PathsComplete != nil {
		t.Fatalf("valid path list should leave PathsComplete default(nil), got %v", *readReq.PathsComplete)
	}

	writeReq := BuildBridgeApproveRequest(bridge.ApprovalRequest{
		ToolName:   "edit",
		ToolCallID: "tc-edit",
		Input:      map[string]any{"file_path": "/etc/hosts"},
	}, ws)
	if writeReq.Op != pluginapi.ApproveOpWrite || writeReq.Enforcement != pluginapi.EnforcementUnsandboxed ||
		!reflect.DeepEqual(writeReq.Paths, []string{"/etc/hosts"}) {
		t.Fatalf("unexpected write approve request: %+v", writeReq)
	}

	rawCmd := "echo hi\r  "
	bashReq := BuildBridgeApproveRequest(bridge.ApprovalRequest{
		ToolName:   "bash",
		ToolCallID: "tc-bash",
		Input:      map[string]any{"command": rawCmd},
	}, ws)
	if bashReq.Op != pluginapi.ApproveOpBash || bashReq.Enforcement != pluginapi.EnforcementUnsandboxed || bashReq.Command != rawCmd {
		t.Fatalf("bash approve request must preserve verbatim command %q, got %+v", rawCmd, bashReq)
	}

	// 长多字节中文命令的展示摘要必须按 UTF-8 rune 安全截断且绝不改动原文 Command。
	longCN := "echo " + strings.Repeat("中文命令参数", 30) + "\r "
	longBashReq := BuildBridgeApproveRequest(bridge.ApprovalRequest{
		ToolName:   "bash",
		ToolCallID: "tc-bash-cn",
		Input:      map[string]any{"command": longCN},
	}, ws)
	if longBashReq.Command != longCN {
		t.Fatalf("long multi-byte command must remain verbatim, got len=%d want %d", len(longBashReq.Command), len(longCN))
	}
	if !utf8.ValidString(longBashReq.Title) || !strings.HasSuffix(longBashReq.Title, "...") {
		t.Fatalf("long multi-byte title must be valid UTF-8 truncated with ellipsis, got %q", longBashReq.Title)
	}

	for _, tool := range []string{"mcp__plume__task", "mcp__plume_direct__stop_subagent", "mcp__github__create_issue", "custom_ext_tool"} {
		mcpReq := BuildBridgeApproveRequest(bridge.ApprovalRequest{
			ToolName:   tool,
			ToolCallID: "tc-" + tool,
			Input:      map[string]any{"prompt": "scan"},
		}, ws)
		if mcpReq.Op != pluginapi.ApproveOpConfirm || mcpReq.Enforcement != pluginapi.EnforcementUnsandboxed || mcpReq.ToolName != tool {
			t.Fatalf("tool %q must map to ApproveOpConfirm with no local exemption, got %+v", tool, mcpReq)
		}
	}

	// 2. 非字符串或含 NUL 字节路径必须标记 PathsComplete=false（fail-closed）。
	for _, badInput := range []map[string]any{
		{"path": []string{"a.txt"}},
		{"filePath": "bad\x00path.txt"},
	} {
		req := BuildBridgeApproveRequest(bridge.ApprovalRequest{
			ToolName: "write",
			Input:    badInput,
		}, ws)
		if req.PathsComplete == nil || *req.PathsComplete {
			t.Fatalf("malformed path input %+v must set PathsComplete=false, got %+v", badInput, req.PathsComplete)
		}
	}
}

func TestGenericHumanInputExpiredReturnsCancelled(t *testing.T) {
	run := &fakeTurnRun{
		stores:         map[string]*memKV{},
		askHumanResult: &pluginsdk.AskHumanResult{Outcome: pluginsdk.AskHumanOutcomeExpired},
	}
	router := NewExtensionUIRouter(ExtensionUIRouterOptions{
		Run: run,
		CWD: t.TempDir(),
	})
	resp := router.handleDialog(context.Background(), protocol.ExtensionUIRequest{
		ID:     "ask-exp",
		Method: protocol.UIMethodInput,
		Title:  "Enter value",
	})
	if !resp.Cancelled {
		t.Fatalf("expired AskHuman result must reply cancelled=true, got %+v", resp)
	}
}

func TestBridgeApprovalRespectsHostDecisionKinds(t *testing.T) {
	cases := []struct {
		name        string
		decision    pluginapi.ApproveDecisionKind
		err         error
		wantConfirm *bool
		wantCancel  bool
	}{
		{"auto_allowed", pluginapi.ApproveDecisionAutoAllowed, nil, pluginapi.BoolPtr(true), false},
		{"allow_once", pluginapi.ApproveDecisionAllowOnce, nil, pluginapi.BoolPtr(true), false},
		{"always_allow", pluginapi.ApproveDecisionAlwaysAllow, nil, pluginapi.BoolPtr(true), false},
		{"denied", pluginapi.ApproveDecisionDenied, nil, pluginapi.BoolPtr(false), false},
		{"policy_deny", pluginapi.ApproveDecisionPolicyDeny, nil, pluginapi.BoolPtr(false), false},
		{"host_error", "", errors.New("rpc timeout"), nil, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := &fakeTurnRun{
				stores:          map[string]*memKV{},
				approveDecision: tc.decision,
				approveErr:      tc.err,
			}
			router := NewExtensionUIRouter(ExtensionUIRouterOptions{
				Run: run,
				CWD: t.TempDir(),
			})
			meta, _ := json.Marshal(bridge.ApprovalRequest{
				ToolName:   "edit",
				ToolCallID: "tc-1",
				Input:      map[string]any{"path": "a.go"},
			})
			resp := router.handleDialog(context.Background(), protocol.ExtensionUIRequest{
				ID:     "req-1",
				Method: protocol.UIMethodConfirm,
				Title:  bridge.ApprovalTitlePrefix + string(meta),
			})
			if resp.Cancelled != tc.wantCancel {
				t.Fatalf("Cancelled=%v want %v (resp=%+v)", resp.Cancelled, tc.wantCancel, resp)
			}
			if tc.wantConfirm != nil {
				if resp.Confirmed == nil || *resp.Confirmed != *tc.wantConfirm {
					t.Fatalf("Confirmed=%v want %v (resp=%+v)", resp.Confirmed, *tc.wantConfirm, resp)
				}
			}
		})
	}
}

func TestMandatoryBridgeMaterializationFailureBlocksTurn(t *testing.T) {
	// BridgeDir 指向普通文件导致 bridge.MaterializeScript 失败：必须直接失败阻断回合，绝不降级纯 RPC 启动。
	blockerFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockerFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	rt := newFakePiRuntime()
	pool := host.New(host.Options{
		Spawn:              rt.Spawn,
		BridgeDir:          blockerFile,
		DisableIdleTimeout: true,
	})
	defer pool.Dispose()

	coord := NewSessionCoordinator(SessionOptions{Pool: pool})
	res := coord.RunTurn(context.Background(), &fakeTurnRun{
		stores: map[string]*memKV{},
		req: pluginapi.EngineTurnRequest{
			TurnID:    "t-bridge-fail",
			SessionID: "sess-bridge-fail",
			EngineID:  EngineID,
			Text:      "should never run",
			CWD:       t.TempDir(),
		},
	})
	if res.StopReason != "error" || strings.TrimSpace(res.ErrorMessage) == "" {
		t.Fatalf("expected turn blocked with error when bridge materialization fails, got %+v", res)
	}
	rt.mu.Lock()
	spawns := rt.spawnCount
	rt.mu.Unlock()
	if spawns != 0 {
		t.Fatalf("must not spawn plain RPC fallback when bridge fails, spawnCount=%d", spawns)
	}
	if status := pool.GetStatus(); strings.TrimSpace(status.BridgeError) == "" {
		t.Fatalf("expected pool diagnostics to record BridgeError, got %+v", status)
	}
}

func TestBridgeSyncAckFailuresBlockUserPrompt(t *testing.T) {
	tests := []struct {
		name           string
		mode           syncBehavior
		timeout        time.Duration
		wantStopReason string
		wantErrSubstr  string
	}{
		{
			name:           "ack_rejected",
			mode:           syncAckReject,
			timeout:        5 * time.Second,
			wantStopReason: "error",
			wantErrSubstr:  "mcp mount failed",
		},
		{
			name:           "sync_rpc_error",
			mode:           syncRPCFail,
			timeout:        5 * time.Second,
			wantStopReason: "error",
			wantErrSubstr:  "__plume_sync",
		},
		{
			name:           "process_exits_before_ack",
			mode:           syncExitBeforeAck,
			timeout:        5 * time.Second,
			wantStopReason: "error",
			wantErrSubstr:  "closed before bridge sync ack",
		},
		{
			name:           "ack_context_timeout",
			mode:           syncNoAck,
			timeout:        120 * time.Millisecond,
			wantStopReason: "aborted",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rt := newFakePiRuntime()
			rt.syncMode = tc.mode
			pool := host.New(host.Options{
				Spawn:              rt.Spawn,
				BridgeDir:          t.TempDir(),
				DisableIdleTimeout: true,
			})
			defer pool.Dispose()

			coord := NewSessionCoordinator(SessionOptions{Pool: pool})
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()

			res := coord.RunTurn(ctx, &fakeTurnRun{
				stores: map[string]*memKV{},
				req: pluginapi.EngineTurnRequest{
					TurnID:    "t-" + tc.name,
					SessionID: "sess-" + tc.name,
					EngineID:  EngineID,
					Text:      "dangerous prompt must not run",
					CWD:       t.TempDir(),
				},
			})
			if res.StopReason != tc.wantStopReason {
				t.Fatalf("StopReason=%q want %q (res=%+v)", res.StopReason, tc.wantStopReason, res)
			}
			if tc.wantErrSubstr != "" && !strings.Contains(res.ErrorMessage, tc.wantErrSubstr) {
				t.Fatalf("ErrorMessage=%q missing %q", res.ErrorMessage, tc.wantErrSubstr)
			}
			rt.mu.Lock()
			prompts := rt.userPromptCount
			rt.mu.Unlock()
			if prompts != 0 {
				t.Fatalf("user prompt must NEVER be sent after bridge sync failure, got userPromptCount=%d", prompts)
			}
		})
	}
}
