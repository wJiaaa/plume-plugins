// jsonrpc_write.go 实现 JSON-RPC 2.0 传输层出站帧序列化、32 MiB 帧长检查、
// 180 KiB 分片退避写入与半帧写入失败立即关流。
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// writeMessage 串行编码 JSON 帧并按 MaxStdioChunkBytes 自动分片写入 stdin，遇到 quota_exceeded/busy 时退避重试。
func (c *RPCClient) writeMessage(ctx context.Context, msg any) error {
	if c.IsClosed() {
		c.mu.Lock()
		err := c.closedErrLocked()
		c.mu.Unlock()
		return err
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if len(raw) > c.maxLineBytes {
		return &RPCError{
			Code:    JSONRPCInvalidParams,
			Message: fmt.Sprintf("outbound ACP JSON-RPC frame exceeded limit (%d > %d bytes)", len(raw), c.maxLineBytes),
		}
	}

	var partialErr error
	c.writeMu.Lock()
	for offset := 0; offset < len(raw); {
		end := offset + pluginapi.MaxStdioChunkBytes
		if end > len(raw) {
			end = len(raw)
		}
		if err = c.writeChunkWithRetry(ctx, raw[offset:end]); err != nil {
			if offset > 0 {
				partialErr = err
			}
			break
		}
		offset = end
	}
	c.writeMu.Unlock()
	if partialErr != nil {
		// 帧已写入部分字节且未以 \n 结束，必须立即关闭连接防止后续帧破坏 NDJSON 流。
		c.closeInternal(CloseInfo{Reason: "partial_write_failed", Err: partialErr})
	}
	return err
}

func (c *RPCClient) writeChunkWithRetry(ctx context.Context, chunk []byte) error {
	for attempt := 0; ; attempt++ {
		if c.IsClosed() {
			c.mu.Lock()
			err := c.closedErrLocked()
			c.mu.Unlock()
			return err
		}
		_, err := c.bridge.Write(ctx, c.procID, chunk)
		if err == nil {
			return nil
		}
		wait, retryable := retryableWriteWait(err, attempt)
		if !retryable || attempt >= writeMaxRetries || c.IsClosed() {
			return err
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-c.closedCh:
			timer.Stop()
			c.mu.Lock()
			cerr := c.closedErrLocked()
			c.mu.Unlock()
			return cerr
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

func retryableWriteWait(err error, attempt int) (time.Duration, bool) {
	var perr *pluginapi.Error
	if !errors.As(err, &perr) {
		return 0, false
	}
	if perr.Code != pluginapi.CodeQuotaExceeded && perr.Code != pluginapi.CodeBusy {
		return 0, false
	}
	if perr.RetryAfterMs > 0 {
		d := time.Duration(perr.RetryAfterMs) * time.Millisecond
		if d > writeRetryMaxWait {
			d = writeRetryMaxWait
		}
		return d, true
	}
	d := writeRetryBase << attempt
	if d > writeRetryMaxBackoff {
		d = writeRetryMaxBackoff
	}
	return d, true
}
