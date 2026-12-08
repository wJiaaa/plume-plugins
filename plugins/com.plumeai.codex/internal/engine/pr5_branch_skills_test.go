// pr5_branch_skills_test.go 验证 PR-5 按目录 skills/list 分桶缓存、TurnIDs 持久化以及原生 RevertSession / ForkSession。
package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func TestPR5ListCommandsForCWDBucketsFallbackAndInvalidate(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu         sync.Mutex
		calls      []map[string]any
		rejectCWDs bool
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		if method != protocol.MethodSkillsList {
			return json.RawMessage(`{}`), nil
		}
		mu.Lock()
		calls = append(calls, cloneMapViaJSON(params))
		rej := rejectCWDs
		mu.Unlock()
		if rej && params["cwds"] != nil {
			return nil, &protocol.RPCError{Code: -32602, Message: "invalid params: unknown field cwds"}
		}
		if cwds, ok := params["cwds"].([]string); ok && len(cwds) == 1 && cwds[0] == "/ws/proj-a" {
			return json.RawMessage(`{"data":[{"skills":[{"name":"proj-a-cmd","description":"A local","enabled":true},{"name":"global-cmd","description":"G","enabled":true}]}]}`), nil
		}
		return json.RawMessage(`{"data":[{"skills":[{"name":"global-cmd","description":"G","enabled":true}]}]}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-c", ver: "0.174.0"},
		Host:         sh,
	})
	cmdsA1 := disc.ListCommandsForCWD(context.Background(), "/ws/proj-a")
	cmdsA2 := disc.ListCommandsForCWD(context.Background(), "/ws/proj-a")
	cmdsB := disc.ListCommandsForCWD(context.Background(), "/ws/proj-b")
	if len(cmdsA1) != 2 || len(cmdsA2) != 2 || len(cmdsB) != 1 {
		t.Fatalf("unexpected per-cwd commands: a1=%+v a2=%+v b=%+v", cmdsA1, cmdsA2, cmdsB)
	}
	// proj-a 命中缓存，故仅触发 proj-a + proj-b 两次请求。
	mu.Lock()
	if len(calls) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 skills/list calls (cached proj-a), got %d", len(calls))
	}
	mu.Unlock()

	disc.InvalidateCommandsCache()
	_ = disc.ListCommandsForCWD(context.Background(), "/ws/proj-a")
	mu.Lock()
	if len(calls) != 3 || calls[2]["forceReload"] != true {
		mu.Unlock()
		t.Fatalf("expected forceReload=true after InvalidateCommandsCache, calls=%+v", calls)
	}
	rejectCWDs = true
	mu.Unlock()

	// 旧版 CLI 拒收 cwds 时应透明回退全局 skills/list。
	cmdsLegacy := disc.ListCommandsForCWD(context.Background(), "/ws/proj-legacy")
	if len(cmdsLegacy) != 1 || cmdsLegacy[0].Name != "global-cmd" {
		t.Fatalf("expected fallback to global skills when cwds rejected, got %+v", cmdsLegacy)
	}
}

func TestPR5TurnIDsPersistenceRevertSessionAndForkSession(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu          sync.Mutex
		turnSeq     int
		revertCalls []map[string]any
		forkCalls   []map[string]any
		serverTurns = []protocol.ThreadTurnSummary{{ID: "ct-1", Status: "completed"}, {ID: "ct-2", Status: "completed"}}
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-br","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			turnSeq++
			ctid := "ct-" + string(rune('0'+turnSeq))
			mu.Unlock()
			go func() {
				sh.emitNotif("thr-br", "turn/started", map[string]any{"threadId": "thr-br", "turn": map[string]any{"id": ctid}})
				sh.emitNotif("thr-br", "item/agentMessage/delta", map[string]any{"threadId": "thr-br", "turnId": ctid, "itemId": "m-" + ctid, "delta": "ok"})
				sh.emitNotif("thr-br", "turn/completed", map[string]any{"threadId": "thr-br", "turn": map[string]any{"id": ctid, "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"` + ctid + `"}}`), nil
		case protocol.MethodThreadTurnsList:
			mu.Lock()
			raw, _ := json.Marshal(map[string]any{"data": serverTurns, "nextCursor": nil})
			mu.Unlock()
			return raw, nil
		case protocol.MethodThreadFork:
			mu.Lock()
			forkCalls = append(forkCalls, cloneMapViaJSON(params))
			mu.Unlock()
			return json.RawMessage(`{"thread":{"id":"thr-forked"},"model":"gpt-5-codex"}`), nil
		case protocol.MethodThreadRevert:
			mu.Lock()
			revertCalls = append(revertCalls, cloneMapViaJSON(params))
			serverTurns = serverTurns[:1]
			mu.Unlock()
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-br", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	srcStore := newMemKV()
	for i := 1; i <= 2; i++ {
		res := coord.RunTurn(context.Background(), &fakeTurnRun{
			req: pluginapi.EngineTurnRequest{
				TurnID: "t-" + string(rune('0'+i)), SessionID: "s-src", EngineID: "codex", ModelID: "gpt-5-codex",
				Text: "msg", CWD: "/repo",
			},
			store: srcStore,
		})
		if res.StopReason != "done" {
			t.Fatalf("turn %d failed: %+v", i, res)
		}
	}

	st, ok := loadStoredThreadState(context.Background(), srcStore)
	if !ok || len(st.TurnIDs) != 2 || st.TurnIDs[0] != "ct-1" || st.TurnIDs[1] != "ct-2" {
		t.Fatalf("expected persisted TurnIDs=[ct-1 ct-2], got %+v", st)
	}

	// 1. ForkSession 截断至前 1 轮（lastTurnId="ct-1"），写入新会话存储且 BriefingDelivered=true。
	dstStore := newMemKV()
	if err := coord.ForkSession(context.Background(), srcStore, dstStore, 1); err != nil {
		t.Fatalf("ForkSession failed: %v", err)
	}
	dstSt, ok := loadStoredThreadState(context.Background(), dstStore)
	if !ok || dstSt.ThreadID != "thr-forked" || !dstSt.BriefingDelivered || len(dstSt.TurnIDs) != 1 || dstSt.TurnIDs[0] != "ct-1" {
		t.Fatalf("unexpected forked thread state: %+v", dstSt)
	}
	mu.Lock()
	if len(forkCalls) != 1 || forkCalls[0]["threadId"] != "thr-br" || forkCalls[0]["lastTurnId"] != "ct-1" || forkCalls[0]["approvalsReviewer"] != "user" {
		mu.Unlock()
		t.Fatalf("unexpected thread/fork params: %+v", forkCalls)
	}
	mu.Unlock()

	// 2. RevertSession 保留前 1 轮：传 beforeTurnId="ct-2"，并裁剪持久化 TurnIDs。
	if err := coord.RevertSession(context.Background(), srcStore, 1); err != nil {
		t.Fatalf("RevertSession failed: %v", err)
	}
	mu.Lock()
	if len(revertCalls) != 1 || revertCalls[0]["threadId"] != "thr-br" || revertCalls[0]["beforeTurnId"] != "ct-2" {
		mu.Unlock()
		t.Fatalf("unexpected thread/revert params: %+v", revertCalls)
	}
	mu.Unlock()
	revertedSt, _ := loadStoredThreadState(context.Background(), srcStore)
	if len(revertedSt.TurnIDs) != 1 || revertedSt.TurnIDs[0] != "ct-1" {
		t.Fatalf("expected reverted TurnIDs=[ct-1], got %+v", revertedSt.TurnIDs)
	}

	// 3. 回合数不对齐（keepTurns >= 现有回合数）必须返回错误触发宿主安全回退。
	if err := coord.RevertSession(context.Background(), srcStore, 1); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("expected mismatch error when keepTurns >= len(turns), got %v", err)
	}
}

type multiStoreTurnRun struct {
	*fakeTurnRun
	stores map[string]KVStore
}

func (r *multiStoreTurnRun) SessionStoreFor(sessionID string) KVStore {
	if s, ok := r.stores[sessionID]; ok {
		return s
	}
	return r.store
}

func TestPR5RunTurnRevertForkExtraRootsAndWarningEvents(t *testing.T) {
	sh := newStubSessionHost()
	var (
		mu          sync.Mutex
		turnSeq     int
		turnStarts  []map[string]any
		serverTurns = []protocol.ThreadTurnSummary{{ID: "ct-1", Status: "completed"}, {ID: "ct-2", Status: "completed"}}
	)
	sh.onRequest = func(method string, params map[string]any) (json.RawMessage, error) {
		switch method {
		case protocol.MethodThreadStart:
			return json.RawMessage(`{"thread":{"id":"thr-rt","model":"gpt-5-codex"}}`), nil
		case protocol.MethodTurnStart:
			mu.Lock()
			turnSeq++
			seq := turnSeq
			ctid := "ct-" + string(rune('0'+seq))
			turnStarts = append(turnStarts, cloneMapViaJSON(params))
			mu.Unlock()
			go func() {
				sh.emitNotif("thr-rt", "turn/started", map[string]any{"threadId": "thr-rt", "turn": map[string]any{"id": ctid}})
				if seq == 2 {
					sh.emitNotif("thr-rt", "model/rerouted", map[string]any{"threadId": "thr-rt", "turnId": ctid, "fromModel": "gpt-5-codex", "toModel": "gpt-5-mini", "reason": "capacity"})
					sh.emitNotif("thr-rt", "warning", map[string]any{"threadId": "thr-rt", "turnId": ctid, "message": "sandbox network restricted"})
					sh.emitNotif("thr-rt", "hook/completed", map[string]any{"threadId": "thr-rt", "turnId": ctid, "run": map[string]any{"eventName": "pre_tool", "status": "blocked", "statusMessage": "policy denied"}})
				}
				sh.emitNotif("thr-rt", "item/agentMessage/delta", map[string]any{"threadId": "thr-rt", "turnId": ctid, "itemId": "m-" + ctid, "delta": "clean-reply"})
				sh.emitNotif("thr-rt", "turn/completed", map[string]any{"threadId": "thr-rt", "turn": map[string]any{"id": ctid, "status": "completed"}})
			}()
			return json.RawMessage(`{"turn":{"id":"` + ctid + `"}}`), nil
		case protocol.MethodThreadTurnsList:
			mu.Lock()
			raw, _ := json.Marshal(map[string]any{"data": serverTurns})
			mu.Unlock()
			return raw, nil
		case protocol.MethodThreadFork:
			return json.RawMessage(`{"thread":{"id":"thr-rt-forked"},"model":"gpt-5-codex"}`), nil
		case protocol.MethodThreadRevert:
			mu.Lock()
			serverTurns = serverTurns[:1]
			mu.Unlock()
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	disc := NewDiscoveryService(DiscoveryOptions{
		ProcessStdio: &stubDiscoveryStdio{found: true, path: "/usr/bin/codex", fp: "fp-rt", ver: "0.174.0"},
		Host:         sh,
	})
	coord := NewSessionCoordinator(SessionOptions{Host: sh, Discovery: disc})
	srcStore, dstStore := newMemKV(), newMemKV()
	stores := map[string]KVStore{"s-src": srcStore, "s-dst": dstStore}

	var warnEvents []string
	for i := 1; i <= 2; i++ {
		fr := &fakeTurnRun{
			req: pluginapi.EngineTurnRequest{
				TurnID: "t-" + string(rune('0'+i)), SessionID: "s-src", EngineID: "codex", ModelID: "gpt-5-codex",
				Text: "hi", CWD: "/repo", ExtraRoots: []string{"/extra/lib", "/extra/lib", ""},
			},
			store: srcStore,
		}
		res := coord.RunTurn(context.Background(), &multiStoreTurnRun{fakeTurnRun: fr, stores: stores})
		if res.StopReason != "done" || res.Text != "clean-reply" {
			t.Fatalf("turn %d unexpected result: %+v", i, res)
		}
		if i == 2 {
			fr.mu.Lock()
			for _, ev := range fr.evs {
				if ev.Kind == "warning" {
					warnEvents = append(warnEvents, ev.Text)
				}
			}
			fr.mu.Unlock()
		}
	}
	if len(warnEvents) != 3 {
		t.Fatalf("expected 3 structured warning events without polluting text, got %+v", warnEvents)
	}
	mu.Lock()
	sp, _ := turnStarts[0]["sandboxPolicy"].(map[string]any)
	roots, _ := sp["writableRoots"].([]any)
	mu.Unlock()
	if len(roots) != 1 || roots[0] != "/extra/lib" {
		t.Fatalf("expected deduped writableRoots=[/extra/lib] in turn/start, got %+v", sp)
	}

	// 非法自引用 fork 必须报错。
	badFork := coord.RunTurn(context.Background(), &multiStoreTurnRun{
		fakeTurnRun: &fakeTurnRun{
			req:   pluginapi.EngineTurnRequest{TurnID: "t-bad", SessionID: "s-src", SourceSessionID: "s-src", EngineID: "codex", Action: "fork", KeepTurns: 1},
			store: srcStore,
		},
		stores: stores,
	})
	if badFork.StopReason != "error" {
		t.Fatalf("expected error on self-fork, got %+v", badFork)
	}

	// 经 RunTurn(action="fork") 完整走 SessionStoreFor -> ForkSession。
	forkRes := coord.RunTurn(context.Background(), &multiStoreTurnRun{
		fakeTurnRun: &fakeTurnRun{
			req:   pluginapi.EngineTurnRequest{TurnID: "t-fork", SessionID: "s-dst", SourceSessionID: "s-src", EngineID: "codex", Action: "fork", KeepTurns: 1},
			store: dstStore,
		},
		stores: stores,
	})
	if forkRes.StopReason != "done" {
		t.Fatalf("RunTurn(fork) failed: %+v", forkRes)
	}
	if dstSt, ok := loadStoredThreadState(context.Background(), dstStore); !ok || dstSt.ThreadID != "thr-rt-forked" || !dstSt.BriefingDelivered {
		t.Fatalf("unexpected dstStore after RunTurn(fork): %+v", dstSt)
	}

	// 经 RunTurn(action="revert") 完整走 RevertSession；二次回退触发 mismatch error。
	revRes := coord.RunTurn(context.Background(), &multiStoreTurnRun{
		fakeTurnRun: &fakeTurnRun{
			req:   pluginapi.EngineTurnRequest{TurnID: "t-rev", SessionID: "s-src", EngineID: "codex", Action: "revert", KeepTurns: 1},
			store: srcStore,
		},
		stores: stores,
	})
	if revRes.StopReason != "done" {
		t.Fatalf("RunTurn(revert) failed: %+v", revRes)
	}
	revRes2 := coord.RunTurn(context.Background(), &multiStoreTurnRun{
		fakeTurnRun: &fakeTurnRun{
			req:   pluginapi.EngineTurnRequest{TurnID: "t-rev2", SessionID: "s-src", EngineID: "codex", Action: "revert", KeepTurns: 1},
			store: srcStore,
		},
		stores: stores,
	})
	if revRes2.StopReason != "error" || !strings.Contains(revRes2.ErrorMessage, "mismatch") {
		t.Fatalf("expected mismatch error on second revert, got %+v", revRes2)
	}
}
