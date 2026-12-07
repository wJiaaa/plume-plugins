// regression_test.go 覆盖 P0-5、P1-10 与 P2 协议传输层修复的定向回归测试。
package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type chunkFailStdio struct {
	*fakeStdio
	failOnWrite int32
	writeCalls  atomic.Int32
	writeGate   chan struct{}
	onEventHook func(procID string, fn func(pluginapi.ProcessStdioEvent))
}

func (c *chunkFailStdio) Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	n := c.writeCalls.Add(1)
	if c.writeGate != nil {
		select {
		case <-c.writeGate:
		case <-ctx.Done():
			return pluginsdk.ProcessWriteResult{}, ctx.Err()
		}
	}
	if c.failOnWrite > 0 && n == c.failOnWrite {
		return pluginsdk.ProcessWriteResult{}, errors.New("broken pipe on second chunk")
	}
	return c.fakeStdio.Write(ctx, procID, data)
}

func (c *chunkFailStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	unsub := c.fakeStdio.OnEvent(procID, fn)
	if c.onEventHook != nil {
		c.onEventHook(procID, fn)
	}
	return unsub
}

func TestAsyncServerResponseErrorDoesNotBlockReader(t *testing.T) {
	gate := make(chan struct{})
	stdio := &chunkFailStdio{fakeStdio: newFakeStdio(), writeGate: gate}
	client := NewClient(ClientOptions{
		ProcessStdio: stdio,
		ProcID:       "p-async",
		MaxLineBytes: 128,
		// OnServerRequest 为 nil，触发 sendServerResponseError。
	})
	defer func() {
		close(gate)
		client.Close(nil)
	}()

	done := make(chan struct{})
	go func() {
		stdio.emitStdoutBytes("p-async", []byte(`{"id":"r1","method":"unknown/req"}`+"\n"))
		oversized := `{"id":"r2","method":"item/commandExecution/requestApproval","params":{"blob":"` + strings.Repeat("a", 300) + `"}}` + "\n"
		stdio.emitStdoutBytes("p-async", []byte(oversized))
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("sendServerResponseError blocked stdio reader callback")
	}
}

func TestPartialChunkWriteFailureClosesClient(t *testing.T) {
	stdio := &chunkFailStdio{fakeStdio: newFakeStdio(), failOnWrite: 2}
	client := NewClient(ClientOptions{ProcessStdio: stdio, ProcID: "p-chunk"})
	defer client.Close(nil)

	bigPayload := map[string]any{"blob": strings.Repeat("x", pluginapi.MaxStdioChunkBytes+1024)}
	_, err := client.Request(context.Background(), "big/write", bigPayload, 2*time.Second)
	if err == nil {
		t.Fatal("expected error on second chunk write failure")
	}
	if !client.IsClosed() {
		t.Fatal("expected client to close immediately after partial chunk write failure")
	}
}

func TestInitialEventsOrderingAndEOFOversizedFlushAndSignalExit(t *testing.T) {
	var order []string
	var orderMu sync.Mutex
	stdio := &chunkFailStdio{fakeStdio: newFakeStdio()}
	stdio.onEventHook = func(procID string, fn func(pluginapi.ProcessStdioEvent)) {
		// 模拟注册 OnEvent 时同步到达的实时事件，绝不可插队到 InitialEvents 之前。
		fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "stdout", Text: `{"method":"step","params":{"seq":2}}` + "\n"})
	}

	client := NewClient(ClientOptions{
		ProcessStdio: stdio,
		ProcID:       "p-order",
		InitialEvents: []pluginapi.ProcessStdioEvent{
			{ProcID: "p-order", Kind: "stdout", Text: `{"method":"step","params":{"seq":1}}` + "\n"},
		},
		OnNotification: func(method string, params map[string]any) {
			orderMu.Lock()
			order = append(order, method+":"+string(mustMarshal(params["seq"])))
			orderMu.Unlock()
		},
	})
	defer client.Close(nil)

	orderMu.Lock()
	gotOrder := append([]string(nil), order...)
	orderMu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != "step:1" || gotOrder[1] != "step:2" {
		t.Fatalf("expected [step:1 step:2], got %v", gotOrder)
	}

	// 验证无尾部换行符的超限行在 exit 时仍刷出，且带 signal 退出时 HasExitCode=false。
	oversizedCh := make(chan OversizedNotification, 1)
	exitCh := make(chan *ProcessExitError, 1)
	c2 := NewClient(ClientOptions{
		ProcessStdio:            stdio,
		ProcID:                  "p-eof",
		MaxLineBytes:            128,
		OnOversizedNotification: func(ev OversizedNotification) { oversizedCh <- ev },
		OnExit:                  func(err *ProcessExitError) { exitCh <- err },
	})
	defer c2.Close(nil)

	noNewline := `{"method":"turn/completed","params":{"threadId":"t1","turn":{"id":"turn-eof","status":"failed","error":{"message":"boom","codexErrorInfo":"rateLimitExceeded"},"blob":"` + strings.Repeat("z", 300) + `"}}}`
	stdio.emitStdoutBytes("p-eof", []byte(noNewline))
	stdio.emit(pluginapi.ProcessStdioEvent{ProcID: "p-eof", Kind: "exit", ExitCode: 0, Signal: "SIGTERM"})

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
