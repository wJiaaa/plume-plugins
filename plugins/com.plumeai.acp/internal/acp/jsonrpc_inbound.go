// jsonrpc_inbound.go 实现 JSON-RPC 2.0 传输层的入站流处理：
// 字节级 0x0A 切帧、32 MiB 单行超限强杀、入站请求/响应/通知分发与写回失败强杀防死锁。
package acp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type rawEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

func (c *RPCClient) handleStdioEvent(ev pluginapi.ProcessStdioEvent) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()

	switch ev.Kind {
	case "stdout":
		chunk := decodeStdioBytes(ev)
		if len(chunk) > 0 {
			c.consumeStdout(chunk)
		}
	case "stderr":
		chunk := decodeStdioBytes(ev)
		if len(chunk) > 0 {
			c.recordStderr(chunk)
			c.mu.Lock()
			fn := c.onStderr
			c.mu.Unlock()
			if fn != nil {
				fn(string(chunk))
			}
		}
	case "exit":
		tail := strings.TrimSpace(c.StderrTail())
		if len(tail) > 512 {
			tail = tail[len(tail)-512:]
		}
		detail := ""
		if tail != "" {
			detail = "; stderr: " + tail
		}
		err := fmt.Errorf("ACP process %s exited (code=%d, signal=%q)%s", c.procID, ev.ExitCode, ev.Signal, detail)
		c.closeInternal(CloseInfo{Reason: "process_exit", Err: err, ExitCode: ev.ExitCode, HasExit: true, Signal: ev.Signal})
	case "error":
		msg := ev.Message
		if msg == "" {
			msg = "ACP process stdio error"
		}
		c.closeInternal(CloseInfo{Reason: "process_error", Err: errors.New(msg)})
	}
}

func decodeStdioBytes(ev pluginapi.ProcessStdioEvent) []byte {
	if ev.DataBase64 != "" {
		if b, err := base64.StdEncoding.DecodeString(ev.DataBase64); err == nil {
			return b
		}
	}
	if ev.Text != "" {
		return []byte(ev.Text)
	}
	return nil
}

func (c *RPCClient) consumeStdout(incoming []byte) {
	var lines [][]byte
	oversized := 0

	c.lineMu.Lock()
	if c.IsClosed() {
		c.lineBuf = nil
		c.lineMu.Unlock()
		return
	}
	offset := 0
	for offset < len(incoming) {
		nlIdx := bytes.IndexByte(incoming[offset:], '\n')
		if nlIdx < 0 {
			tail := incoming[offset:]
			if len(c.lineBuf)+len(tail) > c.maxLineBytes {
				oversized = len(c.lineBuf) + len(tail)
				c.lineBuf = nil
				break
			}
			c.lineBuf = append(c.lineBuf, tail...)
			break
		}
		seg := incoming[offset : offset+nlIdx]
		offset += nlIdx + 1
		if len(c.lineBuf)+len(seg) > c.maxLineBytes {
			oversized = len(c.lineBuf) + len(seg)
			c.lineBuf = nil
			break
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
		lines = append(lines, line)
	}
	c.lineMu.Unlock()

	for _, line := range lines {
		if c.IsClosed() {
			return
		}
		c.dispatchLine(line)
	}
	if oversized > 0 {
		c.handleOversizedLine(oversized)
	}
}

func (c *RPCClient) handleOversizedLine(observed int) {
	c.lineMu.Lock()
	c.lineBuf = nil
	c.lineMu.Unlock()
	err := &RPCError{
		Code:    JSONRPCInternalError,
		Message: fmt.Sprintf("ACP NDJSON line exceeded limit (%d > %d bytes); process killed", observed, c.maxLineBytes),
	}
	c.closeInternal(CloseInfo{Reason: "line_too_large", Err: err})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		// 强杀已超限子进程，若进程恰好已退出则忽略 kill 错误。
		_, _ = c.bridge.Kill(ctx, c.procID, true)
	}()
}

func (c *RPCClient) dispatchLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		c.reportProtocolError(errors.New("JSON-RPC message must be a JSON object"), string(trimmed))
		return
	}
	var env rawEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		c.reportProtocolError(err, string(trimmed))
		return
	}
	hasMethod := env.Method != ""
	idVal, hasID := parseRPCID(env.ID)
	switch {
	case hasMethod && hasID:
		go c.handleInboundRequest(idVal, env.Method, env.Params)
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

func parseRPCID(raw json.RawMessage) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s, true
		}
		return nil, false
	}
	var num int64
	if err := json.Unmarshal(trimmed, &num); err == nil {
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

func (c *RPCClient) handleInboundRequest(id any, method string, params json.RawMessage) {
	reqCtx, reqCancel := context.WithCancel(c.baseCtx)
	key := rpcIDKey(id)
	c.mu.Lock()
	fn := c.onRequest
	if !c.closed {
		c.inboundCancels[key] = reqCancel
	}
	c.mu.Unlock()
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
				kctx, kcancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer kcancel()
				// 写回响应失败后强杀防止远端永久阻塞，进程已退出时忽略错误。
				_, _ = c.bridge.Kill(kctx, c.procID, true)
			}()
		}
	}
}

func (c *RPCClient) handleInboundResponse(id any, result json.RawMessage, rpcErr *RPCError) {
	var numID int64
	switch v := id.(type) {
	case int64:
		numID = v
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return
		}
		numID = n
	default:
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

func (c *RPCClient) recordStderr(chunk []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stderrTail = append(c.stderrTail, chunk...)
	if len(c.stderrTail) > maxStderrTailBytes {
		c.stderrTail = append([]byte(nil), c.stderrTail[len(c.stderrTail)-maxStderrTailBytes:]...)
	}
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
	unsub := c.unsub
	c.unsub = nil
	pending := c.pending
	c.pending = make(map[int64]*pendingRPC)
	inboundCancels := c.inboundCancels
	c.inboundCancels = make(map[string]context.CancelFunc)
	onClose := c.onClose
	c.mu.Unlock()

	c.lineMu.Lock()
	c.lineBuf = nil
	c.lineMu.Unlock()

	for _, cancelFn := range inboundCancels {
		cancelFn()
	}
	c.cancelBase()
	if unsub != nil {
		unsub()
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
