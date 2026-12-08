// client_frames.go 实现字节级 0x0A 切帧、超限流式溢出缓冲与进程事件接入。
package protocol

import (
	"bytes"
	"errors"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type flushedLineRaw struct {
	normal    string
	oversized bool
	head      []byte
	tail      []byte
	total     int
}

func (c *Client) handleProcessEvent(ev pluginapi.ProcessStdioEvent) {
	switch ev.Kind {
	case "stdout":
		chunk := enginekit.DecodeStdioChunk(ev, true)
		if len(chunk) == 0 {
			return
		}
		c.feedStdoutBytes(chunk)
	case "stderr":
		chunk := enginekit.DecodeStdioChunk(ev, false)
		if len(chunk) == 0 {
			return
		}
		c.mu.Lock()
		if !c.closed {
			c.stderrTail = enginekit.AppendValidUTF8Tail(c.stderrTail, chunk, maxStderrTailBytes)
		}
		c.mu.Unlock()
	case "error":
		c.handleTransportErrorEvent(ev)
	case "exit":
		c.handleExitEvent(ev)
	}
}

func (c *Client) handleTransportErrorEvent(ev pluginapi.ProcessStdioEvent) {
	msg := ev.Message
	if msg == "" {
		msg = "Codex process stdio transport error"
	}
	err := errors.New(msg)
	if c.logger != nil {
		c.logger.Warn("Codex stdio transport error", "procId", c.procID, "message", msg)
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	stderr := string(c.stderrTail)
	sawStdout := c.sawStdout
	c.mu.Unlock()

	exitErr := NewProcessExitError(-1, false, "", stderr, sawStdout)
	if exitErr.Reason == ExitReasonOther {
		exitErr.Message = msg
	}
	c.finalizeClose(exitErr)
	if c.onExit != nil {
		c.onExit(exitErr)
	}
	if c.onTransportError != nil {
		c.onTransportError(err)
	}
}

func (c *Client) handleExitEvent(ev pluginapi.ProcessStdioEvent) {
	var (
		tail    flushedLineRaw
		hasTail bool
	)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	tail, hasTail = c.flushCurrentLineLocked()
	c.mu.Unlock()

	if hasTail {
		if tail.oversized {
			c.handleOversizedLine(tail.head, tail.tail, tail.total)
		} else if tail.normal != "" {
			c.processDecodedLine(tail.normal)
		}
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	stderr := string(c.stderrTail)
	sawStdout := c.sawStdout
	c.mu.Unlock()

	hasExitCode := ev.Signal == "" && ev.ExitCode >= 0
	exitErr := NewProcessExitError(ev.ExitCode, hasExitCode, ev.Signal, stderr, sawStdout)
	c.finalizeClose(exitErr)
	if c.onExit != nil {
		c.onExit(exitErr)
	}
	if c.onTransportError != nil {
		c.onTransportError(exitErr)
	}
}

func (c *Client) feedStdoutBytes(chunk []byte) {
	var ready []flushedLineRaw

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.sawStdout = true
	offset := 0
	for offset < len(chunk) {
		nl := bytes.IndexByte(chunk[offset:], 0x0a)
		if nl < 0 {
			c.appendLineSegmentLocked(chunk[offset:])
			break
		}
		if nl > 0 {
			c.appendLineSegmentLocked(chunk[offset : offset+nl])
		}
		if fl, ok := c.flushCurrentLineLocked(); ok {
			ready = append(ready, fl)
		}
		offset += nl + 1
	}
	c.mu.Unlock()

	for _, item := range ready {
		if item.oversized {
			c.handleOversizedLine(item.head, item.tail, item.total)
		} else {
			c.processDecodedLine(item.normal)
		}
	}
}

func (c *Client) appendLineSegmentLocked(seg []byte) {
	if len(seg) == 0 {
		return
	}
	if c.overflowing {
		c.appendOverflowLocked(seg)
		return
	}
	if len(c.lineBuf)+len(seg) <= c.maxLineBytes {
		c.lineBuf = append(c.lineBuf, seg...)
		return
	}
	// 首次超限：切入流式溢出模式，仅保留首尾 4 KiB，防止大载荷 OOM。
	c.overflowing = true
	c.overflowHead = nil
	c.overflowTail = nil
	c.overflowTotalBytes = 0
	prev := c.lineBuf
	c.lineBuf = nil
	c.appendOverflowLocked(prev)
	c.appendOverflowLocked(seg)
}

func (c *Client) appendOverflowLocked(seg []byte) {
	if len(seg) == 0 {
		return
	}
	c.overflowTotalBytes += len(seg)
	if len(c.overflowHead) < peekWindowBytes {
		take := peekWindowBytes - len(c.overflowHead)
		if take > len(seg) {
			take = len(seg)
		}
		c.overflowHead = append(c.overflowHead, seg[:take]...)
	}
	c.overflowTail = appendBoundedTail(c.overflowTail, seg, peekWindowBytes)
}

func (c *Client) flushCurrentLineLocked() (flushedLineRaw, bool) {
	if c.overflowing {
		head := c.overflowHead
		tail := c.overflowTail
		total := c.overflowTotalBytes
		if len(tail) > 0 && tail[len(tail)-1] == 0x0d {
			tail = tail[:len(tail)-1]
			total--
		}
		c.resetLineStateLocked()
		if total <= c.maxLineBytes && len(head) == total {
			return flushedLineRaw{normal: string(head)}, true
		}
		return flushedLineRaw{oversized: true, head: head, tail: tail, total: total}, true
	}
	if len(c.lineBuf) == 0 {
		return flushedLineRaw{}, false
	}
	full := stripTrailingCR(c.lineBuf)
	c.lineBuf = nil
	if len(full) == 0 {
		return flushedLineRaw{}, false
	}
	return flushedLineRaw{normal: string(full)}, true
}

func (c *Client) resetLineStateLocked() {
	c.lineBuf = nil
	c.overflowing = false
	c.overflowHead = nil
	c.overflowTail = nil
	c.overflowTotalBytes = 0
}

func stripTrailingCR(b []byte) []byte {
	if len(b) > 0 && b[len(b)-1] == 0x0d {
		return b[:len(b)-1]
	}
	return b
}

func appendBoundedTail(existing, chunk []byte, maxBytes int) []byte {
	if len(chunk) >= maxBytes {
		out := make([]byte, maxBytes)
		copy(out, chunk[len(chunk)-maxBytes:])
		return out
	}
	combined := append(existing, chunk...)
	if len(combined) <= maxBytes {
		return combined
	}
	out := make([]byte, maxBytes)
	copy(out, combined[len(combined)-maxBytes:])
	return out
}
