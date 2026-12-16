// track_b_lifecycle_test.go 覆盖 Track B 回合取消/挂起审批/连发消息 3 竞态闭环、
// 瞬态恢复保护与 session_busy 短退避重试、异步配置合并与切模型思考档位重算、
// 回放期 _meta.isReplay / usage_update 合并 / notice 过滤、earlyUpdateBuffer 创建窗口约束及 SessionClose/Delete 能力门控。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

func TestCancelPendingPermissionUnblocksAndRejectsNewInCancelling(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
	defer rpcClient.Dispose("done", nil)

	permEntered := make(chan struct{}, 1)
	var permCalls atomic.Int32
	conn, _ := NewConnection(ConnectionOptions{
		RPC: rpcClient,
		Handlers: ConnectionHandlers{
			OnPermission: func(ctx context.Context, _ PermissionRequest) PermissionOutcome {
				permCalls.Add(1)
				select {
				case permEntered <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return PermissionOutcome{Outcome: "cancelled"}
			},
		},
	})

	permReplies := make(chan map[string]any, 4)
	var cancelSawPromptWritten atomic.Bool
	var promptSeen atomic.Bool

	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame map[string]any
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			method, _ := frame["method"].(string)
			switch method {
			case "initialize":
				id := int64(frame["id"].(float64))
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"protocolVersion":2,"info":{"name":"a","version":"2.0"},"capabilities":{"session":{}}}}`+"\n")
			case "session/prompt":
				promptSeen.Store(true)
				id := int64(frame["id"].(float64))
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{}}`+"\n")
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-cancel","update":{"sessionUpdate":"state_update","state":"running"}}}`+"\n")
				// 发送一个会阻塞人工审批的请求。
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":"p-1","method":"session/request_permission","params":{"sessionId":"s-cancel","options":[{"optionId":"allow_once","name":"Allow","kind":"allow_once"}]}}`+"\n")
			case "session/cancel":
				cancelSawPromptWritten.Store(promptSeen.Load())
				// 在 cancelling 宽限期内故意再推送一条新审批弹窗，必须直接被拒收而不触发 OnPermission。
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":"p-2","method":"session/request_permission","params":{"sessionId":"s-cancel","options":[{"optionId":"allow_once","name":"Allow","kind":"allow_once"}]}}`+"\n")
			default:
				if method == "" {
					permReplies <- frame
					// 收到 cancelling 期拒收的 p-2 回包后再推送 state=idle 收敛回合，避免抢在 p-2 入站协程前清空活跃回合。
					if strFromAny(frame["id"]) == "p-2" {
						_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-cancel","update":{"sessionUpdate":"state_update","state":"idle"}}}`+"\n")
					}
				}
			}
		}
	}()

	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	turnCtx, cancelTurn := context.WithCancel(context.Background())
	resCh := make(chan PromptResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := conn.RunPromptTurn(turnCtx, "s-cancel", []ContentBlock{{Type: ContentTypeText, Text: "go"}}, nil, 2*time.Second)
		resCh <- res
		errCh <- err
	}()

	<-permEntered
	cancelTurn()

	select {
	case res := <-resCh:
		err := <-errCh
		if err != nil || res.StopReason != "cancelled" {
			t.Fatalf("expected clean cancelled convergence, got res=%+v err=%v", res, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("RunPromptTurn deadlocked with pending permission instead of cancelling immediately")
	}

	if !cancelSawPromptWritten.Load() {
		t.Fatal("session/cancel arrived before session/prompt was written")
	}

	gotReplies := map[string]map[string]any{}
	deadline := time.After(time.Second)
	for len(gotReplies) < 2 {
		select {
		case r := <-permReplies:
			gotReplies[strFromAny(r["id"])] = r
		case <-deadline:
			t.Fatalf("expected 2 cancelled permission replies, got %+v", gotReplies)
		}
	}
	for _, pid := range []string{"p-1", "p-2"} {
		resObj, _ := gotReplies[pid]["result"].(map[string]any)
		outObj, _ := resObj["outcome"].(map[string]any)
		if outObj == nil || outObj["outcome"] != "cancelled" {
			t.Fatalf("permission %s expected cancelled outcome, got %+v", pid, gotReplies[pid])
		}
	}
	if permCalls.Load() != 1 {
		t.Fatalf("cancelling phase must reject new permission p-2 without calling OnPermission, calls=%d", permCalls.Load())
	}
}

func TestStaleIdleAfterCancelledTurnDoesNotKillNextTurn(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
	defer rpcClient.Dispose("done", nil)
	conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			switch frame.Method {
			case "initialize":
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":2,"info":{"name":"a","version":"2.0"},"capabilities":{"session":{}}}}`+"\n")
			case "session/prompt":
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{}}`+"\n")
			}
		}
	}()
	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	// 模拟 Turn 1 进入 cancelling 后未收敛即 detach。
	tr1, detach1 := conn.AttachTurnTracker("s-seq")
	tr1.MarkCancelling()
	detach1()

	// 立刻连发 Turn 2。
	tr2, detach2 := conn.AttachTurnTracker("s-seq")
	defer detach2()
	tr2.OnPromptResponse(PromptResult{}, nil)

	// Turn 1 的迟到 state_update(idle, stopReason:"cancelled") 到达：绝不可误杀 Turn 2。
	_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-seq","update":{"sessionUpdate":"state_update","state":"idle","stopReason":"cancelled"}}}`+"\n")
	time.Sleep(40 * time.Millisecond)
	if tr2.Done() {
		t.Fatal("stale idle from prior cancelled turn prematurely killed Turn 2")
	}

	// Turn 2 自身 running -> idle 正常结束。
	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-seq","update":{"sessionUpdate":"state_update","state":"running"}}}`+"\n"+
			`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-seq","update":{"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn"}}}`+"\n",
	)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := tr2.Wait(ctx)
	if err != nil || res.StopReason != "end_turn" {
		t.Fatalf("Turn 2 expected clean end_turn, got res=%+v err=%v", res, err)
	}
}

func TestEstablishSessionTransientProtectionAndBusyRetry(t *testing.T) {
	t.Run("transient_resume_error_does_not_fallback_to_session_new", func(t *testing.T) {
		proc := newPipeTestProcess()
		defer proc.Kill()
		rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
		defer rpcClient.Dispose("done", nil)
		conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

		var newCalls atomic.Int32
		go func() {
			sc := bufio.NewScanner(proc.stdinR)
			for sc.Scan() {
				var frame struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(sc.Bytes(), &frame) != nil {
					continue
				}
				switch frame.Method {
				case "initialize":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":2,"info":{"name":"a","version":"2.0"},"capabilities":{"session":{}}}}`+"\n")
				case "session/resume":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"error":{"code":-32603,"message":"HTTP 503 service unavailable"}}`+"\n")
				case "session/new":
					newCalls.Add(1)
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"sessionId":"wiped-new"}}`+"\n")
				}
			}
		}()
		if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		_, err := EstablishSession(context.Background(), conn, EstablishSessionInput{
			CWD: "/tmp",
			PrevState: &PersistedSessionState{
				NativeSessionID: "keep-old-1",
				CanonicalCWD:    enginekit.CanonicalizeWorkspacePath("/tmp"),
			},
			Timeout: 2 * time.Second,
		})
		if err == nil {
			t.Fatal("expected transient 503 error to surface instead of wiping session via session/new")
		}
		if newCalls.Load() != 0 {
			t.Fatalf("session/new must NOT be called on transient resume error, calls=%d", newCalls.Load())
		}
	})

	t.Run("session_busy_retries_and_succeeds_in_run_prompt_turn", func(t *testing.T) {
		proc := newPipeTestProcess()
		defer proc.Kill()
		rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
		defer rpcClient.Dispose("done", nil)
		conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

		var promptCalls atomic.Int32
		go func() {
			sc := bufio.NewScanner(proc.stdinR)
			for sc.Scan() {
				var frame struct {
					ID     int64  `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(sc.Bytes(), &frame) != nil {
					continue
				}
				switch frame.Method {
				case "initialize":
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":1,"agentInfo":{"name":"a","version":"1.0"},"agentCapabilities":{}}}`+"\n")
				case "session/prompt":
					if promptCalls.Add(1) == 1 {
						_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"error":{"code":-32003,"message":"Agent is already processing","data":{"reason":"session_busy"}}}`+"\n")
						continue
					}
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"stopReason":"end_turn"}}`+"\n")
				}
			}
		}()
		if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
			t.Fatalf("Initialize: %v", err)
		}
		res, err := conn.RunPromptTurn(context.Background(), "s-busy", []ContentBlock{{Type: ContentTypeText, Text: "hi"}}, nil, 2*time.Second)
		if err != nil || res.StopReason != "end_turn" || promptCalls.Load() != 2 {
			t.Fatalf("expected session_busy retry success, got res=%+v calls=%d err=%v", res, promptCalls.Load(), err)
		}
	})
}

func TestAsyncConfigMergeAndReconcileThinkingAfterModelSwitch(t *testing.T) {
	// 1. 切模型后失效思考档位重算：high 降级 medium、off 映射 none 不升格 low、无思考项跳过。
	optsNewModel := []ConfigOption{
		{ConfigID: "effort", Category: "thought_level", Type: ConfigOptionTypeSelect, CurrentValue: "low", Options: []ConfigOptionValue{
			{Value: "none"}, {Value: "low"}, {Value: "medium"},
		}},
	}
	if rec, ok := ReconcileThinkingUpdateAfterModelChange(optsNewModel, NewSelectConfigValue("thought_level", "high")); !ok || rec.ConfigID != "effort" || rec.Value != "medium" {
		t.Fatalf("expected high -> effort=medium fallback, got (%+v, %v)", rec, ok)
	}
	if rec, ok := ReconcileThinkingUpdateAfterModelChange(optsNewModel, NewSelectConfigValue("effort", "off")); !ok || rec.Value != "none" {
		t.Fatalf("expected off -> none without upgrading to low, got (%+v, %v)", rec, ok)
	}
	optsNoOff := []ConfigOption{{ConfigID: "effort", Type: ConfigOptionTypeSelect, Options: []ConfigOptionValue{{Value: "low"}, {Value: "high"}}}}
	if _, ok := ReconcileThinkingUpdateAfterModelChange(optsNoOff, NewSelectConfigValue("effort", "off")); ok {
		t.Fatal("off must NEVER upgrade to low when model has no off/none/disabled option")
	}

	// 2. 异步推送 config_option_update 与 current_mode_update 不被旧 RPC 响应覆盖。
	proc := newPipeTestProcess()
	defer proc.Kill()
	rpcClient, _ := NewRPCClient(RPCClientOptions{Process: proc})
	defer rpcClient.Dispose("done", nil)
	conn, _ := NewConnection(ConnectionOptions{RPC: rpcClient})

	var sent []string
	var mu sync.Mutex
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame struct {
				ID     int64          `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			switch frame.Method {
			case "initialize":
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":2,"info":{"name":"a","version":"2.0"},"capabilities":{"session":{}}}}`+"\n")
			case "session/set_config_option":
				cid := strFromAny(frame.Params["configId"])
				val := strFromAny(frame.Params["value"])
				mu.Lock()
				sent = append(sent, cid+"="+val)
				mu.Unlock()
				if cid == "model" {
					// 模拟在 RPC 响应前先推送更新的异步 config_option_update（新模型只支持 low/medium）。
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-cfg","update":{"sessionUpdate":"config_option_update","configOptions":[{"configId":"model","category":"model","type":"select","currentValue":"m2"},{"configId":"effort","category":"thought_level","type":"select","currentValue":"low","options":[{"value":"low"},{"value":"medium"}]}]}}}`+"\n")
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-cfg","update":{"sessionUpdate":"current_mode_update","currentModeId":"build"}}}`+"\n")
					time.Sleep(25 * time.Millisecond)
					// RPC 返回较旧的空/部分配置，不得覆盖刚才收到的异步快照。
					_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"configOptions":[{"configId":"model","category":"model","type":"select","currentValue":"m2"}]}}`+"\n")
					continue
				}
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"configOptions":[{"configId":"effort","category":"thought_level","type":"select","currentValue":"`+val+`"}]}}`+"\n")
			}
		}
	}()
	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	cur := []ConfigOption{
		{ConfigID: "mode", Category: "mode", Type: ConfigOptionTypeSelect, CurrentValue: "plan"},
		{ConfigID: "model", Category: "model", Type: ConfigOptionTypeSelect, CurrentValue: "m1"},
		{ConfigID: "effort", Category: "thought_level", Type: ConfigOptionTypeSelect, CurrentValue: "low", Options: []ConfigOptionValue{{Value: "low"}, {Value: "high"}}},
	}
	finalOpts, err := conn.ApplyConfigOptionsOrdered(context.Background(), "s-cfg", []ConfigOptionSetValue{
		NewSelectConfigValue("effort", "high"),
		NewSelectConfigValue("model", "m2"),
	}, cur, 2*time.Second)
	if err != nil {
		t.Fatalf("ApplyConfigOptionsOrdered: %v", err)
	}
	mu.Lock()
	gotSent := append([]string(nil), sent...)
	mu.Unlock()
	if strings.Join(gotSent, ",") != "model=m2,effort=medium" {
		t.Fatalf("expected model=m2 then reconciled effort=medium, got %v (final=%+v)", gotSent, finalOpts)
	}
	if conn.LatestSessionModeID("s-cfg") != "build" {
		t.Fatalf("expected async current_mode_update build, got %q", conn.LatestSessionModeID("s-cfg"))
	}
}

func TestPoolReplayMetaUsageCoalesceNoticeEarlyWindowAndCloseGate(t *testing.T) {
	proc := newPipeTestProcess()
	defer proc.Kill()

	pool, err := NewSharedServerPool(PoolOptions{
		Spawn:              func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error) { return proc, nil },
		DisableIdleTimeout: true,
	})
	if err != nil {
		t.Fatalf("NewSharedServerPool: %v", err)
	}
	defer pool.DisposeAll()

	var closeCalled atomic.Int32
	go func() {
		sc := bufio.NewScanner(proc.stdinR)
		for sc.Scan() {
			var frame struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &frame) != nil {
				continue
			}
			switch frame.Method {
			case "initialize":
				// 仅宣告 close，不宣告 delete，用于同时测试门控放行与拦截。
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{"protocolVersion":1,"agentInfo":{"name":"p","version":"1.0"},"agentCapabilities":{"sessionCapabilities":{"close":{}}}}}`+"\n")
			case "session/close":
				closeCalled.Add(1)
				_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(frame.ID)+`,"result":{}}`+"\n")
			}
		}
	}()

	entry, err := pool.Acquire(context.Background(), "prof", enginekit.ProcessSpec{Binary: "fake"})
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	var mu sync.Mutex
	var received []RawSessionUpdate
	unreg, setPhase, err := pool.PreRegisterSession("prof", "s-rep", SessionHandlers{
		OnSessionUpdate: func(u RawSessionUpdate) {
			mu.Lock()
			received = append(received, u)
			mu.Unlock()
		},
	}, SessionPhaseReplaying)
	if err != nil {
		t.Fatalf("PreRegisterSession: %v", err)
	}

	// 回放期：notice 过滤，2 条 usage_update 合并为切回 live 后仅发最新 1 条（used=200）。
	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-rep","update":{"sessionUpdate":"notice","title":"old warn"}}}`+"\n"+
			`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-rep","update":{"sessionUpdate":"usage_update","used":100,"size":1000}}}`+"\n"+
			`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-rep","update":{"sessionUpdate":"usage_update","used":200,"size":1000}}}`+"\n",
	)
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	duringReplay := len(received)
	mu.Unlock()
	if duringReplay != 0 {
		t.Fatalf("expected 0 updates emitted during replay (notice filtered, usage coalesced), got %d", duringReplay)
	}

	// 切回 live：补发合并后的 1 条 usage_update(used=200)。
	setPhase(SessionPhaseLive)
	// live 阶段带 _meta.isReplay==true 的迟到历史帧必须被丢弃，普通实时文本正常通过。
	_, _ = io.WriteString(proc.stdoutW,
		`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-rep","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"stale"},"_meta":{"isReplay":true}}}}`+"\n"+
			`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-rep","update":{"sessionUpdate":"usage_update","used":50,"size":1000,"_meta":{"isReplay":true}}}}`+"\n"+
			`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-rep","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"fresh"}}}}`+"\n",
	)
	waitCond(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(received) == 2
	}, "coalesced usage + live message delivered")
	mu.Lock()
	if intFromAny(received[0]["used"]) != 200 || received[1]["sessionUpdate"] != "agent_message_chunk" {
		t.Fatalf("unexpected live sequence after replay: %+v", received)
	}
	mu.Unlock()

	// SessionDelete 未宣告能力时必须前置拦截。
	var rpcErr *RPCError
	if err := pool.DeleteSession(context.Background(), "prof", "s-rep", time.Second); !errors.As(err, &rpcErr) || rpcErr.Code != JSONRPCMethodNotFound {
		t.Fatalf("expected capability gate -32601 on DeleteSession, got %v", err)
	}

	// SessionClose 宣告支持时放行并联动清理池状态（ActiveSessionCount 降为 0）。
	if err := entry.Conn.SessionClose(context.Background(), "s-rep", time.Second); err != nil {
		t.Fatalf("SessionClose failed: %v", err)
	}
	if closeCalled.Load() != 1 || pool.ActiveSessionCount("prof") != 0 {
		t.Fatalf("SessionClose must clean pool slot: closeCalled=%d active=%d", closeCalled.Load(), pool.ActiveSessionCount("prof"))
	}
	unreg()

	// 已关闭会话无创建窗口时，残余尾帧绝不可进入 earlyUpdateBuffer 污染下次重注册。
	_, _ = io.WriteString(proc.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-rep","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ghost"}}}}`+"\n")
	time.Sleep(35 * time.Millisecond)
	var ghostCount atomic.Int32
	unreg2, err := pool.RegisterSession("prof", "s-rep", SessionHandlers{
		OnSessionUpdate: func(_ RawSessionUpdate) { ghostCount.Add(1) },
	})
	if err != nil {
		t.Fatalf("re-register s-rep: %v", err)
	}
	defer unreg2()
	time.Sleep(35 * time.Millisecond)
	if ghostCount.Load() != 0 {
		t.Fatalf("stale update from closed session leaked through earlyUpdateBuffer: count=%d", ghostCount.Load())
	}
}

type syncReplyStdinWriter struct {
	onFrame func(method string, id int64)
}

func (w *syncReplyStdinWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSpace(string(p)), "\n") {
		var frame struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal([]byte(line), &frame) == nil && w.onFrame != nil {
			w.onFrame(frame.Method, frame.ID)
		}
	}
	return len(p), nil
}

func (w *syncReplyStdinWriter) Close() error { return nil }

type syncReplyPipeProcess struct {
	*pipeTestProcess
	stdin *syncReplyStdinWriter
}

func (p *syncReplyPipeProcess) Stdin() io.WriteCloser { return p.stdin }

func newSyncReplyV2Conn(t *testing.T, handlers ConnectionHandlers, onFrame func(base *pipeTestProcess, method string, id int64)) *Connection {
	t.Helper()
	base := newPipeTestProcess()
	t.Cleanup(func() { _ = base.Kill() })
	proc := &syncReplyPipeProcess{pipeTestProcess: base}
	proc.stdin = &syncReplyStdinWriter{
		onFrame: func(method string, id int64) {
			if method == "initialize" {
				_, _ = io.WriteString(base.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{"protocolVersion":2,"info":{"name":"sync","version":"2.0"},"capabilities":{"session":{}}}}`+"\n")
				return
			}
			onFrame(base, method, id)
		},
	}
	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	t.Cleanup(func() { rpcClient.Dispose("done", nil) })
	conn, err := NewConnection(ConnectionOptions{RPC: rpcClient, Handlers: handlers})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}
	if _, err := conn.Initialize(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return conn
}

func TestRunPromptTurnV2FastSyncIdleBeforeWriteReturns(t *testing.T) {
	t.Run("idle_and_ack_arrive_synchronously_inside_stdin_write", func(t *testing.T) {
		idleObserved := make(chan struct{})
		var idleOnce sync.Once
		conn := newSyncReplyV2Conn(t, ConnectionHandlers{
			OnSessionUpdate: func(_ string, upd RawSessionUpdate) {
				if su, ok := ExtractStateUpdate(upd); ok && su.State == SessionStateIdle {
					idleOnce.Do(func() { close(idleObserved) })
				}
			},
		}, func(base *pipeTestProcess, method string, id int64) {
			if method != "session/prompt" {
				return
			}
			// 在 Stdin().Write 返回前同步回发 state_update(idle)，并等待 Connection 读循环先消费完该通知再返回 Write。
			_, _ = io.WriteString(base.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-fast","update":{"sessionUpdate":"state_update","state":"idle","stopReason":"end_turn"}}}`+"\n")
			select {
			case <-idleObserved:
			case <-time.After(time.Second):
			}
			_, _ = io.WriteString(base.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{}}`+"\n")
		})

		turnCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		res, err := conn.RunPromptTurn(turnCtx, "s-fast", []ContentBlock{{Type: ContentTypeText, Text: "ping"}}, nil, 2*time.Second)
		if err != nil || res.StopReason != "end_turn" {
			t.Fatalf("fast v2 turn must not drop sync idle before Write returns: res=%+v err=%v", res, err)
		}
	})

	t.Run("session_cancel_still_waits_for_prompt_write_completion", func(t *testing.T) {
		promptEnteredWrite := make(chan struct{})
		releasePromptWrite := make(chan struct{})
		var mu sync.Mutex
		var writeOrder []string

		conn := newSyncReplyV2Conn(t, ConnectionHandlers{}, func(base *pipeTestProcess, method string, id int64) {
			switch method {
			case "session/prompt":
				close(promptEnteredWrite)
				<-releasePromptWrite
				mu.Lock()
				writeOrder = append(writeOrder, "prompt_done")
				mu.Unlock()
				_, _ = io.WriteString(base.stdoutW, `{"jsonrpc":"2.0","id":`+jsonID(id)+`,"result":{}}`+"\n")
			case "session/cancel":
				mu.Lock()
				writeOrder = append(writeOrder, "cancel")
				mu.Unlock()
				_, _ = io.WriteString(base.stdoutW, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-ord","update":{"sessionUpdate":"state_update","state":"idle","stopReason":"cancelled"}}}`+"\n")
			}
		})

		turnCtx, cancelTurn := context.WithCancel(context.Background())
		doneCh := make(chan PromptResult, 1)
		errCh := make(chan error, 1)
		go func() {
			res, err := conn.RunPromptTurn(turnCtx, "s-ord", []ContentBlock{{Type: ContentTypeText, Text: "go"}}, nil, 2*time.Second)
			doneCh <- res
			errCh <- err
		}()

		<-promptEnteredWrite
		cancelTurn()
		time.Sleep(30 * time.Millisecond)
		close(releasePromptWrite)

		select {
		case res := <-doneCh:
			if err := <-errCh; err != nil || res.StopReason != "cancelled" {
				t.Fatalf("expected cancelled turn, got res=%+v err=%v", res, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for cancelled turn convergence")
		}
		mu.Lock()
		gotOrder := strings.Join(writeOrder, ",")
		mu.Unlock()
		if gotOrder != "prompt_done,cancel" {
			t.Fatalf("expected prompt_done before cancel, got %q", gotOrder)
		}
	})
}
