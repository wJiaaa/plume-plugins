package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

// TestSteerTurnPromotesAndCompletesPastTwoSeconds 验证并发 steer 在原 prompt 让出后被完整晋升执行，
// 即使持续超过旧版 2s waitSteerDone 阈值也不会被提前注销或 cancel，且两段流式输出完整到达。
func TestSteerTurnPromotesAndCompletesPastTwoSeconds(t *testing.T) {
	var (
		mu           sync.Mutex
		origPromptID any
		origEmit     func(any)
		origReady    = make(chan struct{}, 1)
		steerCancel  atomic.Bool
	)

	srv, plugin, err := NewServer(Options{
		IdleTimeout: time.Minute,
		Resolve:     resolveOnlyAntigravity("fp-steer"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			return newFakeACPProcess(spec.CWD, func(msg map[string]any, emit func(any)) {
				method, _ := msg["method"].(string)
				id := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch method {
				case "initialize":
					go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"protocolVersion": 1}})
				case "session/new":
					go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": "nat-steer-1"}})
				case "session/cancel":
					steerCancel.Store(true)
				case "session/prompt":
					rawBlocks, _ := params["prompt"].([]any)
					var txt string
					for _, b := range rawBlocks {
						if m, ok := b.(map[string]any); ok && m["type"] == "text" {
							txt += fmt.Sprint(m["text"])
						}
					}
					if strings.Contains(txt, "ORIG_WORK") {
						mu.Lock()
						origPromptID = id
						origEmit = emit
						mu.Unlock()
						go func() {
							emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "nat-steer-1",
								"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "第一段进度"}},
							}})
							origReady <- struct{}{}
						}()
					} else if strings.Contains(txt, "STEER_SWITCH") {
						// 真实 agy 行为：收到并发 steer 后先让旧 prompt 返回 end_turn，然后 steer 继续耗时 2.2s 流式吐块并完成。
						mu.Lock()
						oid, oemit := origPromptID, origEmit
						mu.Unlock()
						go func() {
							oemit(map[string]any{"jsonrpc": "2.0", "id": oid, "result": map[string]any{"stopReason": "end_turn"}})
							time.Sleep(1100 * time.Millisecond)
							emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "nat-steer-1",
								"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "引导中段"}},
							}})
							time.Sleep(1200 * time.Millisecond)
							emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": "nat-steer-1",
								"update":    map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "引导收尾"}},
							}})
							emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"stopReason": "end_turn"}})
						}()
					}
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { plugin.DisposeAll() })

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	type turnOut struct {
		res pluginapi.EngineTurnResult
		evs []pluginapi.EngineTurnEvent
		err error
	}
	doneCh := make(chan turnOut, 1)
	go func() {
		res, evs, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			TurnID: "turn-steer-long", SessionID: "s-1", EngineID: "antigravity", Text: "ORIG_WORK", CWD: t.TempDir(),
		})
		doneCh <- turnOut{res: res, evs: evs, err: err}
	}()

	select {
	case <-origReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for ORIG_WORK")
	}

	resp, err := h.SteerEngineTurn(pluginapi.EngineTurnSteerRequest{
		TurnID: "turn-steer-long", SessionID: "s-1", EngineID: "antigravity", Text: "STEER_SWITCH",
	})
	if err != nil || !resp.Accepted {
		t.Fatalf("SteerEngineTurn failed: err=%v resp=%+v", err, resp)
	}

	select {
	case out := <-doneCh:
		if out.err != nil || out.res.StopReason != "done" {
			t.Fatalf("steered turn failed: err=%v res=%+v", out.err, out.res)
		}
		if steerCancel.Load() {
			t.Fatal("unexpected session/cancel during promoted steer")
		}
		if !strings.Contains(out.res.Text, "第一段进度") || !strings.Contains(out.res.Text, "引导中段") || !strings.Contains(out.res.Text, "引导收尾") {
			t.Fatalf("expected full text from both prompts past 2s, got %q", out.res.Text)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("timeout waiting for promoted steer turn")
	}
}

// TestCancelGraceTimeoutUsesSessionCloseWhenSiblingActive 验证多会话共享进程池中单会话取消超时时
// 仅调用 session/close，不误杀同池兄弟会话。
func TestCancelGraceTimeoutUsesSessionCloseWhenSiblingActive(t *testing.T) {
	origGrace := turnCancelGrace
	turnCancelGrace = 60 * time.Millisecond
	t.Cleanup(func() { turnCancelGrace = origGrace })

	ws := t.TempDir()
	var (
		mu          sync.Mutex
		sessSeq     int
		closedSids  []string
		sharedProc  *fakeACPProcess
		bothStarted = make(chan struct{}, 2)
		releaseB    = make(chan struct{})
	)

	srv, plugin, err := NewServer(Options{
		IdleTimeout: time.Minute,
		Resolve:     resolveOnlyAntigravity("fp-close"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			proc := newFakeACPProcess(ws, func(msg map[string]any, emit func(any)) {
				method, _ := msg["method"].(string)
				id := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch method {
				case "initialize":
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": id,
						"result": map[string]any{
							"protocolVersion":   1,
							"agentCapabilities": map[string]any{"sessionCapabilities": map[string]any{"close": map[string]any{}}},
						},
					})
				case "session/new":
					mu.Lock()
					sessSeq++
					sid := fmt.Sprintf("nat-%d", sessSeq)
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"sessionId": sid}})
				case "session/prompt":
					sid, _ := params["sessionId"].(string)
					rawBlocks, _ := params["prompt"].([]any)
					var txt string
					for _, b := range rawBlocks {
						if m, ok := b.(map[string]any); ok && m["type"] == "text" {
							txt += fmt.Sprint(m["text"])
						}
					}
					bothStarted <- struct{}{}
					if strings.Contains(txt, "HANG_A") {
						// 刻意不响应 session/cancel，触发宽限超时。
					} else if strings.Contains(txt, "SIBLING_B") {
						go func(s string, reqID any) {
							<-releaseB
							emit(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
								"sessionId": s, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"text": "兄弟会话存活"}},
							}})
							emit(map[string]any{"jsonrpc": "2.0", "id": reqID, "result": map[string]any{"stopReason": "end_turn"}})
						}(sid, id)
					}
				case "session/close":
					sid, _ := params["sessionId"].(string)
					mu.Lock()
					closedSids = append(closedSids, sid)
					mu.Unlock()
					go emit(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{}})
				}
			})
			mu.Lock()
			sharedProc = proc
			mu.Unlock()
			return proc, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { plugin.DisposeAll() })

	h := plugintest.New(t, srv, plugintest.WithAllCapabilities())

	doneA := make(chan pluginapi.EngineTurnResult, 1)
	doneB := make(chan pluginapi.EngineTurnResult, 1)
	go func() {
		r, _, _ := h.RunEngineTurn(pluginapi.EngineTurnRequest{TurnID: "turn-A", SessionID: "sA", EngineID: "antigravity", Text: "HANG_A", CWD: ws})
		doneA <- r
	}()
	go func() {
		r, _, _ := h.RunEngineTurn(pluginapi.EngineTurnRequest{TurnID: "turn-B", SessionID: "sB", EngineID: "antigravity", Text: "SIBLING_B", CWD: ws})
		doneB <- r
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-bothStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("timeout waiting for both turns")
		}
	}

	if err := h.CancelEngineTurn(pluginapi.EngineTurnCancelBody{TurnID: "turn-A"}); err != nil {
		t.Fatal(err)
	}
	select {
	case rA := <-doneA:
		if rA.StopReason != "aborted" {
			t.Fatalf("expected turn-A aborted, got %+v", rA)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for turn-A cancel")
	}

	// 放行兄弟会话 B，验证共享进程未被 kill 且会话 B 完整返回。
	close(releaseB)
	select {
	case rB := <-doneB:
		if rB.StopReason != "done" || !strings.Contains(rB.Text, "兄弟会话存活") {
			t.Fatalf("expected sibling turn-B to finish normally, got %+v", rB)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for sibling turn-B")
	}

	mu.Lock()
	proc := sharedProc
	closed := append([]string(nil), closedSids...)
	mu.Unlock()
	if proc != nil && proc.killed.Load() {
		t.Fatal("expected shared server NOT killed when sibling active")
	}
	if len(closed) != 1 {
		t.Fatalf("expected 1 session/close call for hung turn-A, got %v", closed)
	}
}
