package transport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// oneByteReader 每次 Read 仅吐出 1 字节，用于极端验证 Content-Length 分包读取正确性。
type oneByteReader struct {
	data []byte
	pos  int
}

func (r *oneByteReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	p[0] = r.data[r.pos]
	r.pos++
	return 1, nil
}

func TestReadWriteMessageFragmentedAndSticky(t *testing.T) {
	msg1 := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"rootUri":"file:///tmp/demo"}}`
	msg2 := `{"jsonrpc":"2.0","method":"textDocument/publishDiagnostics","params":{"uri":"file:///tmp/a.ts","diagnostics":[{"message":"中文错误🚀"}]}}`
	msg3 := `{"jsonrpc":"2.0","id":2,"result":{"ok":true}}`

	// 构造混合大小写头、附加 Content-Type、以及连续粘包流。
	var stream bytes.Buffer
	stream.WriteString("content-length: ")
	stream.WriteString(jsonInt(len(msg1)))
	stream.WriteString("\r\nContent-Type: application/vscode-jsonrpc; charset=utf-8\r\n\r\n")
	stream.WriteString(msg1)
	if err := WriteMessage(&stream, []byte(msg2)); err != nil {
		t.Fatalf("WriteMessage msg2: %v", err)
	}
	if err := WriteMessage(&stream, []byte(msg3)); err != nil {
		t.Fatalf("WriteMessage msg3: %v", err)
	}

	// 通过单字节分片 reader 连续读取 3 条粘包消息。
	br := bufio.NewReaderSize(&oneByteReader{data: stream.Bytes()}, 16)
	want := []string{msg1, msg2, msg3}
	for i, w := range want {
		got, err := ReadMessage(br)
		if err != nil {
			t.Fatalf("ReadMessage #%d failed: %v", i+1, err)
		}
		if string(got) != w {
			t.Fatalf("message #%d mismatch:\ngot:  %s\nwant: %s", i+1, got, w)
		}
	}
	if _, err := ReadMessage(br); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF after stream end, got %v", err)
	}
}

func TestReadMessageErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"missing content-length", "Content-Type: application/json\r\n\r\n{}"},
		{"negative length", "Content-Length: -5\r\n\r\n"},
		{"oversized frame", "Content-Length: 99999999\r\n\r\n"},
		{"malformed header", "BrokenHeaderLine\r\n\r\n"},
		{"truncated body", "Content-Length: 20\r\n\r\n{\"short\":1}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			br := bufio.NewReader(strings.NewReader(tc.raw))
			if _, err := ReadMessage(br); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestConnBidirectionalCancelAndEOF(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer c2sR.Close()
	defer s2cR.Close()

	notifyCh := make(chan string, 4)
	reqSawCh := make(chan string, 4)
	hangSawCh := make(chan struct{}, 4)
	cancelCh := make(chan int64, 4)

	conn := NewConn(s2cR, c2sW, func(method string, params json.RawMessage) {
		notifyCh <- method
	}, func(method string, params json.RawMessage) (any, *RPCError) {
		reqSawCh <- method
		return []any{map[string]any{"tabSize": 2}}, nil
	})

	// 启动内存模拟服务端处理双向请求、乱序响应与 $/cancelRequest。
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		br := bufio.NewReader(c2sR)
		var writeMu sync.Mutex
		send := func(v any) {
			b, _ := json.Marshal(v)
			writeMu.Lock()
			_ = WriteMessage(s2cW, b)
			writeMu.Unlock()
		}
		for {
			raw, err := ReadMessage(br)
			if err != nil {
				return
			}
			var env rpcEnvelope
			if json.Unmarshal(raw, &env) != nil {
				continue
			}
			switch env.Method {
			case "echo":
				// 先主动发一条通知和一条反向请求给客户端。
				send(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics", "params": map[string]any{}})
				send(map[string]any{"jsonrpc": "2.0", "id": 99, "method": "workspace/configuration", "params": map[string]any{"items": []any{map[string]any{}}}})
				send(map[string]any{"jsonrpc": "2.0", "id": env.ID, "result": map[string]any{"echo": "ok"}})
			case "hang":
				// 通知测试端已收到在途请求，随后故意不回复等待取消或断连。
				hangSawCh <- struct{}{}
			case "$/cancelRequest":
				var p struct {
					ID int64 `json:"id"`
				}
				if json.Unmarshal(env.Params, &p) == nil {
					cancelCh <- p.ID
				}
			}
		}
	}()

	var out map[string]string
	if err := conn.Call(context.Background(), "echo", map[string]any{"a": 1}, &out); err != nil {
		t.Fatalf("Call echo failed: %v", err)
	}
	if out["echo"] != "ok" {
		t.Fatalf("unexpected echo result: %+v", out)
	}
	if got := <-notifyCh; got != "textDocument/publishDiagnostics" {
		t.Fatalf("unexpected notification: %s", got)
	}
	if got := <-reqSawCh; got != "workspace/configuration" {
		t.Fatalf("unexpected server request: %s", got)
	}

	// 验证 ctx 取消会发送 $/cancelRequest 并立即返回 context.Canceled。
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelErrCh := make(chan error, 1)
	go func() {
		cancelErrCh <- conn.Call(cancelCtx, "hang", nil, nil)
	}()
	<-hangSawCh
	cancel()
	if err := <-cancelErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if gotID := <-cancelCh; gotID <= 0 {
		t.Fatalf("expected positive canceled request id, got %d", gotID)
	}

	// 验证服务端突然断开时在途 pending 请求立刻收到 EOF 而不挂死。
	pendingErrCh := make(chan error, 1)
	go func() {
		pendingErrCh <- conn.Call(context.Background(), "hang", nil, nil)
	}()
	<-hangSawCh
	_ = s2cW.Close()
	_ = conn.CloseWriter()
	if err := <-pendingErrCh; err == nil {
		t.Fatalf("expected error on peer EOF, got nil")
	}
	<-conn.Done()
	<-srvDone
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestReadMessageHeaderLineAndCountLimits(t *testing.T) {
	// 1. 单行 header 超过 16KiB 必须立即返回协议错误。
	longLine := "X-Pad: " + strings.Repeat("a", maxRPCHeaderLineBytes+64) + "\r\nContent-Length: 2\r\n\r\n{}"
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader(longLine))); err == nil || !strings.Contains(err.Error(), "exceeds max") {
		t.Fatalf("expected header line length limit error, got %v", err)
	}

	// 2. 超过 64 行 header 仍无空行分隔符，必须明确报错而非把后续内容当 body 读。
	var many strings.Builder
	many.WriteString("Content-Length: 2\r\n")
	for i := 0; i < maxRPCHeaderLines; i++ {
		many.WriteString("X-Header: v\r\n")
	}
	many.WriteString("\r\n{}")
	if _, err := ReadMessage(bufio.NewReader(strings.NewReader(many.String()))); err == nil || !strings.Contains(err.Error(), "without empty terminator") {
		t.Fatalf("expected header line count error, got %v", err)
	}
}

type blockingWriter struct {
	block chan struct{}
	once  sync.Once
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	<-w.block
	return 0, io.ErrClosedPipe
}

func (w *blockingWriter) Close() error {
	w.once.Do(func() { close(w.block) })
	return nil
}

func TestCallCancelAndNotifyContextDoNotBlockOnStuckWriter(t *testing.T) {
	// 1. Call 发送后进入等待，随后写管道卡死，ctx 取消必须异步发送 $/cancelRequest 并立即返回，绝不卡死。
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer s2cR.Close()
	defer s2cW.Close()

	firstReqReceived := make(chan struct{})
	go func() {
		br := bufio.NewReader(c2sR)
		_, _ = ReadMessage(br)
		close(firstReqReceived)
		// 故意停止继续读取 c2sR，令后续同步写 $/cancelRequest 会阻塞在无缓冲 io.Pipe 上！
	}()

	conn := NewConn(s2cR, c2sW, nil, nil)
	ctx, cancel := context.WithCancel(context.Background())
	callDone := make(chan error, 1)
	go func() {
		callDone <- conn.Call(ctx, "slow", nil, nil)
	}()

	<-firstReqReceived
	cancel()
	select {
	case err := <-callDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("Call blocked on $/cancelRequest when stdin pipe was stuck")
	}
	_ = c2sR.Close()
	_ = conn.CloseWriter()
	_ = s2cW.Close()
	<-conn.Done()

	// 2. NotifyContext 在彻底阻塞的 writer 上受 ctx 超时保护立即返回。
	bw := &blockingWriter{block: make(chan struct{})}
	r2, w2 := io.Pipe()
	conn2 := NewConn(r2, bw, nil, nil)
	nCtx, nCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer nCancel()
	if err := conn2.NotifyContext(nCtx, "textDocument/didChange", map[string]any{"x": 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded on blocked writer, got %v", err)
	}
	_ = conn2.CloseWriter()
	_ = w2.Close()
	<-conn2.Done()
}
