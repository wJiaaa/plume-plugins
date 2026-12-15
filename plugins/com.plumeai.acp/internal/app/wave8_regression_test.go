// wave8_regression_test.go 覆盖 Wave 8 总审关键缺陷回归测试：
// 1. 单飞模型发现首个等待方取消时零 Data Race 且后续等待方正常成功；
// 2. 共享进程池双并发会话 antigravity/session/child_update 严格单播隔离；
// 3. 线协议 engine.models(force=true) 探测失败原样透传真实诊断错误（绝不脱敏为 "plugin handler failed"）。
package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestDiscoverySingleflightCancelNoDataRaceAndSecondWaiterSucceeds(t *testing.T) {
	var (
		discoverStarted = make(chan struct{})
		releaseDiscover = make(chan struct{})
		startOnce       sync.Once
	)

	srv, plug, err := NewServer(Options{
		CommandsWait: 10 * time.Millisecond,
		UsageWait:    10 * time.Millisecond,
		Resolve:      resolveOnlyAntigravity("fp-race"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			return newFakeACPProcess(spec.CWD, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				switch msg["method"] {
				case "initialize":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
				case "session/new":
					go func(rpcID any) {
						startOnce.Do(func() { close(discoverStarted) })
						<-releaseDiscover
						emit(map[string]any{
							"jsonrpc": "2.0", "id": rpcID,
							"result": map[string]any{
								"sessionId": "disc-race",
								"configOptions": []any{
									map[string]any{
										"id": "model", "category": "model", "currentValue": "gemini-2.5-pro",
										"options": []any{map[string]any{"value": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"}},
									},
								},
							},
						})
					}(rid)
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
		plugintest.WithTimeout(8*time.Second),
	)

	// 借一次空动作绑定 host，随后直接并发调用 runDiscoveryFor 验证单飞取消竞态安全。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: "init", SlotID: "init", ActionID: "noop"}); err != nil {
		t.Fatalf("TriggerUIAction bind host: %v", err)
	}
	host := plug.boundHost()
	if host == nil {
		t.Fatal("expected bound host")
	}

	ctxA, cancelA := context.WithCancel(context.Background())
	errChA := make(chan error, 1)
	go func() {
		_, err := plug.runDiscoveryFor(ctxA, host, presets.Default(), false)
		errChA <- err
	}()

	select {
	case <-discoverStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for discovery flight to start")
	}

	type resPair struct {
		res antigravity.DiscoverModelsResult
		err error
	}
	resChB := make(chan resPair, 1)
	go func() {
		r, err := plug.runDiscoveryFor(context.Background(), host, presets.Default(), false)
		resChB <- resPair{res: r, err: err}
	}()

	// 给等待方 B 留出挂入单飞等待队列的时间，随后取消首调用方 A。
	time.Sleep(40 * time.Millisecond)
	cancelA()

	select {
	case errA := <-errChA:
		if !errors.Is(errA, context.Canceled) {
			t.Fatalf("caller A expected context.Canceled, got %v", errA)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for caller A cancel")
	}

	close(releaseDiscover)
	select {
	case gotB := <-resChB:
		if gotB.err != nil {
			t.Fatalf("caller B must survive caller A cancellation, got err=%v", gotB.err)
		}
		if len(gotB.res.Catalog.Models) != 1 || gotB.res.Catalog.Models[0].ID != "gemini-2.5-pro" {
			t.Fatalf("caller B unexpected catalog: %+v", gotB.res.Catalog.Models)
		}
		if gotB.res.CLI.Version != "1.5.25" || !gotB.res.CLI.Supported {
			t.Fatalf("caller B unexpected CLI metadata: %+v", gotB.res.CLI)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for caller B result")
	}
}

func TestSharedPoolConcurrentSessionsChildUpdateUnicastIsolation(t *testing.T) {
	workDir := t.TempDir()
	var (
		mu             sync.Mutex
		sessionSeq     atomic.Int32
		activePrompts  = make(map[string]any)
		sharedEmit     func(any)
		bothRegistered = make(chan struct{})
		bothOnce       sync.Once
	)

	srv, plug, err := NewServer(Options{
		IdleTimeout: time.Minute,
		Resolve:     resolveOnlyAntigravity("fp-iso"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			return newFakeACPProcess(workDir, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				params, _ := msg["params"].(map[string]any)
				switch msg["method"] {
				case "initialize":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
				case "session/new":
					sid := fmt.Sprintf("nat-%d", sessionSeq.Add(1))
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": sid}})
				case "session/prompt":
					sid, _ := params["sessionId"].(string)
					mu.Lock()
					sharedEmit = emit
					activePrompts[sid] = rid
					if len(activePrompts) == 2 {
						bothOnce.Do(func() { close(bothRegistered) })
					}
					mu.Unlock()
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
		plugintest.WithTimeout(8*time.Second),
	)

	type turnOut struct {
		res pluginapi.EngineTurnResult
		evs []pluginapi.EngineTurnEvent
		err error
	}
	chA := make(chan turnOut, 1)
	chB := make(chan turnOut, 1)
	go func() {
		r, e, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID: antigravity.EngineID, SessionID: "sess-iso-a", TurnID: "turn-iso-a", CWD: workDir, Text: "task A",
		})
		chA <- turnOut{res: r, evs: e, err: err}
	}()
	go func() {
		r, e, err := h.RunEngineTurn(pluginapi.EngineTurnRequest{
			EngineID: antigravity.EngineID, SessionID: "sess-iso-b", TurnID: "turn-iso-b", CWD: workDir, Text: "task B",
		})
		chB <- turnOut{res: r, evs: e, err: err}
	}()

	select {
	case <-bothRegistered:
	case <-time.After(4 * time.Second):
		t.Fatal("timeout waiting for both concurrent sessions to enter session/prompt")
	}

	mu.Lock()
	emit := sharedEmit
	sids := make([]string, 0, len(activePrompts))
	for sid := range activePrompts {
		sids = append(sids, sid)
	}
	promptIDs := make(map[string]any, len(activePrompts))
	for k, v := range activePrompts {
		promptIDs[k] = v
	}
	mu.Unlock()

	// 发射定向子代理通知（nat-1 / nat-2）以及无归属孤儿通知，随后结束两回合。
	emit(map[string]any{
		"jsonrpc": "2.0", "method": "antigravity/session/child_update",
		"params": map[string]any{
			"rootSessionId": "nat-1", "childId": "child-only-1",
			"label": "Worker One", "status": "completed", "activity": "done-1",
		},
	})
	emit(map[string]any{
		"jsonrpc": "2.0", "method": "antigravity/session/child_update",
		"params": map[string]any{
			"parentSessionId": "nat-2", "childId": "child-only-2",
			"label": "Worker Two", "status": "completed", "activity": "done-2",
		},
	})
	emit(map[string]any{
		"jsonrpc": "2.0", "method": "antigravity/session/child_update",
		"params": map[string]any{
			"childId": "child-orphan", "label": "Orphan",
			"status": "completed", "activity": "must-drop",
		},
	})
	for _, sid := range sids {
		emit(map[string]any{"jsonrpc": "2.0", "id": promptIDs[sid], "result": map[string]any{"stopReason": "end_turn"}})
	}

	outA := <-chA
	outB := <-chB
	if outA.err != nil || outA.res.StopReason != "done" || outB.err != nil || outB.res.StopReason != "done" {
		t.Fatalf("concurrent turns failed: A=(%v,%+v) B=(%v,%+v)", outA.err, outA.res, outB.err, outB.res)
	}

	collectSubagents := func(evs []pluginapi.EngineTurnEvent) map[string]bool {
		seen := map[string]bool{}
		for _, ev := range evs {
			if strings.HasPrefix(ev.ToolCallID, "subagent-") {
				seen[ev.ToolCallID] = true
			}
		}
		return seen
	}
	subA := collectSubagents(outA.evs)
	subB := collectSubagents(outB.evs)
	if subA["subagent-child-orphan"] || subB["subagent-child-orphan"] {
		t.Fatalf("unattributable child_update must be dropped, got A=%v B=%v", subA, subB)
	}
	if len(subA) != 1 || len(subB) != 1 {
		t.Fatalf("each concurrent session must receive exactly its own 1 subagent, got A=%v B=%v", subA, subB)
	}
	for id := range subA {
		if subB[id] {
			t.Fatalf("cross-session child_update leak detected: %q appeared in both A=%v and B=%v", id, subA, subB)
		}
	}
}

func TestWireEngineModelsForceErrorBubblesRealDiagnostic(t *testing.T) {
	srv, plug, err := NewServer(Options{
		CommandsWait: 15 * time.Millisecond,
		UsageWait:    15 * time.Millisecond,
		Resolve:      resolveOnlyAntigravity("fp-wire"),
		Spawn: func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
			if len(spec.Args) == 1 && spec.Args[0] == "--version" {
				return newFakeOutputProcess("agy 1.5.25\n", "", nil), nil
			}
			return newFakeACPProcess(spec.CWD, func(msg map[string]any, emit func(any)) {
				rid := msg["id"]
				switch msg["method"] {
				case "initialize":
					go emit(map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
				case "session/new":
					go emit(map[string]any{
						"jsonrpc": "2.0", "id": rid,
						"error": map[string]any{"code": -32001, "message": "AUTH_EXPIRED: please re-login"},
					})
				}
			}), nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	hostToPluginR, hostToPluginW := io.Pipe()
	pluginToHostR, pluginToHostW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveDone := make(chan struct{})
	go func() {
		_ = srv.Serve(ctx, hostToPluginR, pluginToHostW)
		_ = pluginToHostW.Close()
		close(serveDone)
	}()
	defer func() {
		cancel()
		_ = hostToPluginW.Close()
		_ = pluginToHostR.Close()
		<-serveDone
	}()

	reader := bufio.NewReader(pluginToHostR)
	var writeMu sync.Mutex
	sendEnv := func(env pluginapi.Envelope) {
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		writeMu.Lock()
		_, err = hostToPluginW.Write(append(raw, '\n'))
		writeMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}

	callPlugin := func(id string, op pluginapi.Op, body any) pluginapi.Envelope {
		rawBody, _ := json.Marshal(body)
		sendEnv(pluginapi.Envelope{
			V: pluginapi.ProtocolVersion, Kind: pluginapi.KindRequest,
			ID: id, Op: op, TimeoutMs: 5000, Body: rawBody,
		})
		for {
			env, err := pluginapi.ReadFrame(reader)
			if err != nil {
				t.Fatalf("ReadFrame(%s) failed: %v", id, err)
			}
			if env.Kind == pluginapi.KindRequest && env.Op == pluginapi.OpCapabilityRequest {
				rawData, _ := json.Marshal(map[string]any{"found": false})
				respBody, _ := json.Marshal(pluginapi.CapabilityResult{Data: rawData})
				sendEnv(pluginapi.Envelope{
					V: pluginapi.ProtocolVersion, Kind: pluginapi.KindResponse,
					ID: env.ID, OK: pluginapi.BoolPtr(true), Body: respBody,
				})
				continue
			}
			if env.Kind == pluginapi.KindResponse && env.ID == id {
				return env
			}
		}
	}

	helloEnv := callPlugin("h:1", pluginapi.OpHello, pluginapi.HelloRequest{
		PluginID:       PluginID,
		PluginVersion:  PluginVersion,
		ManifestSHA256: strings.Repeat("b", 64),
		API:            pluginapi.VersionRange{Major: 2, MinMinor: 3, MaxMinor: 3},
		Nonce:          "0123456789abcdef0123456789abcdef",
	})
	if helloEnv.Error != nil {
		t.Fatalf("hello failed: %+v", helloEnv.Error)
	}

	errEnv := callPlugin("h:2", pluginapi.OpEngineModels, pluginapi.EngineModelsRequest{
		EngineID: antigravity.EngineID,
		Force:    true,
	})
	if errEnv.Error == nil {
		t.Fatalf("expected wire error for failing Force=true engine.models, got body=%s", string(errEnv.Body))
	}
	if errEnv.Error.Code != pluginapi.CodeHandlerError {
		t.Fatalf("expected CodeHandlerError, got %+v", errEnv.Error)
	}
	if !strings.Contains(errEnv.Error.Message, "AUTH_EXPIRED") || errEnv.Error.Message == "plugin handler failed" {
		t.Fatalf("expected real diagnostic bubbled over RPC wire, got %+v", errEnv.Error)
	}
}
