// client_frames.go 实现原生管道读取循环、字节级 0x0A 切帧、超限流式溢出缓冲与进程退出收敛。
package protocol

import (
	"bytes"
	"errors"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const pipeDrainTimeout = 2 * time.Second

type flushedLineRaw struct {
	normal    string
	oversized bool
	head      []byte
	tail      []byte
	total     int
}

func (c *Client) readStdoutLoop(r io.ReadCloser, done chan<- struct{}) {
	defer func() {
		_ = r.Close()
		close(done)
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.feedStdoutBytes(buf[:n])
		}
		if err != nil {
			c.flushPendingStdoutTail()
			return
		}
	}
}

func (c *Client) readStderrLoop(r io.ReadCloser, done chan<- struct{}) {
	defer func() {
		_ = r.Close()
		close(done)
	}()
	buf := make([]byte, 8*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.mu.Lock()
			if !c.closed {
				c.stderrTail = enginekit.AppendValidUTF8Tail(c.stderrTail, buf[:n], maxStderrTailBytes)
			}
			c.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (c *Client) waitProcessLoop(stdoutDone, stderrDone <-chan struct{}) {
	waitErr := c.proc.Wait()
	// 等待管道读协程排干已缓冲的末尾 stdout/stderr 字节，防止 sqlite 诊断信息或末尾响应被截断。
	waitPipeDrain(stdoutDone, pipeDrainTimeout)
	waitPipeDrain(stderrDone, pipeDrainTimeout)
	c.handleProcessExit(waitErr)
}

func waitPipeDrain(done <-chan struct{}, timeout time.Duration) {
	if done == nil {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (c *Client) flushPendingStdoutTail() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	tail, hasTail := c.flushCurrentLineLocked()
	c.mu.Unlock()
	if !hasTail {
		return
	}
	if tail.oversized {
		c.handleOversizedLine(tail.head, tail.tail, tail.total)
	} else if tail.normal != "" {
		c.processDecodedLine(tail.normal)
	}
}

func (c *Client) handleProcessExit(waitErr error) {
	c.flushPendingStdoutTail()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	stderr := string(c.stderrTail)
	sawStdout := c.sawStdout
	c.mu.Unlock()

	exitCode, hasExitCode, signal := extractProcessExitInfo(waitErr)
	exitErr := NewProcessExitError(exitCode, hasExitCode, signal, stderr, sawStdout)
	if exitErr.Reason == ExitReasonOther && !hasExitCode && signal == "" && waitErr != nil {
		if msg := strings.TrimSpace(waitErr.Error()); msg != "" {
			exitErr.Message = msg
		}
	}
	c.finalizeClose(exitErr)
	if c.onExit != nil {
		c.onExit(exitErr)
	}
	if c.onTransportError != nil {
		c.onTransportError(exitErr)
	}
}

func extractProcessExitInfo(waitErr error) (exitCode int, hasExitCode bool, signal string) {
	if waitErr == nil {
		return 0, true, ""
	}
	var status ProcessExitStatus
	if errors.As(waitErr, &status) {
		sig := strings.TrimSpace(status.Signal())
		code := status.ExitCode()
		return code, sig == "" && code >= 0, sig
	}
	var execExit *exec.ExitError
	if errors.As(waitErr, &execExit) {
		if code := execExit.ExitCode(); code >= 0 {
			return code, true, ""
		}
		if msg := strings.TrimSpace(execExit.Error()); strings.HasPrefix(msg, "signal: ") {
			return -1, false, strings.TrimSpace(strings.TrimPrefix(msg, "signal: "))
		}
		return -1, false, ""
	}
	return -1, false, ""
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
