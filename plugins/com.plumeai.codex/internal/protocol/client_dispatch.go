// client_dispatch.go 实现完整帧与超限帧的 JSON-RPC 分发及服务端反向请求回复。
package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

func (c *Client) handleOversizedLine(headBuf, tailBuf []byte, totalBytes int) {
	head := string(headBuf)
	tail := string(enginekit.AppendValidUTF8Tail(nil, tailBuf, peekWindowBytes))
	peek := PeekOversizedWindows(head, tail)

	if peek.HasID && peek.Method == "" {
		c.mu.Lock()
		entry, ok := c.pending[peek.ID.Key]
		if ok {
			delete(c.pending, peek.ID.Key)
		}
		c.mu.Unlock()
		if ok {
			entry.ch <- pendingReply{err: &ResponseTooLargeError{
				Method:       entry.method,
				RequestID:    peek.ID,
				LineBytes:    totalBytes,
				MaxLineBytes: c.maxLineBytes,
			}}
		} else if c.logger != nil {
			c.logger.Warn("Dropped oversized JSON-RPC response for unknown id", "id", peek.ID.String(), "length", totalBytes)
		}
		return
	}

	if peek.Method != "" && !peek.HasID {
		ev := OversizedNotification{
			Method:     peek.Method,
			ThreadID:   peek.ThreadID,
			TurnID:     peek.TurnID,
			ItemID:     peek.ItemID,
			ItemType:   peek.ItemType,
			ItemStatus: peek.ItemStatus,
			Turn:       peek.Turn,
			Length:     totalBytes,
		}
		if c.onOversizedNotification != nil {
			c.onOversizedNotification(ev)
		}
		return
	}

	if peek.HasID && peek.Method != "" {
		if c.logger != nil {
			c.logger.Warn("Rejected oversized server request", "id", peek.ID.String(), "method", peek.Method, "length", totalBytes)
		}
		go c.sendServerResponseError(
			peek.ID,
			CodeInternalError,
			fmt.Sprintf("Server request %q exceeded maxLineBytes (%d > %d)", peek.Method, totalBytes, c.maxLineBytes),
			nil,
		)
		return
	}

	if c.logger != nil {
		c.logger.Warn("Ignored unrecognized oversized JSON-RPC line", "length", totalBytes)
	}
}

func (c *Client) processDecodedLine(line string) {
	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &rawObj); err != nil || rawObj == nil {
		if c.logger != nil {
			preview := line
			if len(preview) > 120 {
				preview = preview[:120]
			}
			c.logger.Warn("Ignored malformed or non-object JSON-RPC frame", "preview", preview)
		}
		return
	}

	id, hasID := ParseRPCID(rawObj["id"])
	var method string
	if rawMethod, ok := rawObj["method"]; ok {
		_ = json.Unmarshal(rawMethod, &method)
	}
	hasMethod := method != ""

	if hasID && hasMethod {
		c.dispatchServerRequest(method, decodeParamsMap(rawObj["params"]), id)
		return
	}
	if hasID && !hasMethod {
		c.dispatchResponse(id, rawObj)
		return
	}
	if !hasID && hasMethod {
		if c.onNotification != nil {
			c.onNotification(method, decodeParamsMap(rawObj["params"]))
		}
		return
	}
	if c.logger != nil {
		c.logger.Warn("Ignored JSON-RPC frame without valid id or method")
	}
}

func (c *Client) dispatchResponse(id RPCID, rawObj map[string]json.RawMessage) {
	c.mu.Lock()
	entry, ok := c.pending[id.Key]
	if ok {
		delete(c.pending, id.Key)
	}
	c.mu.Unlock()
	if !ok {
		return
	}

	if rawErr, exists := rawObj["error"]; exists && len(bytes.TrimSpace(rawErr)) > 0 && string(bytes.TrimSpace(rawErr)) != "null" {
		var errObj struct {
			Code    *int   `json:"code"`
			Message string `json:"message"`
			Data    any    `json:"data"`
		}
		_ = json.Unmarshal(rawErr, &errObj)
		code := CodeInternalError
		if errObj.Code != nil {
			code = *errObj.Code
		}
		msg := errObj.Message
		if msg == "" {
			msg = fmt.Sprintf("Codex RPC %q failed with code %d", entry.method, code)
		}
		entry.ch <- pendingReply{err: &RPCError{Code: code, Message: msg, Method: entry.method, Data: errObj.Data}}
		return
	}

	entry.ch <- pendingReply{result: rawObj["result"]}
}

func (c *Client) dispatchServerRequest(method string, params map[string]any, reqID RPCID) {
	if c.onServerRequest == nil {
		go c.sendServerResponseError(reqID, CodeMethodNotFound, "Method not found: "+method, nil)
		return
	}
	go func() {
		result, err := c.onServerRequest(c.lifeCtx, method, params, reqID)
		if c.IsClosed() {
			return
		}
		if err != nil {
			var rpcErr *RPCError
			if errors.As(err, &rpcErr) {
				c.sendServerResponseError(reqID, rpcErr.Code, rpcErr.Message, rpcErr.Data)
				return
			}
			c.sendServerResponseError(reqID, CodeInternalError, err.Error(), nil)
			return
		}
		if werr := c.writeFrame(c.lifeCtx, map[string]any{"id": reqID.Raw, "result": result}); werr != nil && c.logger != nil {
			c.logger.Warn("Failed to send JSON-RPC server response", "id", reqID.String(), "error", werr.Error())
		}
	}()
}

func (c *Client) sendServerResponseError(reqID RPCID, code int, msg string, data any) {
	if c.IsClosed() {
		return
	}
	errObj := map[string]any{"code": code, "message": msg}
	if data != nil {
		errObj["data"] = data
	}
	if err := c.writeFrame(c.lifeCtx, map[string]any{"id": reqID.Raw, "error": errObj}); err != nil && c.logger != nil {
		c.logger.Warn("Failed to send JSON-RPC error response", "id", reqID.String(), "code", code, "error", err.Error())
	}
}

func decodeParamsMap(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}
