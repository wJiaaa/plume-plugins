// client_test.go 验证容错 JSON-RPC 2.0 字节级切帧、超限窥探、双向反向请求与错误分类。
package protocol

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type fakeStdio struct {
	mu       sync.Mutex
	writes   []string
	handlers map[string][]func(pluginapi.ProcessStdioEvent)
	onWrite  func(procID string, data []byte)
}

func newFakeStdio() *fakeStdio {
	return &fakeStdio{handlers: make(map[string][]func(pluginapi.ProcessStdioEvent))}
}

func (f *fakeStdio) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (pluginsdk.ProcessResolveResult, error) {
	return pluginsdk.ProcessResolveResult{Found: true, Path: "/usr/local/bin/codex", Fingerprint: "fp-1"}, nil
}

func (f *fakeStdio) Spawn(context.Context, pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	return pluginsdk.ProcessSpawnResult{ProcID: "p-1", PID: 100}, nil
}

func (f *fakeStdio) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	f.mu.Lock()
	f.writes = append(f.writes, string(data))
	cb := f.onWrite
	f.mu.Unlock()
	if cb != nil {
		cb(procID, append([]byte(nil), data...))
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (f *fakeStdio) CloseStdin(context.Context, string) error { return nil }
func (f *fakeStdio) Kill(context.Context, string, bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{}, nil
}

func (f *fakeStdio) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	f.mu.Lock()
	f.handlers[procID] = append(f.handlers[procID], fn)
	f.mu.Unlock()
	return func() {}
}

func (f *fakeStdio) emit(ev pluginapi.ProcessStdioEvent) {
	f.mu.Lock()
	list := append([]func(pluginapi.ProcessStdioEvent){}, f.handlers[ev.ProcID]...)
	f.mu.Unlock()
	for _, fn := range list {
		fn(ev)
	}
}

func (f *fakeStdio) emitStdoutBytes(procID string, raw []byte) {
	f.emit(pluginapi.ProcessStdioEvent{
		ProcID:     procID,
		Kind:       "stdout",
		DataBase64: base64.StdEncoding.EncodeToString(raw),
	})
}

func TestClientUTF8ChunkReassemblyAndLineSeparators(t *testing.T) {
	stdio := newFakeStdio()
	notifCh := make(chan map[string]any, 4)
	client := NewClient(ClientOptions{
		ProcessStdio: stdio,
		ProcID:       "p1",
		OnNotification: func(method string, params map[string]any) {
			if method == "item/agentMessage/delta" {
				notifCh <- params
			}
		},
	})
	defer client.Close(nil)

	// U+2028/U+2029 不得触发切帧，跨块 UTF-8 多字节汉字（"你好"）须完整拼接，尾部 \r 须去除。
	frame := []byte("{\"method\":\"item/agentMessage/delta\",\"params\":{\"delta\":\"你好\u2028世界\u2029\"}}\r\n")
	// 故意在多字节 UTF-8 字符中间切分。
	splitAt := strings.Index(string(frame), "你好") + 1
	stdio.emitStdoutBytes("p1", frame[:splitAt])
	stdio.emitStdoutBytes("p1", frame[splitAt:])

	select {
	case params := <-notifCh:
		if got, _ := params["delta"].(string); got != "你好\u2028世界\u2029" {
			t.Fatalf("unexpected delta: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for notification")
	}
}

func TestClientRequestResponseAndOversizedPeek(t *testing.T) {
	stdio := newFakeStdio()
	oversizedCh := make(chan OversizedNotification, 2)
	var client *Client
	stdio.onWrite = func(procID string, data []byte) {
		var req map[string]any
		if json.Unmarshal(data, &req) != nil {
			return
		}
		id := req["id"]
		method, _ := req["method"].(string)
		switch method {
		case "ping":
			resp, _ := json.Marshal(map[string]any{"id": id, "result": map[string]any{"ok": true}})
			go stdio.emitStdoutBytes(procID, append(resp, '\n'))
		case "big":
			// 响应体嵌套 "method":"POST" 且总长度超限，绝不可误判为 server request。
			huge := strings.Repeat("x", 600)
			line := `{"id":` + string(mustMarshal(id)) + `,"result":{"blob":"` + huge + `","http":{"method":"POST"}}}` + "\n"
			go stdio.emitStdoutBytes(procID, []byte(line))
		}
	}

	client = NewClient(ClientOptions{
		ProcessStdio:            stdio,
		ProcID:                  "p1",
		MaxLineBytes:            256,
		OnOversizedNotification: func(ev OversizedNotification) { oversizedCh <- ev },
	})
	defer client.Close(nil)

	raw, err := client.Request(context.Background(), "ping", nil, 2*time.Second)
	if err != nil || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("ping failed: raw=%s err=%v", raw, err)
	}

	_, err = client.Request(context.Background(), "big", nil, 2*time.Second)
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Method != "big" {
		t.Fatalf("expected ResponseTooLargeError, got %T %v", err, err)
	}

	// 超长 item/completed 通知仍能提取 itemId 与 status。
	oversizedNotif := `{"method":"item/completed","params":{"threadId":"thr-1","turnId":"turn-1","item":{"id":"item-9","type":"commandExecution","status":"failed","aggregatedOutput":"` + strings.Repeat("a", 500) + `"}}}` + "\n"
	stdio.emitStdoutBytes("p1", []byte(oversizedNotif))
	select {
	case ev := <-oversizedCh:
		if ev.Method != "item/completed" || ev.ThreadID != "thr-1" || ev.ItemID != "item-9" || ev.ItemStatus != "failed" {
			t.Fatalf("unexpected oversized notification: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for oversized notification")
	}
}

func TestClientServerRequestAndExitClassification(t *testing.T) {
	stdio := newFakeStdio()
	wroteCh := make(chan string, 4)
	stdio.onWrite = func(_ string, data []byte) {
		wroteCh <- string(data)
	}
	exitCh := make(chan *ProcessExitError, 1)

	client := NewClient(ClientOptions{
		ProcessStdio: stdio,
		ProcID:       "p1",
		OnServerRequest: func(_ context.Context, method string, params map[string]any, reqID RPCID) (any, error) {
			return map[string]any{"decision": "accept", "echo": method, "id": reqID.String()}, nil
		},
		OnExit: func(err *ProcessExitError) { exitCh <- err },
	})
	defer client.Close(nil)

	stdio.emitStdoutBytes("p1", []byte(`{"id":"srv-1","method":"item/commandExecution/requestApproval","params":{"threadId":"t1"}}`+"\n"))
	select {
	case out := <-wroteCh:
		if !strings.Contains(out, `"id":"srv-1"`) || !strings.Contains(out, `"decision":"accept"`) {
			t.Fatalf("unexpected server response: %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server response")
	}

	// 另起一个未曾产生 stdout 的连接，验证 sqlite 初始化失败的精准分类。
	exitCh2 := make(chan *ProcessExitError, 1)
	c2 := NewClient(ClientOptions{
		ProcessStdio: stdio,
		ProcID:       "p2",
		OnExit:       func(err *ProcessExitError) { exitCh2 <- err },
	})
	defer c2.Close(nil)
	stdio.emit(pluginapi.ProcessStdioEvent{ProcID: "p2", Kind: "stderr", Text: "Error: failed to initialize sqlite state runtime: busy"})
	stdio.emit(pluginapi.ProcessStdioEvent{ProcID: "p2", Kind: "exit", ExitCode: 1})

	select {
	case exitErr := <-exitCh2:
		if exitErr.Reason != ExitReasonSqliteStateInit {
			t.Fatalf("expected sqlite_state_initialization, got %q", exitErr.Reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for exit event")
	}
	_ = exitCh
}

func TestNormalizeAccountRateLimitSnapshot(t *testing.T) {
	snap := NormalizeAccountRateLimitSnapshot(map[string]any{
		"plan_type": "plus",
		"primary":   map[string]any{"used_percent": float64(142), "window_duration_mins": float64(300), "resets_at": float64(1800000000)},
		"credits":   map[string]any{"has_credits": true, "balance": float64(12.5)},
	})
	if snap == nil || snap.PlanType == nil || *snap.PlanType != "plus" {
		t.Fatalf("unexpected planType: %+v", snap)
	}
	if snap.Primary == nil || snap.Primary.UsedPercent != 100 {
		t.Fatalf("expected usedPercent clamped to 100, got %+v", snap.Primary)
	}
	if snap.Credits == nil || snap.Credits.Balance == nil || *snap.Credits.Balance != "12.5" {
		t.Fatalf("unexpected credits: %+v", snap.Credits)
	}
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
