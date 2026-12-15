package protocol

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

type fakePipeProcess struct {
	pid     int
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter

	outMu    sync.Mutex
	errMu    sync.Mutex
	exitOnce sync.Once
	exitDone chan struct{}
	exitErr  error
}

var _ enginekit.Process = (*fakePipeProcess)(nil)

func newFakePipeProcess(pid int, onStdinLine func(line string)) *fakePipeProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakePipeProcess{
		pid:      pid,
		stdinR:   inR,
		stdinW:   inW,
		stdoutR:  outR,
		stdoutW:  outW,
		stderrR:  errR,
		stderrW:  errW,
		exitDone: make(chan struct{}),
	}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(make([]byte, 4096), 1024*1024)
		for sc.Scan() {
			if onStdinLine != nil {
				onStdinLine(sc.Text())
			}
		}
	}()
	return p
}

func (p *fakePipeProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakePipeProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakePipeProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakePipeProcess) PID() int              { return p.pid }
func (p *fakePipeProcess) ResolvedCWD() string   { return "" }
func (p *fakePipeProcess) TempDir() string       { return "" }
func (p *fakePipeProcess) CloseStdin() error     { return p.stdinW.Close() }

func (p *fakePipeProcess) Wait() error {
	<-p.exitDone
	return p.exitErr
}

func (p *fakePipeProcess) Terminate(time.Duration) error {
	p.finish(nil)
	return nil
}

func (p *fakePipeProcess) Kill() error {
	p.finish(nil)
	return nil
}

func (p *fakePipeProcess) emitStdout(raw []byte) {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	_, _ = p.stdoutW.Write(raw)
}

func (p *fakePipeProcess) emitStderr(raw []byte) {
	p.errMu.Lock()
	defer p.errMu.Unlock()
	_, _ = p.stderrW.Write(raw)
}

func (p *fakePipeProcess) finish(err error) {
	p.exitOnce.Do(func() {
		p.exitErr = err
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinW.Close()
		_ = p.stdinR.Close()
		close(p.exitDone)
	})
}

func TestClientStrictLFFramingPreservesUnicodeSeparators(t *testing.T) {
	proc := newFakePipeProcess(1001, nil)
	defer proc.finish(nil)

	eventCh := make(chan RawEvent, 4)
	client, err := NewClient(ClientOptions{
		Proc: proc,
		OnEvent: func(ev RawEvent) {
			eventCh <- ev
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
	proc.emitStdout(combined[:25])
	proc.emitStdout(combined[25:70])
	proc.emitStdout(combined[70:])

	var events []RawEvent
	for len(events) < 2 {
		select {
		case ev := <-eventCh:
			events = append(events, ev)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for events, got %d", len(events))
		}
	}
	if events[0].Type != EventMessageUpdate || !strings.Contains(string(events[0].Raw), "\u2028") || !strings.Contains(string(events[0].Raw), "\u2029") {
		t.Fatalf("unicode separators corrupted: %s", string(events[0].Raw))
	}
	if events[1].Type != EventAgentSettled {
		t.Fatalf("expected agent_settled, got %q", events[1].Type)
	}
}

func TestClientConcurrentRequestCorrelationAndDialogDispatch(t *testing.T) {
	var (
		client *Client
		proc   *fakePipeProcess
	)
	dialogDone := make(chan string, 1)

	proc = newFakePipeProcess(1002, func(line string) {
		var msg map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &msg) != nil {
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
			proc.emitStdout(append(resp, '\n'))
		}()
	})
	defer proc.finish(nil)

	var err error
	client, err = NewClient(ClientOptions{
		Proc: proc,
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

	proc.emitStdout([]byte(`{"type":"extension_ui_request","id":"ui-9","method":"confirm","title":"Allow?","message":"test"}` + "\n"))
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
	proc := newFakePipeProcess(1003, nil)
	client, err := NewClient(ClientOptions{Proc: proc})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, rerr := client.GetState(context.Background(), 5*time.Second)
		errCh <- rerr
	}()

	time.Sleep(20 * time.Millisecond)
	proc.emitStderr([]byte("auth failed: missing key\n"))
	proc.finish(errors.New("exit status 2"))

	select {
	case rerr := <-errCh:
		if rerr == nil || !strings.Contains(rerr.Error(), "missing key") {
			t.Fatalf("expected error containing stderr tail, got %v", rerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending request did not wake on process exit")
	}
}
