// client_test.go 验证原生管道 JSON-RPC 2.0 字节级切帧、超限窥探、双向反向请求、错误分类与搜索提示校验。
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

type fakeExitError struct {
	code   int
	signal string
	msg    string
}

func (e fakeExitError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return "fake process exited"
}
func (e fakeExitError) ExitCode() int  { return e.code }
func (e fakeExitError) Signal() string { return e.signal }

type fakePipeProcess struct {
	pid     int
	stdinR  *io.PipeReader
	stdinW  io.WriteCloser
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter

	exitOnce sync.Once
	exitCh   chan struct{}
	exitErr  error
}

func newFakePipeProcess(onLine func(p *fakePipeProcess, line []byte)) *fakePipeProcess {
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	p := &fakePipeProcess{
		pid:     100,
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
			if onLine != nil {
				onLine(p, append([]byte(nil), sc.Bytes()...))
			}
		}
	}()
	return p
}

func (p *fakePipeProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakePipeProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakePipeProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakePipeProcess) PID() int              { return p.pid }
func (p *fakePipeProcess) ResolvedCWD() string   { return "/tmp/isolated" }
func (p *fakePipeProcess) TempDir() string       { return "" }
func (p *fakePipeProcess) Wait() error {
	<-p.exitCh
	return p.exitErr
}
func (p *fakePipeProcess) CloseStdin() error { return p.stdinW.Close() }
func (p *fakePipeProcess) Terminate(time.Duration) error {
	p.finish(nil)
	return nil
}
func (p *fakePipeProcess) Kill() error {
	p.finish(fakeExitError{code: -1, signal: "SIGKILL"})
	return nil
}

func (p *fakePipeProcess) writeStdout(raw []byte) {
	_, _ = p.stdoutW.Write(raw)
}

func (p *fakePipeProcess) writeStderr(raw []byte) {
	_, _ = p.stderrW.Write(raw)
}

func (p *fakePipeProcess) finish(err error) {
	p.exitOnce.Do(func() {
		p.exitErr = err
		_ = p.stdoutW.Close()
		_ = p.stderrW.Close()
		_ = p.stdinW.Close()
		close(p.exitCh)
	})
}

func TestClientUTF8ChunkReassemblyAndLineSeparators(t *testing.T) {
	proc := newFakePipeProcess(nil)
	defer proc.finish(nil)

	notifCh := make(chan map[string]any, 4)
	client := NewClient(ClientOptions{
		Process: proc,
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
	proc.writeStdout(frame[:splitAt])
	proc.writeStdout(frame[splitAt:])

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
	oversizedCh := make(chan OversizedNotification, 2)
	proc := newFakePipeProcess(func(p *fakePipeProcess, data []byte) {
		var req map[string]any
		if json.Unmarshal(data, &req) != nil {
			return
		}
		id := req["id"]
		method, _ := req["method"].(string)
		switch method {
		case "ping":
			resp, _ := json.Marshal(map[string]any{"id": id, "result": map[string]any{"ok": true}})
			go p.writeStdout(append(resp, '\n'))
		case "big":
			// 响应体嵌套 "method":"POST" 且总长度超限，绝不可误判为 server request。
			huge := strings.Repeat("x", 600)
			line := `{"id":` + string(mustMarshal(id)) + `,"result":{"blob":"` + huge + `","http":{"method":"POST"}}}` + "\n"
			go p.writeStdout([]byte(line))
		}
	})
	defer proc.finish(nil)

	client := NewClient(ClientOptions{
		Process:                 proc,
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
	proc.writeStdout([]byte(oversizedNotif))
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
	wroteCh := make(chan string, 4)
	proc := newFakePipeProcess(func(_ *fakePipeProcess, line []byte) {
		wroteCh <- string(line)
	})
	defer proc.finish(nil)

	client := NewClient(ClientOptions{
		Process: proc,
		OnServerRequest: func(_ context.Context, method string, params map[string]any, reqID RPCID) (any, error) {
			return map[string]any{"decision": "accept", "echo": method, "id": reqID.String()}, nil
		},
	})
	defer client.Close(nil)

	proc.writeStdout([]byte(`{"id":"srv-1","method":"item/commandExecution/requestApproval","params":{"threadId":"t1"}}` + "\n"))
	select {
	case out := <-wroteCh:
		if !strings.Contains(out, `"id":"srv-1"`) || !strings.Contains(out, `"decision":"accept"`) {
			t.Fatalf("unexpected server response: %s", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server response")
	}

	// 另起一个未曾产生 stdout 的原生管道进程，验证 sqlite 初始化失败的精准分类。
	proc2 := newFakePipeProcess(nil)
	exitCh2 := make(chan *ProcessExitError, 1)
	c2 := NewClient(ClientOptions{
		Process: proc2,
		OnExit:  func(err *ProcessExitError) { exitCh2 <- err },
	})
	defer c2.Close(nil)
	proc2.writeStderr([]byte("Error: failed to initialize sqlite state runtime: busy"))
	proc2.finish(fakeExitError{code: 1})

	select {
	case exitErr := <-exitCh2:
		if exitErr.Reason != ExitReasonSqliteStateInit {
			t.Fatalf("expected sqlite_state_initialization, got %q (stderr=%q)", exitErr.Reason, exitErr.Stderr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for exit event")
	}
}

type failingNotifyStdin struct {
	onWrite func()
}

func (f *failingNotifyStdin) Write([]byte) (int, error) {
	if f.onWrite != nil {
		f.onWrite()
	}
	return 0, io.ErrClosedPipe
}

func (f *failingNotifyStdin) Close() error { return nil }

func TestClientNotifyConvergesProcessExitErrorOnBrokenPipe(t *testing.T) {
	proc := newFakePipeProcess(nil)
	var triggerOnce sync.Once
	proc.stdinW = &failingNotifyStdin{
		onWrite: func() {
			triggerOnce.Do(func() {
				// 模拟子进程管道已断、退出协程稍后才完成 stderr 回收与 Wait 收敛的竞态窗口。
				go func() {
					proc.writeStderr([]byte("failed to initialize sqlite state runtime: locked"))
					proc.finish(fakeExitError{code: 1})
				}()
			})
		},
	}
	defer proc.finish(nil)

	client := NewClient(ClientOptions{Process: proc})
	defer client.Close(nil)

	err := client.Notify(MethodInitialized, nil)
	var exitErr *ProcessExitError
	if !errors.As(err, &exitErr) || exitErr.Reason != ExitReasonSqliteStateInit {
		t.Fatalf("expected ProcessExitError(sqlite_state_initialization), got %T: %v", err, err)
	}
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

func TestCodexBinarySearchHintsValidInEnginekit(t *testing.T) {
	hints := CodexBinarySearchHints()
	if len(hints) == 0 {
		t.Fatal("expected non-empty CodexBinarySearchHints")
	}
	_, err := enginekit.ResolveBinary(context.Background(), enginekit.ResolveBinarySpec{
		Binary:      "nonexistent-codex-binary-check",
		SearchHints: hints,
		Env:         map[string]string{"PATH": ""},
	})
	if err != nil {
		t.Fatalf("CodexBinarySearchHints failed enginekit.ResolveBinary validation: %v", err)
	}
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
