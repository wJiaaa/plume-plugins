// pty_bridge.go 将 SSH PTYConn 双向字节流桥接至宿主通用 terminal.stream 能力，
// 内置 12ms 输出合帧与 180 KiB 分片上限，处理 input/resize/detach 事件并保证零泄漏退出。
package sshplugin

import (
	"context"
	"encoding/base64"
	"io"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.ssh/internal/sshcore"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// ptyCoalesceInterval 控制在 8–16ms 推荐区间内，降低小包回显 JSON-RPC 帧率并保证交互跟手。
	ptyCoalesceInterval = 12 * time.Millisecond
	ptyReadBufSize      = 32 * 1024
)

type ptyBridge struct {
	streamID string
	pty      *sshcore.PTYConn
	host     *pluginsdk.Host
	cancel   context.CancelFunc
	unsub    func()
	done     chan struct{}
	once     sync.Once
}

func (s *Service) attachPTYBridge(ctx context.Context, host *pluginsdk.Host, ls *sshcore.LiveSession, cols, rows int) error {
	if host == nil || ls == nil {
		return nil
	}
	pty := ls.PTY()
	if pty == nil || pty.Closed() {
		return sshcore.ErrPTYUnavailable
	}
	if cols <= 0 {
		cols = 100
	}
	if rows <= 0 {
		rows = 30
	}
	streamID := ls.ID
	if err := host.TerminalStream().Open(ctx, pluginapi.TerminalStreamOpenRequest{
		StreamID: streamID,
		Title:    ls.HostName,
		Cols:     cols,
		Rows:     rows,
	}); err != nil {
		return err
	}

	bCtx, cancel := context.WithCancel(s.lifeCtx)
	b := &ptyBridge{
		streamID: streamID,
		pty:      pty,
		host:     host,
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	b.unsub = host.TerminalStream().OnEvent(streamID, func(ev pluginapi.TerminalStreamEvent) {
		switch ev.Kind {
		case "input":
			if ev.DataBase64 == "" {
				return
			}
			raw, err := base64.StdEncoding.DecodeString(ev.DataBase64)
			if err != nil || len(raw) == 0 {
				return
			}
			_, _ = pty.Write(raw)
		case "resize":
			if ev.Cols > 0 && ev.Rows > 0 {
				_ = pty.Resize(ev.Cols, ev.Rows)
			}
		case "detach":
			b.stop()
		}
	})

	s.bridgeMu.Lock()
	if prev := s.bridges[streamID]; prev != nil {
		prev.stop()
	}
	s.bridges[streamID] = b
	s.bridgeMu.Unlock()

	go s.pumpPTYToStream(bCtx, b)
	return nil
}

func (s *Service) stopPTYBridge(streamID string) {
	s.bridgeMu.Lock()
	b := s.bridges[streamID]
	delete(s.bridges, streamID)
	s.bridgeMu.Unlock()
	if b != nil {
		b.stop()
	}
}

func (s *Service) stopAllPTYBridges() {
	s.bridgeMu.Lock()
	list := make([]*ptyBridge, 0, len(s.bridges))
	for id, b := range s.bridges {
		list = append(list, b)
		delete(s.bridges, id)
	}
	s.bridgeMu.Unlock()
	for _, b := range list {
		b.stop()
	}
}

func (b *ptyBridge) stop() {
	b.once.Do(func() {
		if b.unsub != nil {
			b.unsub()
		}
		b.cancel()
	})
}

func (s *Service) pumpPTYToStream(ctx context.Context, b *ptyBridge) {
	defer close(b.done)
	defer func() {
		b.stop()
		s.bridgeMu.Lock()
		if s.bridges[b.streamID] == b {
			delete(s.bridges, b.streamID)
		}
		s.bridgeMu.Unlock()

		exitCode := 0
		if code, ok := b.pty.ExitCode(); ok {
			exitCode = code
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = b.host.TerminalStream().Close(closeCtx, b.streamID, exitCode, "pty_eof")
	}()

	chunkCh := make(chan []byte, 16)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer close(chunkCh)
		buf := make([]byte, ptyReadBufSize)
		for {
			n, err := b.pty.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case chunkCh <- cp:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				if err != io.EOF {
					return
				}
				return
			}
		}
	}()

	flushBuf := make([]byte, 0, pluginapi.MaxTerminalChunkBytes)
	var hl ptyHighlighter
	var timer *time.Timer
	var timerCh <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerCh = nil
		}
	}
	defer stopTimer()

	flush := func() bool {
		if len(flushBuf) == 0 {
			return true
		}
		payload := hl.Process(flushBuf, s.currentSettings().TerminalHighlight)
		off := 0
		for off < len(payload) {
			end := off + pluginapi.MaxTerminalChunkBytes
			if end > len(payload) {
				end = len(payload)
			}
			if err := b.host.TerminalStream().WriteOutput(ctx, b.streamID, payload[off:end]); err != nil {
				return false
			}
			off = end
		}
		flushBuf = flushBuf[:0]
		return true
	}

	for {
		select {
		case <-ctx.Done():
			_ = b.pty.Close()
			<-readDone
			return
		case data, ok := <-chunkCh:
			if !ok {
				_ = flush()
				return
			}
			// 若追加后超出单帧上限，先立即冲刷已有数据再写入新块，确保高吞吐场景下不丢字节。
			if len(flushBuf)+len(data) > pluginapi.MaxTerminalChunkBytes && len(flushBuf) > 0 {
				stopTimer()
				if !flush() {
					_ = b.pty.Close()
					return
				}
			}
			if len(data) >= pluginapi.MaxTerminalChunkBytes {
				stopTimer()
				flushBuf = append(flushBuf, data...)
				if !flush() {
					_ = b.pty.Close()
					return
				}
				continue
			}
			flushBuf = append(flushBuf, data...)
			if timerCh == nil {
				if timer == nil {
					timer = time.NewTimer(ptyCoalesceInterval)
				} else {
					timer.Reset(ptyCoalesceInterval)
				}
				timerCh = timer.C
			}
		case <-timerCh:
			timerCh = nil
			if !flush() {
				_ = b.pty.Close()
				return
			}
		}
	}
}
