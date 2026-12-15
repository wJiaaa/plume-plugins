// host_test.go 验证共享 codex app-server 宿主池参数安全过滤、单飞启动、sqlite 重试、血缘隔离与配额合并。
package host

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

type mockExitError struct {
	code   int
	signal string
}

func (e mockExitError) Error() string  { return fmt.Sprintf("exit code=%d signal=%s", e.code, e.signal) }
func (e mockExitError) ExitCode() int  { return e.code }
func (e mockExitError) Signal() string { return e.signal }

type mockDirectProcess struct {
	id      string
	pid     int
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter

	exitOnce sync.Once
	exitCh   chan struct{}
	exitErr  error
}

func newMockDirectProcess(id string, pid int, onWrite func(p *mockDirectProcess, line []byte)) *mockDirectProcess {
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	p := &mockDirectProcess{
		id:      id,
		pid:     pid,
		stdinR:  stdinR,
		stdinW:  stdinW,
		stdoutR: stdoutR,
		stdoutW: stdoutW,
		stderrR: stderrR,
		stderrW: stderrW,
		exitCh:  make(chan struct{}),
	}
	go func() {
		defer func() { _ = stdinR.Close() }()
		sc := bufio.NewScanner(stdinR)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			if onWrite != nil {
				onWrite(p, append([]byte(nil), sc.Bytes()...))
			}
		}
	}()
	return p
}

func (p *mockDirectProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *mockDirectProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *mockDirectProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *mockDirectProcess) PID() int              { return p.pid }
func (p *mockDirectProcess) ResolvedCWD() string   { return "/tmp/isolated" }
func (p *mockDirectProcess) TempDir() string       { return "" }
func (p *mockDirectProcess) Wait() error {
	<-p.exitCh
	return p.exitErr
}
func (p *mockDirectProcess) CloseStdin() error { return p.stdinW.Close() }
func (p *mockDirectProcess) Terminate(time.Duration) error {
	p.finish(nil)
	return nil
}
func (p *mockDirectProcess) Kill() error {
	p.finish(mockExitError{code: -1, signal: "SIGKILL"})
	return nil
}

func (p *mockDirectProcess) emitJSON(obj any) {
	raw, _ := json.Marshal(obj)
	_, _ = p.stdoutW.Write(append(raw, '\n'))
}

func (p *mockDirectProcess) emitStderr(text string) {
	_, _ = p.stderrW.Write([]byte(text))
}

func (p *mockDirectProcess) finish(err error) {
	p.exitOnce.Do(func() {
		p.exitErr = err
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinW.Close()
		close(p.exitCh)
	})
}

type mockHostSpawner struct {
	mu         sync.Mutex
	spawnCalls []enginekit.ProcessSpec
	procs      []*mockDirectProcess
	onSpawn    func(p *mockDirectProcess, spec enginekit.ProcessSpec)
	onWrite    func(p *mockDirectProcess, line []byte)
}

func newMockHostSpawner() *mockHostSpawner { return &mockHostSpawner{} }

func (m *mockHostSpawner) Spawn(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
	m.mu.Lock()
	idx := len(m.procs) + 1
	id := fmt.Sprintf("proc-%d", idx)
	pid := 1000 + idx
	onWrite := m.onWrite
	onSpawn := m.onSpawn
	p := newMockDirectProcess(id, pid, onWrite)
	m.spawnCalls = append(m.spawnCalls, spec)
	m.procs = append(m.procs, p)
	m.mu.Unlock()
	if onSpawn != nil {
		onSpawn(p, spec)
	}
	return p, nil
}

func (m *mockHostSpawner) latestProc() *mockDirectProcess {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.procs) == 0 {
		return nil
	}
	return m.procs[len(m.procs)-1]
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
	spawner := newMockHostSpawner()
	var attempts atomic.Int32

	spawner.onWrite = func(p *mockDirectProcess, data []byte) {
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
					p.emitStderr("failed to initialize sqlite state runtime: locked")
					p.finish(mockExitError{code: 1})
				}()
				return
			}
			go p.emitJSON(map[string]any{
				"id":     frame["id"],
				"result": map[string]any{"userAgent": "codex/0.155.0", "codexHome": "/tmp/codex"},
			})
		}
	}

	var rlMu sync.Mutex
	var lastRL *protocol.AccountRateLimitSnapshot
	rlUpdated := make(chan struct{}, 4)
	h := New(Options{
		Spawn: spawner.Spawn,
		GetSettings: func(context.Context) (protocol.PluginSettings, error) {
			return protocol.PluginSettings{ExtraArgs: []string{"--profile", "dev", "--yolo"}}, nil
		},
		DisableIdleTimeout: true,
		OnRateLimitsUpdate: func(s *protocol.AccountRateLimitSnapshot) {
			rlMu.Lock()
			lastRL = s
			rlMu.Unlock()
			select {
			case rlUpdated <- struct{}{}:
			default:
			}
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

	spawner.mu.Lock()
	spec := spawner.spawnCalls[1]
	spawner.mu.Unlock()
	if spec.CWD != "" || len(spec.SearchHints) == 0 {
		t.Fatalf("expected empty isolated CWD and non-empty SearchHints, got cwd=%q hints=%d", spec.CWD, len(spec.SearchHints))
	}
	wantArgs := []string{"app-server", "-c", "thread_unload_delay_secs=0", "--profile", "dev"}
	if !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("unexpected spawn args: got %v want %v", spec.Args, wantArgs)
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

	proc := spawner.latestProc()
	proc.emitJSON(map[string]any{
		"method": "thread/started",
		"params": map[string]any{
			"thread": map[string]any{
				"id":     "child-thr",
				"source": map[string]any{"subAgent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": "root-thr"}}},
			},
		},
	})
	// 子线程的普通 delta 应被隔离丢弃。
	proc.emitJSON(map[string]any{
		"method": "item/agentMessage/delta",
		"params": map[string]any{"threadId": "child-thr", "delta": "secret child"},
	})
	// 子线程的审批请求应回流至主线程。
	proc.emitJSON(map[string]any{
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
	proc.emitJSON(map[string]any{
		"method": "account/rateLimits/updated",
		"params": map[string]any{"rateLimits": map[string]any{"planType": "pro", "primary": map[string]any{"usedPercent": 20}}},
	})
	proc.emitJSON(map[string]any{
		"method": "account/rateLimits/updated",
		"params": map[string]any{"rateLimits": map[string]any{"secondary": map[string]any{"usedPercent": 50}}},
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rlMu.Lock()
		snap := lastRL
		rlMu.Unlock()
		if snap != nil && snap.PlanType != nil && *snap.PlanType == "pro" && snap.Primary != nil && snap.Secondary != nil {
			return
		}
		select {
		case <-rlUpdated:
		case <-time.After(10 * time.Millisecond):
		}
	}
	rlMu.Lock()
	snap := lastRL
	rlMu.Unlock()
	t.Fatalf("expected sparse rate limit merge to preserve planType & primary: %+v", snap)
}
