// engine_branch_test.go 验证标准 ACP session/fork 能力：
// 末轮无损分叉并绑定目标会话、中间轮次截断保护拒绝泄漏及 action=fork 路由闭环。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestSessionForkTailSuccessMidTurnGuardAndResume(t *testing.T) {
	workDir := t.TempDir()

	var (
		mu            sync.Mutex
		forkCalls     []map[string]any
		resumeCalls   []string
		advertiseFork atomic.Bool
	)
	advertiseFork.Store(true)

	srv, plug, err := NewServer(Options{
		IdleTimeout: time.Minute,
		Resolve:     resolveOnlyAntigravity("fp-fork"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			return newFakeACPProcess(workDir, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch msg["method"] {
				case "initialize":
					sc := map[string]any{"resume": map[string]any{}, "close": map[string]any{}}
					if advertiseFork.Load() {
						sc["fork"] = map[string]any{}
					}
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"protocolVersion":   1,
							"agentCapabilities": map[string]any{"sessionCapabilities": sc},
						},
					})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": "native-src-1"}})
				case "session/resume":
					sid, _ := params["sessionId"].(string)
					mu.Lock()
					resumeCalls = append(resumeCalls, sid)
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": sid}})
				case "session/fork":
					mu.Lock()
					forkCalls = append(forkCalls, params)
					mu.Unlock()
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"result": map[string]any{
							"sessionId": "native-forked-2",
							"models":    map[string]any{"currentModelId": "gemini-4-neon-high"},
						},
					})
				case "session/prompt":
					sid, _ := params["sessionId"].(string)
					go func(rpcID any, targetSID string) {
						emit(map[string]any{
							"jsonrpc": "2.0", "method": "session/update",
							"params": map[string]any{
								"sessionId": targetSID,
								"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "ok:" + targetSID}},
							},
						})
						emit(map[string]any{"jsonrpc": "2.0", "id": rpcID, "result": map[string]any{"stopReason": "end_turn"}})
					}(rid, sid)
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCWD(workDir),
		plugintest.WithSessionID("sess-src"),
		plugintest.WithTimeout(10*time.Second),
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
	var srcSt acpkit.PersistedSessionState
	if err := json.Unmarshal(rawSrc, &srcSt); err != nil || srcSt.CompletedTurns != 2 {
		t.Fatalf("expected CompletedTurns=2, got %+v err=%v", srcSt, err)
	}

	// 2. 中间轮次分叉（keepTurns=1 < CompletedTurns=2）必须拒绝，且不得发送 session/fork。
	_, _, midErr := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:        "antigravity",
		Action:          "fork",
		SourceSessionID: "sess-src",
		SessionID:       "sess-mid-fork",
		TurnID:          "turn-mid-fork",
		CWD:             workDir,
		KeepTurns:       1,
	})
	var midPErr *pluginapi.Error
	if !errors.As(midErr, &midPErr) || midPErr.Code != pluginapi.CodeUnsupported || !strings.Contains(midPErr.Message, "不支持从中间轮次截断") {
		t.Fatalf("expected mid-turn fork rejected safely with CodeUnsupported, got %v", midErr)
	}
	mu.Lock()
	if len(forkCalls) != 0 {
		mu.Unlock()
		t.Fatalf("mid-turn fork must not call session/fork, got %d calls", len(forkCalls))
	}
	mu.Unlock()

	// 3. 末轮无损分叉（keepTurns=2 == CompletedTurns=2）走原生 session/fork 并绑定目标会话。
	tailRes, _, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
		EngineID:        "antigravity",
		Action:          "fork",
		SourceSessionID: "sess-src",
		SessionID:       "sess-dst",
		TurnID:          "turn-tail-fork",
		CWD:             workDir,
		KeepTurns:       2,
	})
	if err != nil || tailRes.StopReason != "done" {
		t.Fatalf("action=fork tail call failed: err=%v res=%+v", err, tailRes)
	}

	rawDst, ok := h.SessionStoreValue("sess-dst", SessionKeyACPSession)
	if !ok {
		t.Fatal("missing target forked session store state")
	}
	var dstSt acpkit.PersistedSessionState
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
