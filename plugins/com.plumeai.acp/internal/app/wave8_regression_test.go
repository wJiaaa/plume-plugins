// wave8_regression_test.go 覆盖 Wave 8 总审关键缺陷回归测试：
// 1. 单飞模型发现首个等待方取消时零 Data Race 且后续等待方正常成功；
// 2. 共享进程池双并发会话 antigravity/session/child_update 严格单播隔离；
// 3. 线协议 engine.models(force=true) 探测失败原样透传真实诊断错误（绝不脱敏为 "plugin handler failed"）。
package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestDiscoverySingleflightCancelNoDataRaceAndSecondWaiterSucceeds(t *testing.T) {
	var (
		mu              sync.Mutex
		bufs            = make(map[string]*bytes.Buffer)
		seq             atomic.Int32
		discoverStarted = make(chan struct{})
		releaseDiscover = make(chan struct{})
		startOnce       sync.Once
		h               *plugintest.Harness
	)

	srv, plug, err := NewServer(Options{
		CommandsWait: 10 * time.Millisecond,
		UsageWait:    10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	emit := func(procID string, msg any) {
		raw, _ := json.Marshal(msg)
		raw = append(raw, '\n')
		_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}

	h = plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithTimeout(8*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-race", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pr-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: int(seq.Load()), ResolvedCWD: "/tmp/iso"})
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
						go func(rpcID any) {
							startOnce.Do(func() { close(discoverStarted) })
							<-releaseDiscover
							emit(req.ProcID, map[string]any{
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
				}
				return marshal(pluginsdk.ProcessWriteResult{BytesWritten: len(data)})
			case "kill":
				return marshal(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				return marshal(map[string]any{"ok": true})
			}
		}),
	)

	// 借一次空动作绑定 host，随后直接并发调用 runDiscovery 验证单飞取消竞态安全。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{SurfaceID: "init", SlotID: "init", ActionID: "noop"}); err != nil {
		t.Fatalf("TriggerUIAction bind host: %v", err)
	}
	host := plug.bridge.Host()
	if host == nil {
		t.Fatal("expected bound host")
	}

	ctxA, cancelA := context.WithCancel(context.Background())
	errChA := make(chan error, 1)
	go func() {
		_, err := plug.runDiscovery(ctxA, host, false)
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
		r, err := plug.runDiscovery(context.Background(), host, false)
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
		bufs           = make(map[string]*bytes.Buffer)
		seq            atomic.Int32
		sessionSeq     atomic.Int32
		activePrompts  = make(map[string]any)
		sharedProcID   string
		bothRegistered = make(chan struct{})
		bothOnce       sync.Once
		h              *plugintest.Harness
	)

	srv, plug, err := NewServer(Options{IdleTimeout: time.Minute})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer plug.DisposeAll()

	emit := func(procID string, msg any) {
		raw, _ := json.Marshal(msg)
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
		plugintest.WithTimeout(8*time.Second),
		plugintest.WithProcessStdioHandler(func(_ context.Context, op string, raw json.RawMessage) (json.RawMessage, error) {
			marshal := func(v any) (json.RawMessage, error) {
				b, err := json.Marshal(v)
				return b, err
			}
			switch op {
			case "resolve":
				return marshal(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-iso", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(raw, &req)
				id := fmt.Sprintf("pi-%d", seq.Add(1))
				mu.Lock()
				bufs[id] = &bytes.Buffer{}
				mu.Unlock()
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n"))})
						_ = h.EmitProcessStdioEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
				return marshal(pluginsdk.ProcessSpawnResult{ProcID: id, PID: int(seq.Load()), ResolvedCWD: workDir})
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
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
					case "session/new":
						sid := fmt.Sprintf("nat-%d", sessionSeq.Add(1))
						go emit(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"sessionId": sid}})
					case "session/prompt":
						sid, _ := params["sessionId"].(string)
						mu.Lock()
						sharedProcID = req.ProcID
						activePrompts[sid] = rid
						if len(activePrompts) == 2 {
							bothOnce.Do(func() { close(bothRegistered) })
						}
						mu.Unlock()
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
	procID := sharedProcID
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
	emit(procID, map[string]any{
		"jsonrpc": "2.0",
		"method":  "antigravity/session/child_update",
		"params": map[string]any{
			"rootSessionId": "nat-1",
			"childId":       "child-only-1",
			"label":         "Worker One",
			"status":        "completed",
			"activity":      "done-1",
		},
	})
	emit(procID, map[string]any{
		"jsonrpc": "2.0",
		"method":  "antigravity/session/child_update",
		"params": map[string]any{
			"parentSessionId": "nat-2",
			"childId":         "child-only-2",
			"label":           "Worker Two",
			"status":          "completed",
			"activity":        "done-2",
		},
	})
	emit(procID, map[string]any{
		"jsonrpc": "2.0",
		"method":  "antigravity/session/child_update",
		"params": map[string]any{
			"childId":  "child-orphan",
			"label":    "Orphan",
			"status":   "completed",
			"activity": "must-drop",
		},
	})
	for _, sid := range sids {
		emit(procID, map[string]any{
			"jsonrpc": "2.0",
			"id":      promptIDs[sid],
			"result":  map[string]any{"stopReason": "end_turn"},
		})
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

	var (
		procMu  sync.Mutex
		bufs    = make(map[string]*bytes.Buffer)
		procSeq atomic.Int32
	)
	emitProcEvent := func(ev pluginapi.ProcessStdioEvent) {
		body, _ := json.Marshal(ev)
		sendEnv(pluginapi.Envelope{
			V:    pluginapi.ProtocolVersion,
			Kind: pluginapi.KindNotify,
			Op:   pluginapi.OpProcessStdioEvent,
			Body: body,
		})
	}
	emitACP := func(procID string, msg any) {
		raw, _ := json.Marshal(msg)
		raw = append(raw, '\n')
		emitProcEvent(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}

	handleCapReq := func(env pluginapi.Envelope) {
		var capReq pluginapi.CapabilityRequest
		_ = json.Unmarshal(env.Body, &capReq)
		reply := func(data any) {
			rawData, _ := json.Marshal(data)
			body, _ := json.Marshal(pluginapi.CapabilityResult{Data: rawData})
			sendEnv(pluginapi.Envelope{
				V:    pluginapi.ProtocolVersion,
				Kind: pluginapi.KindResponse,
				ID:   env.ID,
				OK:   pluginapi.BoolPtr(true),
				Body: body,
			})
		}
		switch capReq.Capability {
		case pluginapi.CapProcessStdio:
			switch capReq.Action {
			case "resolve":
				reply(map[string]any{"found": true, "path": "/bin/agy", "fingerprint": "fp-wire", "platform": "darwin"})
			case "spawn":
				var req pluginsdk.ProcessSpawnRequest
				_ = json.Unmarshal(capReq.Payload, &req)
				id := fmt.Sprintf("pw-%d", procSeq.Add(1))
				procMu.Lock()
				bufs[id] = &bytes.Buffer{}
				procMu.Unlock()
				reply(pluginsdk.ProcessSpawnResult{ProcID: id, PID: int(procSeq.Load()), ResolvedCWD: "/tmp/iso"})
				if len(req.Args) == 1 && req.Args[0] == "--version" {
					go func() {
						emitProcEvent(pluginapi.ProcessStdioEvent{
							ProcID: id, Kind: "stdout", DataBase64: base64.StdEncoding.EncodeToString([]byte("agy 1.5.25\n")),
						})
						emitProcEvent(pluginapi.ProcessStdioEvent{ProcID: id, Kind: "exit", ExitCode: 0})
					}()
				}
			case "write":
				var req struct {
					ProcID     string `json:"procId"`
					DataBase64 string `json:"dataBase64"`
				}
				_ = json.Unmarshal(capReq.Payload, &req)
				data, _ := base64.StdEncoding.DecodeString(req.DataBase64)
				reply(pluginsdk.ProcessWriteResult{BytesWritten: len(data)})
				procMu.Lock()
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
				procMu.Unlock()
				for _, line := range lines {
					var msg map[string]any
					if json.Unmarshal(line, &msg) != nil {
						continue
					}
					rid := msg["id"]
					switch msg["method"] {
					case "initialize":
						go emitACP(req.ProcID, map[string]any{"jsonrpc": "2.0", "id": rid, "result": map[string]any{"protocolVersion": 1}})
					case "session/new":
						go emitACP(req.ProcID, map[string]any{
							"jsonrpc": "2.0",
							"id":      rid,
							"error":   map[string]any{"code": -32001, "message": "AUTH_EXPIRED: please re-login"},
						})
					}
				}
			case "kill":
				reply(pluginsdk.ProcessKillResult{OK: true, Exited: true})
			default:
				reply(map[string]any{"ok": true})
			}
		default:
			reply(map[string]any{"found": false})
		}
	}

	callPlugin := func(id string, op pluginapi.Op, body any) pluginapi.Envelope {
		rawBody, _ := json.Marshal(body)
		sendEnv(pluginapi.Envelope{
			V:         pluginapi.ProtocolVersion,
			Kind:      pluginapi.KindRequest,
			ID:        id,
			Op:        op,
			TimeoutMs: 5000,
			Body:      rawBody,
		})
		for {
			env, err := pluginapi.ReadFrame(reader)
			if err != nil {
				t.Fatalf("ReadFrame(%s) failed: %v", id, err)
			}
			if env.Kind == pluginapi.KindRequest && env.Op == pluginapi.OpCapabilityRequest {
				handleCapReq(env)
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
		API:            pluginapi.V2_2Range,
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
