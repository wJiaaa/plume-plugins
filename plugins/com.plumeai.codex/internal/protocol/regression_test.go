// regression_test.go 覆盖 P0-5、P1-10 与 P2 协议传输层原生管道修复的定向回归测试。
package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type gatedFailWriter struct {
	gate        chan struct{}
	partialFail bool
	closed      bool
	mu          sync.Mutex
}

func (w *gatedFailWriter) Write(p []byte) (int, error) {
	if w.gate != nil {
		<-w.gate
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, io.ErrClosedPipe
	}
	if w.partialFail {
		if len(p) > 4 {
			return 4, errors.New("broken pipe mid-frame")
		}
		return 0, errors.New("broken pipe")
	}
	return len(p), nil
}

func (w *gatedFailWriter) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	return nil
}

func TestAsyncServerResponseErrorDoesNotBlockReader(t *testing.T) {
	gate := make(chan struct{})
	proc := newFakePipeProcess(nil)
	proc.stdinW = &gatedFailWriter{gate: gate}
	defer func() {
		close(gate)
		proc.finish(nil)
	}()

	notifCh := make(chan string, 1)
	client := NewClient(ClientOptions{
		Process:      proc,
		MaxLineBytes: 128,
		// OnServerRequest 为 nil，触发异步 sendServerResponseError。
		OnNotification: func(method string, _ map[string]any) {
			notifCh <- method
		},
	})
	defer client.Close(nil)

	proc.writeStdout([]byte(`{"id":"r1","method":"unknown/req"}` + "\n"))
	oversized := `{"id":"r2","method":"item/commandExecution/requestApproval","params":{"blob":"` + strings.Repeat("a", 300) + `"}}` + "\n"
	proc.writeStdout([]byte(oversized))
	proc.writeStdout([]byte(`{"method":"after/error","params":{}}` + "\n"))

	select {
	case m := <-notifCh:
		if m != "after/error" {
			t.Fatalf("expected after/error notification, got %q", m)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("sendServerResponseError blocked native stdout reader loop")
	}
}

func TestPartialWriteFailureClosesClient(t *testing.T) {
	proc := newFakePipeProcess(nil)
	proc.stdinW = &gatedFailWriter{partialFail: true}
	defer proc.finish(nil)

	client := NewClient(ClientOptions{Process: proc})
	defer client.Close(nil)

	_, err := client.Request(context.Background(), "big/write", map[string]any{"blob": strings.Repeat("x", 1024)}, 2*time.Second)
	if err == nil {
		t.Fatal("expected error on partial stdin write failure")
	}
	if !client.IsClosed() {
		t.Fatal("expected client to close immediately after partial write failure")
	}
}

func TestEOFOversizedFlushAndSignalExit(t *testing.T) {
	// 验证无尾部换行符的超限行在进程退出时仍刷出，且带 signal 退出时 HasExitCode=false。
	proc := newFakePipeProcess(nil)
	oversizedCh := make(chan OversizedNotification, 1)
	exitCh := make(chan *ProcessExitError, 1)
	c2 := NewClient(ClientOptions{
		Process:                 proc,
		MaxLineBytes:            128,
		OnOversizedNotification: func(ev OversizedNotification) { oversizedCh <- ev },
		OnExit:                  func(err *ProcessExitError) { exitCh <- err },
	})
	defer c2.Close(nil)

	noNewline := `{"method":"turn/completed","params":{"threadId":"t1","turn":{"id":"turn-eof","status":"failed","error":{"message":"boom","codexErrorInfo":"rateLimitExceeded"},"blob":"` + strings.Repeat("z", 300) + `"}}}`
	proc.writeStdout([]byte(noNewline))
	proc.finish(fakeExitError{code: -1, signal: "SIGTERM"})

	select {
	case ev := <-oversizedCh:
		if ev.Method != "turn/completed" || ev.TurnID != "turn-eof" {
			t.Fatalf("unexpected EOF oversized notification: %+v", ev)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("expected overflowing line to flush on exit without trailing newline")
	}
	select {
	case exitErr := <-exitCh:
		if exitErr.HasExitCode || exitErr.Signal != "SIGTERM" {
			t.Fatalf("expected HasExitCode=false on SIGTERM exit, got %+v", exitErr)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for exit error")
	}
}

func TestPeekOversizedTightRegexAndTurnErrorExtraction(t *testing.T) {
	// 消息体末尾的嵌套 "method":"POST" 不应被误判为顶层 method。
	nestedBody := `{"id":7,"params":{"payload":"` + strings.Repeat("a", 5000) + `","http":{"method":"POST"}}}`
	peekResp := PeekOversizedEnvelope(nestedBody)
	if peekResp.Method != "" {
		t.Fatalf("nested body method must not be parsed as top-level method, got %q", peekResp.Method)
	}

	// 超长 turn/completed 尾部的 turn.error 对象须完整提取。
	line := `{"method":"turn/completed","params":{"threadId":"thr-9","blob":"` + strings.Repeat("x", 5000) + `","turn":{"id":"turn-9","status":"failed","error":{"message":"quota hit","codexErrorInfo":"usageLimitExceeded","additionalDetails":"reset at 10:00"}}}}`
	peek := PeekOversizedEnvelope(line)
	if peek.Method != "turn/completed" || peek.TurnID != "turn-9" {
		t.Fatalf("unexpected peek envelope: %+v", peek)
	}
	errObj, ok := peek.Turn["error"].(map[string]any)
	if !ok || errObj["message"] != "quota hit" || errObj["codexErrorInfo"] != "usageLimitExceeded" {
		raw, _ := json.Marshal(peek.Turn)
		t.Fatalf("expected turn.error extracted from oversized turn/completed, got %s", string(raw))
	}
}
