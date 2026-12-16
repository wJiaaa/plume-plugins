// rpc_inbound.go 实现原生管道 stdout/stderr 读循环、NDJSON 切帧、超长行按 2048 字节前缀分级防误杀与同步登记式有序关联取消。
package acpkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	stdoutReadChunkBytes = 32 * 1024
	stderrReadChunkBytes = 8 * 1024
	exitDrainGrace       = 200 * time.Millisecond
	postExitStdoutGrace  = 250 * time.Millisecond
)

type rawRPCEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

func (c *RPCClient) readStdoutLoop(r io.Reader) {
	defer close(c.stdoutDone)
	buf := make([]byte, stdoutReadChunkBytes)
	var readErr error
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if !c.IsClosed() {
				c.consumeStdout(buf[:n])
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
		if c.IsClosed() {
			return
		}
	}
	if c.IsClosed() {
		return
	}
	c.flushTrailingOversized()
	if c.IsClosed() {
		return
	}
	// 短暂等待 stderr 与 Wait 收敛，使关闭诊断能带上完整退出码与脱敏末尾 stderr。
	waitChTimeout(c.stderrDone, exitDrainGrace)
	exited := waitChTimeout(c.exitDone, exitDrainGrace)
	c.closeInternal(c.buildExitCloseInfo(exited, readErr))
}

func (c *RPCClient) readStderrLoop(r io.Reader) {
	defer close(c.stderrDone)
	buf := make([]byte, stderrReadChunkBytes)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			c.mu.Lock()
			c.stderrTail = enginekit.AppendValidUTF8Tail(c.stderrTail, chunk, maxStderrTailBytes)
			onStr := c.onStderr
			onRaw := c.onStderrChunk
			c.mu.Unlock()
			if onRaw != nil {
				onRaw(chunk)
			}
			if onStr != nil {
				onStr(string(chunk))
			}
		}
		if err != nil {
			return
		}
	}
}

func (c *RPCClient) watchProcessExit() {
	c.exitErr = c.proc.Wait()
	close(c.exitDone)
	// 若子进程已退出但有孙进程滞留 stdout FD，等待短窗口排空后再主动关闭传输避免调用方永挂。
	if waitChTimeout(c.stdoutDone, postExitStdoutGrace) {
		return
	}
	if c.IsClosed() {
		return
	}
	waitChTimeout(c.stderrDone, exitDrainGrace)
	c.closeInternal(c.buildExitCloseInfo(true, nil))
}

func (c *RPCClient) buildExitCloseInfo(exited bool, readErr error) CloseInfo {
	tail := SanitizeStderrExcerpt(c.StderrTail())
	detail := ""
	if tail != "" {
		detail = "; stderr: " + tail
	}
	if exited {
		exitCode := 0
		var exitErr *exec.ExitError
		if errors.As(c.exitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if c.exitErr != nil {
			exitCode = -1
		}
		err := fmt.Errorf("ACP process (pid=%d) exited (code=%d)%s", c.PID(), exitCode, detail)
		return CloseInfo{Reason: "process_exit", Err: err, ExitCode: exitCode, HasExit: true}
	}
	if readErr != nil {
		return CloseInfo{Reason: "stdout_error", Err: fmt.Errorf("ACP stdout read error: %w%s", readErr, detail)}
	}
	return CloseInfo{Reason: "stdout_eof", Err: fmt.Errorf("ACP process (pid=%d) stdout closed%s", c.PID(), detail)}
}

func waitChTimeout(ch <-chan struct{}, d time.Duration) bool {
	select {
	case <-ch:
		return true
	default:
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

type stdoutEvent struct {
	line      []byte
	oversized bool
	prefix    []byte
	observed  int
}

func appendPrefixCap(dst, src []byte) []byte {
	if len(dst) >= oversizedPrefixBytes || len(src) == 0 {
		return dst
	}
	need := oversizedPrefixBytes - len(dst)
	if len(src) > need {
		src = src[:need]
	}
	return append(dst, src...)
}

func (c *RPCClient) consumeStdout(incoming []byte) {
	var events []stdoutEvent

	c.lineMu.Lock()
	if c.IsClosed() {
		c.lineBuf = nil
		c.discardingLine = false
		c.discardPrefix = nil
		c.discardObserved = 0
		c.lineMu.Unlock()
		return
	}
	offset := 0
	for offset < len(incoming) {
		nlIdx := bytes.IndexByte(incoming[offset:], '\n')
		if c.discardingLine {
			if nlIdx < 0 {
				tail := incoming[offset:]
				c.discardPrefix = appendPrefixCap(c.discardPrefix, tail)
				c.discardObserved += len(tail)
				break
			}
			seg := incoming[offset : offset+nlIdx]
			offset += nlIdx + 1
			c.discardPrefix = appendPrefixCap(c.discardPrefix, seg)
			c.discardObserved += len(seg)
			events = append(events, stdoutEvent{
				oversized: true,
				prefix:    c.discardPrefix,
				observed:  c.discardObserved,
			})
			c.discardingLine = false
			c.discardPrefix = nil
			c.discardObserved = 0
			continue
		}
		if nlIdx < 0 {
			tail := incoming[offset:]
			if len(c.lineBuf)+len(tail) > c.maxLineBytes {
				prefix := appendPrefixCap(nil, c.lineBuf)
				prefix = appendPrefixCap(prefix, tail)
				c.discardingLine = true
				c.discardPrefix = prefix
				c.discardObserved = len(c.lineBuf) + len(tail)
				c.lineBuf = nil
				break
			}
			c.lineBuf = append(c.lineBuf, tail...)
			break
		}
		seg := incoming[offset : offset+nlIdx]
		offset += nlIdx + 1
		if len(c.lineBuf)+len(seg) > c.maxLineBytes {
			prefix := appendPrefixCap(nil, c.lineBuf)
			prefix = appendPrefixCap(prefix, seg)
			events = append(events, stdoutEvent{
				oversized: true,
				prefix:    prefix,
				observed:  len(c.lineBuf) + len(seg),
			})
			c.lineBuf = nil
			continue
		}
		var line []byte
		if len(c.lineBuf) == 0 {
			line = append([]byte(nil), seg...)
		} else {
			c.lineBuf = append(c.lineBuf, seg...)
			line = c.lineBuf
			c.lineBuf = nil
		}
		if len(line) > 0 && line[len(line)-1] == '\r' {
			line = line[:len(line)-1]
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		events = append(events, stdoutEvent{line: line})
	}
	c.lineMu.Unlock()

	for _, ev := range events {
		if c.IsClosed() {
			return
		}
		if ev.oversized {
			c.handleOversizedLine(ev.prefix, ev.observed)
			continue
		}
		c.dispatchLine(ev.line)
	}
}

func (c *RPCClient) flushTrailingOversized() {
	c.lineMu.Lock()
	if !c.discardingLine {
		c.lineMu.Unlock()
		return
	}
	prefix, observed := c.discardPrefix, c.discardObserved
	c.discardingLine = false
	c.discardPrefix = nil
	c.discardObserved = 0
	c.lineMu.Unlock()
	c.handleOversizedLine(prefix, observed)
}

func (c *RPCClient) handleOversizedLine(prefix []byte, observed int) {
	meta := classifyOversizedPrefix(prefix)
	summary := SanitizeWireSummary(string(prefix))

	switch {
	case !meta.isJSONObj:
		c.reportProtocolError(fmt.Errorf("oversized non-JSON stdout line dropped (%d > %d bytes)", observed, c.maxLineBytes), summary)

	case meta.method != "" && meta.hasID:
		err := &RPCError{
			Code:    JSONRPCInvalidRequest,
			Message: fmt.Sprintf("ACP request exceeds limit (%d > %d bytes)", observed, c.maxLineBytes),
		}
		c.reportProtocolError(err, summary)
		go c.writeOversizedRequestError(meta.id, err)

	case meta.method != "" && !meta.hasID:
		c.reportProtocolError(fmt.Errorf("oversized ACP notification %q dropped (%d > %d bytes)", meta.method, observed, c.maxLineBytes), summary)
		if meta.toolCallID != "" {
			c.notifyOversizedToolCall(meta.sessionID, meta.toolCallID)
		}

	case meta.method == "" && meta.hasID:
		err := &RPCError{
			Code:    JSONRPCInternalError,
			Message: fmt.Sprintf("ACP response exceeded limit (%d > %d bytes)", observed, c.maxLineBytes),
		}
		c.reportProtocolError(err, summary)
		if numID, ok := parseNumericRPCID(meta.id); ok {
			if entry := c.takePending(numID); entry != nil {
				entry.resultCh <- rpcResponseResult{err: err}
			}
		}

	default:
		// 无法从前 2048 字节确定响应 id 时必须主动关流，防止未知在途出站调用永挂。
		err := &RPCError{
			Code:    JSONRPCInternalError,
			Message: fmt.Sprintf("ACP response with unidentifiable id exceeded limit (%d > %d bytes); transport closed", observed, c.maxLineBytes),
		}
		c.reportProtocolError(err, summary)
		c.closeInternal(CloseInfo{Reason: "line_too_large", Err: err})
	}
}

func (c *RPCClient) writeOversizedRequestError(id any, rpcErr *RPCError) {
	if c.IsClosed() {
		return
	}
	writeCtx, cancel := context.WithTimeout(c.baseCtx, 10*time.Second)
	defer cancel()
	resp := map[string]any{"jsonrpc": "2.0", "id": id, "error": rpcErr}
	if err := c.writeMessage(writeCtx, resp); err != nil {
		c.reportProtocolError(fmt.Errorf("failed to write -32600 response for oversized request: %w", err), "")
	}
}

func (c *RPCClient) notifyOversizedToolCall(sessionID, toolCallID string) {
	c.mu.Lock()
	fn := c.onOversizedToolCall
	c.mu.Unlock()
	if fn != nil {
		fn(sessionID, toolCallID)
	}
}

func (c *RPCClient) dispatchLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	c.notifyWireFrame("in", trimmed)
	if trimmed[0] != '{' {
		c.reportProtocolError(errors.New("JSON-RPC message must be a JSON object"), string(trimmed))
		return
	}
	var env rawRPCEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		c.reportProtocolError(err, string(trimmed))
		return
	}
	hasMethod := env.Method != ""
	idVal, hasID := parseRPCID(env.ID)
	switch {
	case hasMethod && hasID:
		// 必须在启动处理协程前同步登记 cancelFn，保证紧随其后的 $/cancel_request 有序命中不会丢取消。
		reqCtx, reqCancel := context.WithCancel(c.baseCtx)
		key := rpcIDKey(idVal)
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			reqCancel()
			return
		}
		fn := c.onRequest
		c.inboundCancels[key] = reqCancel
		c.mu.Unlock()
		go c.handleInboundRequest(reqCtx, reqCancel, key, idVal, env.Method, env.Params, fn)
	case hasMethod && !hasID:
		if env.Method == "$/cancel_request" {
			c.handleInboundCancel(env.Params)
			return
		}
		c.mu.Lock()
		fn := c.onNotification
		c.mu.Unlock()
		if fn != nil {
			fn(env.Method, env.Params)
		}
	case !hasMethod && hasID:
		c.handleInboundResponse(idVal, env.Result, env.Error)
	default:
		c.reportProtocolError(errors.New("Unrecognized JSON-RPC 2.0 message shape"), string(trimmed))
	}
}

func (c *RPCClient) notifyWireFrame(dir string, raw []byte) {
	c.mu.Lock()
	fn := c.onWireFrame
	c.mu.Unlock()
	if fn != nil {
		fn(dir, raw)
	}
}

func parseRPCID(raw json.RawMessage) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s, true
		}
		return nil, false
	}
	var num int64
	if json.Unmarshal(trimmed, &num) == nil {
		return num, true
	}
	return nil, false
}

func rpcIDKey(id any) string {
	switch v := id.(type) {
	case string:
		return "s:" + v
	case int64:
		return "n:" + strconv.FormatInt(v, 10)
	default:
		return fmt.Sprintf("?:%v", id)
	}
}

func (c *RPCClient) handleInboundCancel(params json.RawMessage) {
	if len(params) == 0 {
		return
	}
	var body struct {
		RequestID json.RawMessage `json:"requestId"`
		ID        json.RawMessage `json:"id"`
	}
	if json.Unmarshal(params, &body) != nil {
		return
	}
	rawID := body.RequestID
	if len(bytes.TrimSpace(rawID)) == 0 {
		rawID = body.ID
	}
	idVal, ok := parseRPCID(rawID)
	if !ok {
		return
	}
	key := rpcIDKey(idVal)
	c.mu.Lock()
	cancelFn := c.inboundCancels[key]
	delete(c.inboundCancels, key)
	c.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

func (c *RPCClient) handleInboundRequest(
	reqCtx context.Context,
	reqCancel context.CancelFunc,
	key string,
	id any,
	method string,
	params json.RawMessage,
	fn InboundRequestHandler,
) {
	defer func() {
		c.mu.Lock()
		delete(c.inboundCancels, key)
		c.mu.Unlock()
		reqCancel()
	}()

	resp := map[string]any{"jsonrpc": "2.0", "id": id}
	if fn == nil {
		resp["error"] = RPCError{Code: JSONRPCMethodNotFound, Message: "Method not found: " + method}
	} else {
		res, err := fn(reqCtx, method, params)
		if err != nil {
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) {
				resp["error"] = rpcErr
			} else {
				resp["error"] = RPCError{Code: JSONRPCInternalError, Message: err.Error()}
			}
		} else {
			resp["result"] = res
		}
	}
	if c.IsClosed() {
		return
	}
	writeCtx, cancel := context.WithTimeout(c.baseCtx, 10*time.Second)
	defer cancel()
	if err := c.writeMessage(writeCtx, resp); err != nil {
		c.reportProtocolError(fmt.Errorf("failed to write JSON-RPC response for %q: %w", method, err), "")
		if !c.IsClosed() {
			c.closeInternal(CloseInfo{Reason: "inbound_response_write_failed", Err: err})
			go func() {
				// 写回响应失败后强杀防远端永久阻塞，进程已退出时安全忽略错误。
				_ = c.proc.Kill()
			}()
		}
	}
}

func parseNumericRPCID(id any) (int64, bool) {
	switch v := id.(type) {
	case int64:
		return v, true
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
}

func (c *RPCClient) handleInboundResponse(id any, result json.RawMessage, rpcErr *RPCError) {
	numID, ok := parseNumericRPCID(id)
	if !ok {
		return
	}
	entry := c.takePending(numID)
	if entry == nil {
		return
	}
	if rpcErr != nil {
		if rpcErr.Message == "" {
			rpcErr.Message = fmt.Sprintf("ACP JSON-RPC error %d", rpcErr.Code)
		}
		entry.resultCh <- rpcResponseResult{err: rpcErr}
		return
	}
	entry.resultCh <- rpcResponseResult{raw: result}
}

func (c *RPCClient) takePending(id int64) *pendingRPC {
	c.mu.Lock()
	entry := c.pending[id]
	if entry != nil {
		delete(c.pending, id)
	}
	c.mu.Unlock()
	return entry
}

func (c *RPCClient) reportProtocolError(err error, rawLine string) {
	c.mu.Lock()
	fn := c.onProtocolError
	c.mu.Unlock()
	if fn != nil {
		fn(err, rawLine)
	}
}

func (c *RPCClient) closeInternal(info CloseInfo) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeInfo = &info
	close(c.closedCh)
	pending := c.pending
	c.pending = make(map[int64]*pendingRPC)
	inboundCancels := c.inboundCancels
	c.inboundCancels = make(map[string]context.CancelFunc)
	onClose := c.onClose
	c.mu.Unlock()

	c.lineMu.Lock()
	c.lineBuf = nil
	c.discardingLine = false
	c.discardPrefix = nil
	c.discardObserved = 0
	c.lineMu.Unlock()

	for _, cancelFn := range inboundCancels {
		cancelFn()
	}
	c.cancelBase()
	// 主动关闭子进程 stdin，确保卡在 OS 管道 Write 系统调用中的在途写协程立刻解除阻塞并释放写门闩。
	if c.proc != nil {
		_ = c.proc.CloseStdin()
	}
	failErr := info.Err
	if failErr == nil {
		failErr = fmt.Errorf("ACP JSON-RPC closed: %s", info.Reason)
	}
	for _, entry := range pending {
		entry.resultCh <- rpcResponseResult{err: failErr}
	}
	if onClose != nil {
		onClose(info)
	}
}
