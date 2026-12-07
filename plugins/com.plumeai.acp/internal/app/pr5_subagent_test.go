// pr5_subagent_test.go 验证 PR-5 本地只读子代理观察器经 engine_turn -> engine_stream 端到端发射子代理工具卡片。
package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestTurnChildObserverEndToEnd(t *testing.T) {
	geminiDir := t.TempDir()
	origDataDir := resolveAgyDataDir
	resolveAgyDataDir = func() string { return geminiDir }
	defer func() { resolveAgyDataDir = origDataDir }()

	workDir := t.TempDir()
	nativeSID := "root-e2e-9999"
	childID := "child-e2e-1111"

	srv, plug, err := NewServer(Options{
		IdleTimeout:           time.Minute,
		MCPReadyWait:          -1,
		ChildObserverInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	var (
		mu   sync.Mutex
		bufs = make(map[string]*bytes.Buffer)
		seq  atomic.Int32
	)
	var h *plugintest.Harness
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
		plugintest.WithSessionID("sess-child-e2e"),
		plugintest.WithTimeout(10*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-child", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("proc-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
							ProcID:     id,
							Kind:       "stdout",
							DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n")),
						})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: 100, ResolvedCWD: workDir})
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
					switch msg["method"] {
					case "initialize":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
					case "session/new":
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": nativeSID}})
					case "session/prompt":
						go func(rpcID any) {
							brainDir := filepath.Join(geminiDir, "antigravity-cli", "brain")
							subDir := filepath.Join(brainDir, nativeSID, ".system_generated", "subagents")
							logDir := filepath.Join(brainDir, childID, ".system_generated", "logs")
							_ = os.MkdirAll(subDir, 0o755)
							_ = os.MkdirAll(logDir, 0o755)
							_ = os.WriteFile(filepath.Join(subDir, childID+".json"), []byte(`{"conversationId":"child-e2e-1111","subagentDescriptor":{"role":"Security Auditor"},"state":"SUBAGENT_STATE_ALIVE"}`), 0o644)
							_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(`{"step_index":0,"type":"PLANNER_RESPONSE","status":"RUNNING","tool_calls":[{"name":"read_file","args":{"Path":"\"/repo/auth.go\""}}],"content":"未发现越权漏洞"}`+"\n"), 0o644)
							emit(req.ProcID, map[string]any{
								"jsonrpc": "2.0",
								"method":  "session/update",
								"params": map[string]any{
									"sessionId": nativeSID,
									"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "主回复完成"}},
								},
							})
							emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": map[string]any{"stopReason": "end_turn"}})
						}(rid)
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

	res, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:  "antigravity",
		SessionID: "sess-child-e2e",
		TurnID:    "turn-child-e2e",
		CWD:       workDir,
		Text:      "启动子代理审计",
	})
	if err != nil {
		t.Fatalf("RunEngineTurn failed: %v", err)
	}
	if res.StopReason != "done" || !strings.Contains(res.Text, "主回复完成") {
		t.Fatalf("unexpected turn result: %+v", res)
	}

	var sawStartLabel, sawDoneOutput bool
	targetID := "subagent-" + childID
	for _, ev := range evs {
		if ev.ToolCallID != targetID {
			continue
		}
		if ev.Kind == "tool_start" && strings.Contains(string(ev.ToolInput), "Security Auditor") {
			sawStartLabel = true
		}
		if ev.Kind == "tool_done" && strings.Contains(ev.ToolOutput, "未发现越权漏洞") && strings.Contains(ev.ToolOutput, "read /repo/auth.go") {
			sawDoneOutput = true
		}
	}
	if !sawStartLabel || !sawDoneOutput {
		t.Fatalf("expected child observer subagent card events, startLabel=%v doneOutput=%v events=%+v", sawStartLabel, sawDoneOutput, evs)
	}
}
