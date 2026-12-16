// write_cancel_test.go 验证 Phase 2 写门闩可取消性、stdin 阻塞时的两阶段快速取消（不等满 15s 宽限）、
// 主动关闭 stdin 唤醒泄漏写协程、并发取消至多发一次 session/cancel，以及健康写下的宽限超时区分。
package acpkit

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockedStdinWriter 模拟子进程停止读取 stdin 后的永久阻塞写入，直到 Close 被调用才立刻返回错误。
type blockedStdinWriter struct {
	mu       sync.Mutex
	blocking bool
	closed   bool
	unblock  chan struct{}
	entered  chan struct{}
	writes   []string
	onWrite  func(line string)
}

func newBlockedStdinWriter() *blockedStdinWriter {
	return &blockedStdinWriter{
		unblock: make(chan struct{}),
		entered: make(chan struct{}, 8),
	}
}

func (w *blockedStdinWriter) SetBlocking(b bool) {
	w.mu.Lock()
	w.blocking = b
	w.mu.Unlock()
}

func (w *blockedStdinWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	blocking := w.blocking
	unblock := w.unblock
	cb := w.onWrite
	w.mu.Unlock()

	if blocking {
		select {
		case w.entered <- struct{}{}:
		default:
		}
		<-unblock
		return 0, io.ErrClosedPipe
	}
	line := string(p)
	w.mu.Lock()
	w.writes = append(w.writes, line)
	w.mu.Unlock()
	if cb != nil {
		cb(line)
	}
	return len(p), nil
}

func (w *blockedStdinWriter) Close() error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.unblock)
	}
	w.mu.Unlock()
	return nil
}

type blockedStdinProc struct {
	stdin  *blockedStdinWriter
	outR   *io.PipeReader
	outW   *io.PipeWriter
	doneCh chan struct{}
	once   sync.Once
}

func newBlockedStdinProc() *blockedStdinProc {
	outR, outW := io.Pipe()
	return &blockedStdinProc{
		stdin:  newBlockedStdinWriter(),
		outR:   outR,
		outW:   outW,
		doneCh: make(chan struct{}),
	}
}

func (p *blockedStdinProc) PID() int                        { return 4242 }
func (p *blockedStdinProc) ResolvedCWD() string             { return "" }
func (p *blockedStdinProc) TempDir() string                 { return "" }
func (p *blockedStdinProc) Stdin() io.WriteCloser           { return p.stdin }
func (p *blockedStdinProc) Stdout() io.ReadCloser           { return p.outR }
func (p *blockedStdinProc) Stderr() io.ReadCloser           { return nil }
func (p *blockedStdinProc) CloseStdin() error               { return p.stdin.Close() }
func (p *blockedStdinProc) Wait() error                     { <-p.doneCh; return nil }
func (p *blockedStdinProc) Kill() error                     { p.finish(); return nil }
func (p *blockedStdinProc) Terminate(_ time.Duration) error { p.finish(); return nil }
func (p *blockedStdinProc) finish() {
	p.once.Do(func() {
		_ = p.stdin.Close()
		_ = p.outW.Close()
		close(p.doneCh)
	})
}

func TestCancelWithGraceFailsFastWhenStdinWriteBlocked(t *testing.T) {
	cancelWriteTimeoutMu.Lock()
	prev := cancelWriteTimeout
	cancelWriteTimeout = 120 * time.Millisecond
	cancelWriteTimeoutMu.Unlock()
	defer func() {
		cancelWriteTimeoutMu.Lock()
		cancelWriteTimeout = prev
		cancelWriteTimeoutMu.Unlock()
	}()

	proc := newBlockedStdinProc()
	defer proc.finish()

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	conn, err := NewConnection(ConnectionOptions{RPC: rpcClient})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}

	// 让出站 session/prompt 卡死在 stdin.Write 上，模拟子进程不再排空管道。
	proc.stdin.SetBlocking(true)

	promptCtx, promptCancel := context.WithCancel(context.Background())
	defer promptCancel()
	turnDone := make(chan struct{})
	go func() {
		defer close(turnDone)
		_, _ = conn.RunPromptTurn(promptCtx, "sess-blocked", []ContentBlock{{Type: ContentTypeText, Text: "huge payload"}}, nil, 0)
	}()

	select {
	case <-proc.stdin.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for session/prompt to enter blocked stdin.Write")
	}

	// 验证 WriteState 可无阻塞观测到在途写状态。
	ws := conn.WriteState()
	if !ws.InFlight || ws.Method != "session/prompt" || ws.Bytes == 0 {
		t.Fatalf("expected WriteState InFlight for session/prompt, got %+v", ws)
	}

	// 用户点击 Stop：CancelWithGrace 必须在短于 15s 宽限的写超时内快速返回 CancelOutcomeWriteBlocked 并唤醒写协程。
	start := time.Now()
	promptCancel()
	res := conn.CancelWithGrace(context.Background(), "sess-blocked", turnDone, 5*time.Second)
	elapsed := time.Since(start)

	if res.Kind != CancelOutcomeWriteBlocked {
		t.Fatalf("expected CancelOutcomeWriteBlocked, got %+v", res)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("expected fast fail-closed cancel well below 5s grace, took %v", elapsed)
	}
	if !conn.IsClosed() {
		t.Fatal("expected wedged connection to be disposed after write-blocked cancel")
	}
	info, ok := conn.CloseInfo()
	if !ok || (info.Reason != CloseReasonCancelWriteTimeout && info.Reason != CloseReasonPromptWriteTimeout) {
		t.Fatalf("expected write timeout close reason, got ok=%v info=%+v", ok, info)
	}
	select {
	case <-turnDone:
	case <-time.After(2 * time.Second):
		t.Fatal("RunPromptTurn goroutine remained leaked after stdin CloseStdin")
	}
}

func TestCancelWithGraceDeduplicatesCancelAndDistinguishesGraceTimeout(t *testing.T) {
	cancelWriteTimeoutMu.Lock()
	prev := cancelWriteTimeout
	cancelWriteTimeout = 300 * time.Millisecond
	cancelWriteTimeoutMu.Unlock()
	defer func() {
		cancelWriteTimeoutMu.Lock()
		cancelWriteTimeout = prev
		cancelWriteTimeoutMu.Unlock()
	}()

	proc := newBlockedStdinProc()
	defer proc.finish()

	var cancelCount atomic.Int32
	promptReceived := make(chan struct{}, 1)
	proc.stdin.onWrite = func(line string) {
		scanner := bufio.NewScanner(strings.NewReader(line))
		for scanner.Scan() {
			var env struct {
				Method string `json:"method"`
			}
			if json.Unmarshal([]byte(scanner.Text()), &env) == nil {
				switch env.Method {
				case "session/prompt":
					select {
					case promptReceived <- struct{}{}:
					default:
					}
				case "session/cancel":
					cancelCount.Add(1)
				}
			}
		}
	}

	rpcClient, err := NewRPCClient(RPCClientOptions{Process: proc})
	if err != nil {
		t.Fatalf("NewRPCClient: %v", err)
	}
	conn, err := NewConnection(ConnectionOptions{RPC: rpcClient})
	if err != nil {
		t.Fatalf("NewConnection: %v", err)
	}

	promptCtx, promptCancel := context.WithCancel(context.Background())
	turnDone := make(chan struct{})
	go func() {
		defer close(turnDone)
		_, _ = conn.RunPromptTurn(promptCtx, "sess-hang", []ContentBlock{{Type: ContentTypeText, Text: "hi"}}, nil, 0)
	}()

	select {
	case <-promptReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("expected session/prompt frame")
	}

	// 并发触发 promptCancel 与 CancelWithGrace：stdin 写入健康但远端永不回包，
	// 应至多发一次 session/cancel，且以 CancelOutcomeGraceTimeout（而非 WriteBlocked）退出。
	promptCancel()
	res := conn.CancelWithGrace(context.Background(), "sess-hang", turnDone, 200*time.Millisecond)
	if res.Kind != CancelOutcomeGraceTimeout {
		t.Fatalf("expected CancelOutcomeGraceTimeout when cancel delivered but peer silent, got %+v", res)
	}
	if got := cancelCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 session/cancel frame across concurrent cancel paths, got %d", got)
	}
	conn.Dispose(CloseReasonCancelGraceTimeout, context.DeadlineExceeded)
	select {
	case <-turnDone:
	case <-time.After(2 * time.Second):
		t.Fatal("turnDone did not exit after dispose")
	}
}
