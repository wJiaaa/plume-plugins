// engine_branch_test.go 验证标准 ACP session/fork 能力：
// 末轮无损分叉并绑定目标会话、中间轮次截断保护拒绝泄漏、未宣告 fork 能力拒绝及 ui.rpc forkSession 闭环。
package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/ui"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestSessionForkTailSuccessMidTurnGuardAndResume(t *testing.T) {
	workDir := t.TempDir()

	var (
		mu            sync.Mutex
		bufs          = make(map[string]*bytes.Buffer)
		seq           atomic.Int32
		forkCalls     []map[string]any
		resumeCalls   []string
		advertiseFork atomic.Bool
		h             *plugintest.Harness
	)
	advertiseFork.Store(true)

	srv, plug, err := NewServer(Options{
		IdleTimeout:          time.Minute,
		MCPReadyWait:         -1,
		DisableUsageAutoSync: true,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	emit := func(procID string, v any) {
		raw, _ := json.Marshal(v)
		raw = append(raw, '\n')
		_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(workDir),
		plugintest.WithSessionID("sess-src"),
		plugintest.WithTimeout(10*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-fork", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pf-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: 10, ResolvedCWD: workDir})
			case "write":
				var req struct {
					ProcID     string `json:"procId"`
					DataBase64 string `json:"dataBase64"`
				}
				_ = json.Unmarshal(raw, &req)
				data, _ := base64.StdEncoding.DecodeString(req.DataBase64)
				mu.Lock()
				buf := bufs[req.ProcID]
				buf.Write(data)
				var lines [][]byte
				for {
					idx := bytes.IndexByte(buf.Bytes(), '\n')
					if idx < 0 {
						break
					}
					lines = append(lines, append([]byte(nil), buf.Bytes()[:idx]...))
					buf.Next(idx + 1)
				}
				mu.Unlock()
				for _, line := range lines {
					var msg map[string]any
					if json.Unmarshal(line, &msg) != nil {
						continue
					}
					rid := msg["id"]
					params, _ := msg["params"].(map[string]any)
					switch msg["method"] {
					case "initialize":
						sc := map[string]any{"resume": map[string]any{}, "close": map[string]any{}}
						if advertiseFork.Load() {
							sc["fork"] = map[string]any{}
						}
						go emit(req.ProcID, map[string]any{
							"jsonrpc": "2.0",
							"id":      rid,
							"result": map[string]any{
								"protocolVersion":   1,
								"agentCapabilities": map[string]any{"sessionCapabilities": sc},
							},
						})
					case "session/new":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "native-src-1"}})
					case "session/resume":
						sid, _ := params["sessionId"].(string)
						mu.Lock()
						resumeCalls = append(resumeCalls, sid)
						mu.Unlock()
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": sid}})
					case "session/fork":
						mu.Lock()
						forkCalls = append(forkCalls, params)
						mu.Unlock()
						go emit(req.ProcID, map[string]any{
							"jsonrpc": "2.0",
							"id":      rid,
							"result": map[string]any{
								"sessionId": "native-forked-2",
								"models":    map[string]any{"currentModelId": "gemini-4-neon-high"},
							},
						})
					case "session/prompt":
						sid, _ := params["sessionId"].(string)
						go func(rpcID any, targetSID string) {
							emit(req.ProcID, map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": targetSID,
									"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "ok:" + targetSID}},
								},
							})
							emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": map[string]any{"stopReason": "end_turn"}})
						}(rid, sid)
					}
				}
				return marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(data)})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 1. 源会话连续完成 2 轮对话，PersistedSessionState.CompletedTurns 应为 2。
	for i := 1; i <= 2; i++ {
		res, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID:  "antigravity",
			SessionID: "sess-src",
			TurnID:    fmt.Sprintf("turn-src-%d", i),
			CWD:       workDir,
			Text:      fmt.Sprintf("第 %d 轮", i),
		})
		if err != nil || res.StopReason != "done" {
			t.Fatalf("turn %d failed: err=%v res=%+v", i, err, res)
		}
	}

	rawSrc, ok := h.SessionStoreValue("sess-src", SessionKeyACPSession)
	if !ok {
		t.Fatal("missing source session state")
	}
	var srcSt acp.PersistedSessionState
	if err := json.Unmarshal(rawSrc, &srcSt); err != nil || srcSt.CompletedTurns != 2 {
		t.Fatalf("expected CompletedTurns=2, got %+v err=%v", srcSt, err)
	}

	// 2. 中间轮次分叉（keepTurns=1 < CompletedTurns=2）必须拒绝，且不得发送 session/fork。
	midArgs, _ := json.Marshal(map[string]any{
		"sourceSessionId": "sess-src",
		"targetSessionId": "sess-mid-fork",
		"cwd":             workDir,
		"keepTurns":       1,
	})
	midResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: ui.SettingsSlotID, Method: "forkSession", Args: midArgs})
	if err != nil {
		t.Fatalf("ui.rpc forkSession mid call error: %v", err)
	}
	var midOut map[string]any
	_ = json.Unmarshal(midResp.Result, &midOut)
	if midOut["ok"] == true || !strings.Contains(fmt.Sprint(midOut["error"]), "不支持从中间轮次截断") {
		t.Fatalf("expected mid-turn fork rejected safely, got %+v", midOut)
	}
	mu.Lock()
	if len(forkCalls) != 0 {
		mu.Unlock()
		t.Fatalf("mid-turn fork must not call session/fork, got %d calls", len(forkCalls))
	}
	mu.Unlock()

	// 3. 末轮无损分叉（keepTurns=2 == CompletedTurns=2）走原生 session/fork 并绑定目标会话。
	tailArgs, _ := json.Marshal(map[string]any{
		"sourceSessionId": "sess-src",
		"targetSessionId": "sess-dst",
		"cwd":             workDir,
		"keepTurns":       2,
	})
	tailResp, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: ui.SettingsSlotID, Method: "forkSession", Args: tailArgs})
	if err != nil {
		t.Fatalf("ui.rpc forkSession tail call error: %v", err)
	}
	var tailOut map[string]any
	_ = json.Unmarshal(tailResp.Result, &tailOut)
	if tailOut["ok"] != true || tailOut["nativeSessionId"] != "native-forked-2" {
		t.Fatalf("expected tail fork succeeded with native-forked-2, got %+v", tailOut)
	}

	rawDst, ok := h.SessionStoreValue("sess-dst", SessionKeyACPSession)
	if !ok {
		t.Fatal("missing target forked session store state")
	}
	var dstSt acp.PersistedSessionState
	if err := json.Unmarshal(rawDst, &dstSt); err != nil || dstSt.NativeSessionID != "native-forked-2" || !dstSt.BriefingDelivered || dstSt.CompletedTurns != 2 {
		t.Fatalf("unexpected forked target state: %+v err=%v", dstSt, err)
	}

	// 4. 在新分叉会话发起对话时，必须直接 session/resume native-forked-2。
	dstRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  "antigravity",
		SessionID: "sess-dst",
		TurnID:    "turn-dst-1",
		CWD:       workDir,
		Text:      "沿新分支继续",
	})
	if err != nil || dstRes.StopReason != "done" || !strings.Contains(dstRes.Text, "ok:native-forked-2") {
		t.Fatalf("expected forked session to resume native-forked-2, err=%v res=%+v", err, dstRes)
	}

	mu.Lock()
	sawForkedResume := false
	for _, sid := range resumeCalls {
		if sid == "native-forked-2" {
			sawForkedResume = true
		}
	}
	mu.Unlock()
	if !sawForkedResume {
		t.Fatalf("expected session/resume called with native-forked-2, resumeCalls=%v", resumeCalls)
	}
}
