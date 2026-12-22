//go:build windows

// agent_windows.go 纯 Go 零 cgo 打开 Windows OpenSSH 命名管道（\\.\pipe\openssh-ssh-agent）实现 ssh-agent 连接。
package sshcore

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const defaultWinSSHAgentPipe = `\\.\pipe\openssh-ssh-agent`

type winPipeAddr string

func (a winPipeAddr) Network() string { return "pipe" }
func (a winPipeAddr) String() string  { return string(a) }

type winNamedPipeConn struct {
	mu     sync.Mutex
	handle windows.Handle
	addr   winPipeAddr
	closed bool
}

func dialSSHAgent() (net.Conn, error) {
	pipePath := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK"))
	if pipePath == "" || !strings.HasPrefix(pipePath, `\\`) {
		pipePath = defaultWinSSHAgentPipe
	}
	namePtr, err := windows.UTF16PtrFromString(pipePath)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		namePtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return nil, err
	}
	return &winNamedPipeConn{handle: h, addr: winPipeAddr(pipePath)}, nil
}

func (c *winNamedPipeConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	h, closed := c.handle, c.closed
	c.mu.Unlock()
	if closed || h == 0 || h == windows.InvalidHandle {
		return 0, io.EOF
	}
	var done uint32
	err := windows.ReadFile(h, b, &done, nil)
	if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
		return int(done), io.EOF
	}
	return int(done), err
}

func (c *winNamedPipeConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	h, closed := c.handle, c.closed
	c.mu.Unlock()
	if closed || h == 0 || h == windows.InvalidHandle {
		return 0, net.ErrClosed
	}
	var done uint32
	err := windows.WriteFile(h, b, &done, nil)
	return int(done), err
}

func (c *winNamedPipeConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	h := c.handle
	c.handle = 0
	c.mu.Unlock()
	if h != 0 && h != windows.InvalidHandle {
		return windows.CloseHandle(h)
	}
	return nil
}

func (c *winNamedPipeConn) LocalAddr() net.Addr              { return c.addr }
func (c *winNamedPipeConn) RemoteAddr() net.Addr             { return c.addr }
func (c *winNamedPipeConn) SetDeadline(time.Time) error      { return nil }
func (c *winNamedPipeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *winNamedPipeConn) SetWriteDeadline(time.Time) error { return nil }
