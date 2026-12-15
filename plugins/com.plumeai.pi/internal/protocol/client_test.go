package protocol

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type fakeBridge struct {
	mu       sync.Mutex
	handlers map[string]func(pluginapi.ProcessStdioEvent)
	written  [][]byte
	onWrite  func(procID string, data []byte)
}

func newFakeBridge() *fakeBridge {
	return &fakeBridge{handlers: make(map[string]func(pluginapi.ProcessStdioEvent))}
}

func (f *fakeBridge) Resolve(context.Context, pluginsdk.ProcessResolveRequest) (enginekit.ResolveResult, error) {
	return enginekit.ResolveResult{Found: true, Path: "/usr/local/bin/pi"}, nil
}
func (f *fakeBridge) Spawn(context.Context, pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	return pluginsdk.ProcessSpawnResult{ProcID: "proc-1", PID: 1001}, nil
}
func (f *fakeBridge) Write(_ context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	cp := append([]byte(nil), data...)
	f.mu.Lock()
	f.written = append(f.written, cp)
	cb := f.onWrite
	f.mu.Unlock()
	if cb != nil {
		cb(procID, cp)
	}
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}
func (f *fakeBridge) CloseStdin(context.Context, string) error { return nil }
func (f *fakeBridge) Kill(context.Context, string, bool) (pluginsdk.ProcessKillResult, error) {
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}
func (f *fakeBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	f.mu.Lock()
	f.handlers[procID] = fn
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.handlers, procID)
		f.mu.Unlock()
	}
}
func (f *fakeBridge) emitStdout(procID string, raw []byte) {
	f.mu.Lock()
	h := f.handlers[procID]
	f.mu.Unlock()
	if h != nil {
		h(pluginapi.ProcessStdioEvent{
			ProcID:     procID,
			Kind:       "stdout",
			DataBase64: base64.StdEncoding.EncodeToString(raw),
		})
	}
}
func (f *fakeBridge) emitEvent(ev pluginapi.ProcessStdioEvent) {
	f.mu.Lock()
	h := f.handlers[ev.ProcID]
	f.mu.Unlock()
	if h != nil {
		h(ev)
	}
}

func TestClientStrictLFFramingPreservesUnicodeSeparators(t *testing.T) {
	fb := newFakeBridge()
	var (
		mu     sync.Mutex
		events []RawEvent
	)
	client, err := NewClient(ClientOptions{
		Bridge: fb,
		ProcID: "proc-1",
		OnEvent: func(ev RawEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close(nil)

	// 包含 U+2028 与 U+2029 的 JSON 必须作为单条记录完整解码，且跨分片和 CRLF 均需正确还原。
	line1 := "{\"type\":\"message_update\",\"assistantMessageEvent\":{\"type\":\"text_delta\",\"delta\":\"a\u2028b\u2029c\"}}\r\n"
	line2 := "{\"type\":\"agent_settled\",\"aborted\":false}\n"
	combined := []byte(line1 + line2)
	fb.emitStdout("proc-1", combined[:25])
	fb.emitStdout("proc-1", combined[25:70])
	fb.emitStdout("proc-1", combined[70:])

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if events[0].Type != EventMessageUpdate || !strings.Contains(string(events[0].Raw), "\u2028") || !strings.Contains(string(events[0].Raw), "\u2029") {
		t.Fatalf("unicode separators corrupted: %s", string(events[0].Raw))
	}
	if events[1].Type != EventAgentSettled {
		t.Fatalf("expected agent_settled, got %q", events[1].Type)
	}
}

func TestClientConcurrentRequestCorrelationAndDialogDispatch(t *testing.T) {
	fb := newFakeBridge()
	var client *Client
	dialogDone := make(chan string, 1)

	fb.onWrite = func(procID string, data []byte) {
		var msg map[string]any
		if json.Unmarshal(bytesTrimNL(data), &msg) != nil {
			return
		}
		if msg["type"] == "extension_ui_response" {
			dialogDone <- msg["id"].(string)
			return
		}
		id, _ := msg["id"].(string)
		cmd, _ := msg["type"].(string)
		go func() {
			if cmd == CmdGetState {
				time.Sleep(15 * time.Millisecond)
			}
			resp, _ := json.Marshal(map[string]any{
				"id":      id,
				"type":    "response",
				"command": cmd,
				"success": true,
				"data":    map[string]any{"sessionId": "s-" + cmd},
			})
			fb.emitStdout(procID, append(resp, '\n'))
		}()
	}

	var err error
	client, err = NewClient(ClientOptions{
		Bridge: fb,
		ProcID: "proc-1",
		OnExtensionUI: func(req ExtensionUIRequest) {
			if req.Method == UIMethodConfirm {
				_ = client.RespondExtensionUI(context.Background(), NewConfirmUIResponse(req.ID, true))
			}
		},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close(nil)

	var wg sync.WaitGroup
	wg.Add(2)
	var st1, st2 PiSessionState
	var err1, err2 error
	go func() {
		defer wg.Done()
		st1, err1 = client.GetState(context.Background(), 2*time.Second)
	}()
	go func() {
		defer wg.Done()
		resp, err := client.Request(context.Background(), map[string]any{"type": CmdAbort}, 2*time.Second)
		err2 = err
		if err == nil {
			_ = json.Unmarshal(resp.Data, &st2)
		}
	}()
	wg.Wait()
	if err1 != nil || err2 != nil {
		t.Fatalf("concurrent requests failed: err1=%v err2=%v", err1, err2)
	}
	if st1.SessionID != "s-get_state" || st2.SessionID != "s-abort" {
		t.Fatalf("mismatched correlation: st1=%+v st2=%+v", st1, st2)
	}

	fb.emitStdout("proc-1", []byte(`{"type":"extension_ui_request","id":"ui-9","method":"confirm","title":"Allow?","message":"test"}`+"\n"))
	select {
	case gotID := <-dialogDone:
		if gotID != "ui-9" {
			t.Fatalf("expected ui-9 response, got %q", gotID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for extension_ui_response")
	}
}

func TestClientExitWakesPendingWithStderrTail(t *testing.T) {
	fb := newFakeBridge()
	client, err := NewClient(ClientOptions{Bridge: fb, ProcID: "proc-1"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, rerr := client.GetState(context.Background(), 5*time.Second)
		errCh <- rerr
	}()

	time.Sleep(20 * time.Millisecond)
	fb.emitEvent(pluginapi.ProcessStdioEvent{ProcID: "proc-1", Kind: "stderr", Text: "auth failed: missing key\n"})
	fb.emitEvent(pluginapi.ProcessStdioEvent{ProcID: "proc-1", Kind: "exit", ExitCode: 2})

	select {
	case rerr := <-errCh:
		if rerr == nil || !strings.Contains(rerr.Error(), "missing key") {
			t.Fatalf("expected error containing stderr tail, got %v", rerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending request did not wake on process exit")
	}
}

func bytesTrimNL(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}
