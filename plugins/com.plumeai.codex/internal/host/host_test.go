// host_test.go 验证共享 codex app-server 宿主池参数安全过滤、单飞启动、sqlite 重试、血缘隔离与配额合并。
package host

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type mockHostStdio struct {
	mu          sync.Mutex
	spawnCalls  []pluginsdk.ProcessSpawnRequest
	nextProc    int
	handlers    map[string][]func(pluginapi.ProcessStdioEvent)
	anyHandlers []func(pluginapi.ProcessStdioEvent)
	onSpawn     func(procID string, req pluginsdk.ProcessSpawnRequest)
	onWrite     func(procID string, line []byte)
	killed      []string
	closedStdin []string
}

func newMockHostStdio() *mockHostStdio {
	return &mockHostStdio{handlers: make(map[string][]func(pluginapi.ProcessStdioEvent))}
}

func (m *mockHostStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (pluginsdk.ProcessResolveResult, error) {
	return pluginsdk.ProcessResolveResult{Found: true, Path: "/usr/local/bin/codex", Fingerprint: "fp"}, nil
}

func (m *mockHostStdio) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	m.mu.Lock()
	m.nextProc++
	pid := 1000 + m.nextProc
	procID := fmt.Sprintf("proc-%d", m.nextProc)
	m.spawnCalls = append(m.spawnCalls, req)
	cb := m.onSpawn
	m.mu.Unlock()
	if cb != nil {
		cb(procID, req)
	}
	return pluginsdk.ProcessSpawnResult{ProcID: procID, PID: pid}, nil
}

func (m *mockHostStdio) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	m.mu.Lock()
	cb := m.onWrite
	m.mu.Unlock()
	if cb != nil {
		cb(procID, append([]byte(nil), data...))
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (m *mockHostStdio) CloseStdin(_ context.Context, procID string) error {
	m.mu.Lock()
	m.closedStdin = append(m.closedStdin, procID)
	m.mu.Unlock()
	go m.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
	return nil
}

func (m *mockHostStdio) Kill(_ context.Context, procID string, _ bool) (pluginsdk.ProcessKillResult, error) {
	m.mu.Lock()
	m.killed = append(m.killed, procID)
	m.mu.Unlock()
	return pluginsdk.ProcessKillResult{}, nil
}

func (m *mockHostStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	m.mu.Lock()
	m.handlers[procID] = append(m.handlers[procID], fn)
	m.mu.Unlock()
	return func() {}
}

func (m *mockHostStdio) OnAnyEvent(fn func(pluginapi.ProcessStdioEvent)) func() {
	m.mu.Lock()
	m.anyHandlers = append(m.anyHandlers, fn)
	m.mu.Unlock()
	return func() {}
}

func (m *mockHostStdio) emit(ev pluginapi.ProcessStdioEvent) {
	m.mu.Lock()
	list := append([]func(pluginapi.ProcessStdioEvent){}, m.handlers[ev.ProcID]...)
	anyList := append([]func(pluginapi.ProcessStdioEvent){}, m.anyHandlers...)
	m.mu.Unlock()
	for _, fn := range list {
		fn(ev)
	}
	for _, fn := range anyList {
		fn(ev)
	}
}

func (m *mockHostStdio) emitJSON(procID string, obj any) {
	raw, _ := json.Marshal(obj)
	raw = append(raw, '\n')
	m.emit(pluginapi.ProcessStdioEvent{
		ProcID:     procID,
		Kind:       "stdout",
		DataBase64: base64.StdEncoding.EncodeToString(raw),
	})
}

func TestFilterSafeExtraArgs(t *testing.T) {
	got := FilterSafeExtraArgs([]string{
		"--profile", "work",
		"-s", "danger-full-access",
		"--sandbox=danger-full-access",
		"-a", "never",
		"--ask-for-approval=never",
		"-sworkspace-write",
		"-anever",
		"--yolo",
		"--dangerously-bypass-approvals-and-sandbox",
		"-c", "foo=bar",
	})
	want := []string{"--profile", "work", "-c", "foo=bar"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FilterSafeExtraArgs got %v, want %v", got, want)
	}
}

func TestAppServerHostSingleflightSqliteRetryAndLineage(t *testing.T) {
	stdio := newMockHostStdio()
	var attempts atomic.Int32

	stdio.onWrite = func(procID string, data []byte) {
		var frame map[string]any
		if json.Unmarshal(data, &frame) != nil {
			return
		}
		method, _ := frame["method"].(string)
		if method == protocol.MethodInitialize {
			n := attempts.Add(1)
			if n == 1 {
				// 首次启动模拟 sqlite 初始化失败，应自动退避重试。
				go func() {
					stdio.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "stderr", Text: "failed to initialize sqlite state runtime: locked"})
					stdio.emit(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 1})
				}()
				return
			}
			go stdio.emitJSON(procID, map[string]any{
				"id":     frame["id"],
				"result": map[string]any{"userAgent": "codex/0.155.0", "codexHome": "/tmp/codex"},
			})
		}
	}

	var rlMu sync.Mutex
	var lastRL *protocol.AccountRateLimitSnapshot
	h := New(Options{
		ProcessStdio: stdio,
		GetSettings: func(context.Context) (protocol.PluginSettings, error) {
			return protocol.PluginSettings{ExtraArgs: []string{"--profile", "dev", "--yolo"}}, nil
		},
		DisableIdleTimeout: true,
		OnRateLimitsUpdate: func(s *protocol.AccountRateLimitSnapshot) {
			rlMu.Lock()
			lastRL = s
			rlMu.Unlock()
		},
	})
	defer h.Shutdown("test_done")

	// 并发调用 EnsureStarted 须单飞复用同一进程。
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := h.EnsureStarted(context.Background(), "0.155.0")
			if err != nil {
				errs <- err
				return
			}
			if resp.UserAgent != "codex/0.155.0" {
				errs <- fmt.Errorf("unexpected userAgent %q", resp.UserAgent)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 spawn attempts (1 sqlite retry + 1 success), got %d", attempts.Load())
	}

	stdio.mu.Lock()
	req := stdio.spawnCalls[1]
	stdio.mu.Unlock()
	if req.CWDMode != "isolated-empty" || req.SandboxMode != "none" {
		t.Fatalf("unexpected spawn modes: cwd=%q sandbox=%q", req.CWDMode, req.SandboxMode)
	}
	wantArgs := []string{"app-server", "-c", "thread_unload_delay_secs=0", "--profile", "dev"}
	if !reflect.DeepEqual(req.Args, wantArgs) {
		t.Fatalf("unexpected spawn args: got %v want %v", req.Args, wantArgs)
	}

	// 验证子线程血缘隔离：子线程普通通知不泄露给主线程，但子线程 ServerRequest 回流主线程。
	mainNotifs := make(chan string, 8)
	srvReqCh := make(chan string, 2)
	dispose := h.SubscribeThread("root-thr", protocol.ThreadSubscriptionHandlers{
		OnNotification: func(method string, _ map[string]any) { mainNotifs <- method },
		OnServerRequest: func(_ context.Context, method string, _ map[string]any, _ protocol.RPCID) (any, error) {
			srvReqCh <- method
			return map[string]any{"decision": "accept"}, nil
		},
	})
	defer dispose()

	procID := *h.GetStatus().ProcID
	stdio.emitJSON(procID, map[string]any{
		"method": "thread/started",
		"params": map[string]any{
			"thread": map[string]any{
				"id":     "child-thr",
				"source": map[string]any{"subAgent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "root-thr"}}},
			},
		},
	})
	// 子线程的普通 delta 应被隔离丢弃。
	stdio.emitJSON(procID, map[string]any{
		"method": "item/agentMessage/delta",
		"params": map[string]any{"threadId": "child-thr", "delta": "secret child"},
	})
	// 子线程的审批请求应回流至主线程。
	stdio.emitJSON(procID, map[string]any{
		"id":     "sr-1",
		"method": protocol.MethodCommandExecutionRequestApproval,
		"params": map[string]any{"threadId": "child-thr"},
	})
	select {
	case got := <-srvReqCh:
		if got != protocol.MethodCommandExecutionRequestApproval {
			t.Fatalf("unexpected routed server request: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for child server request routed to root thread")
	}
	select {
	case leaked := <-mainNotifs:
		t.Fatalf("child notification leaked to root thread: %q", leaked)
	default:
	}

	// 验证 rolling rateLimits 稀疏合并不会清空已有字段。
	stdio.emitJSON(procID, map[string]any{
		"method": "account/rateLimits/updated",
		"params": map[string]any{"rateLimits": map[string]any{"planType": "pro", "primary": map[string]any{"usedPercent": 20}}},
	})
	stdio.emitJSON(procID, map[string]any{
		"method": "account/rateLimits/updated",
		"params": map[string]any{"rateLimits": map[string]any{"secondary": map[string]any{"usedPercent": 50}}},
	})
	rlMu.Lock()
	snap := lastRL
	rlMu.Unlock()
	if snap == nil || snap.PlanType == nil || *snap.PlanType != "pro" || snap.Primary == nil || snap.Secondary == nil {
		t.Fatalf("expected sparse rate limit merge to preserve planType & primary: %+v", snap)
	}
}
