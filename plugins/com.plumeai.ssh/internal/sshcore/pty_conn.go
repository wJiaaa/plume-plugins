// pty_conn.go 实现适配 mygo/plugins/terminal.Options.Conn 的 PTYConn、原生终端直连绑定 AttachTerminal 与双层脱敏有界 Exec。
package sshcore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// TrimAndRedactTerminalTail 截取终端末 maxLines 行非空文本，并依次执行主机密文库与通用凭据脱敏。
func TrimAndRedactTerminalTail(store *Store, rawText string, maxLines int) string {
	raw := strings.ReplaceAll(rawText, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	excerpt := strings.TrimSpace(strings.Join(lines, "\n"))
	if excerpt == "" {
		return ""
	}
	if store != nil {
		excerpt = store.RedactHostSecrets(excerpt)
	}
	return RedactText(excerpt)
}

// PTYConn 包装交互式 SSH PTY 通道与合并后的 stdout/stderr 流，
// 直接契合 mygo/plugins/terminal.Options.Conn 契约，并捕获远端 shell 真实退出码。
type PTYConn struct {
	mu       sync.Mutex
	session  *ssh.Session
	stdin    io.WriteCloser
	reader   io.Reader
	pr       *io.PipeReader
	pw       *io.PipeWriter
	closed   bool
	exited   bool
	exitCode int
	onExit   func(int)
	exitOnce sync.Once
}

// Read 读取远端 PTY 合并后的标准输出与标准错误流。
func (p *PTYConn) Read(b []byte) (int, error) {
	return p.reader.Read(b)
}

// Write 将本地终端输入写入远端 PTY 标准输入。
func (p *PTYConn) Write(b []byte) (int, error) {
	p.mu.Lock()
	if p.closed || p.stdin == nil {
		p.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	stdin := p.stdin
	p.mu.Unlock()
	return stdin.Write(b)
}

// Resize 将本地终端视口尺寸变更转发给远端 PTY（WindowChange 参数顺序为 rows, cols）。
func (p *PTYConn) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	p.mu.Lock()
	sess, closed := p.session, p.closed
	p.mu.Unlock()
	if closed || sess == nil {
		return io.ErrClosedPipe
	}
	return sess.WindowChange(rows, cols)
}

// Closed 报告当前 PTY 通道是否已关闭。
func (p *PTYConn) Closed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// ExitCode 返回远端 PTY 会话已捕获的退出码及是否已退出（未退出时返回 0, false）。
func (p *PTYConn) ExitCode() (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exitCode, p.exited
}

// SetOnExit 注册远端 PTY 退出时的退出码回调；若远端已退出则立即在锁外触发一次。
func (p *PTYConn) SetOnExit(fn func(int)) {
	if p == nil || fn == nil {
		return
	}
	p.mu.Lock()
	if p.exited {
		code := p.exitCode
		p.mu.Unlock()
		fn(code)
		return
	}
	p.onExit = fn
	p.mu.Unlock()
}

func (p *PTYConn) notifyExit(code int) {
	p.exitOnce.Do(func() {
		p.mu.Lock()
		p.exited = true
		p.exitCode = code
		cb := p.onExit
		p.onExit = nil
		p.mu.Unlock()
		if cb != nil {
			cb(code)
		}
	})
}

func extractPTYExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitStatus()
	}
	return -1
}

// Close 关闭远端 PTY 会话及本地管道，确保底层读协程立即退出。
func (p *PTYConn) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	stdin, sess, pr, pw := p.stdin, p.session, p.pr, p.pw
	p.mu.Unlock()

	var errs []error
	if stdin != nil {
		// 忽略二次关闭管道时的无害错误。
		_ = stdin.Close()
	}
	if sess != nil {
		if err := sess.Close(); err != nil && !errors.Is(err, io.EOF) {
			errs = append(errs, err)
		}
	}
	if pw != nil {
		_ = pw.Close()
	}
	if pr != nil {
		_ = pr.Close()
	}
	return errors.Join(errs...)
}

func openPTYConn(client *ssh.Client, cols, rows int) (*PTYConn, error) {
	sess, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("ssh: new pty session: %w", err)
	}
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := sess.RequestPty("xterm-256color", rows, cols, modes); err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("ssh: request pty: %w", err)
	}
	// 尽力请求 UTF-8 语言环境，若远端 sshd 未开放 AcceptEnv 则静默忽略。
	_ = sess.Setenv("LANG", "en_US.UTF-8")
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	pr, pw := io.Pipe()
	sess.Stdout = pw
	sess.Stderr = pw
	if err := sess.Shell(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		_ = sess.Close()
		return nil, fmt.Errorf("ssh: start shell: %w", err)
	}
	conn := &PTYConn{
		session: sess,
		stdin:   stdin,
		reader:  pr,
		pr:      pr,
		pw:      pw,
	}
	go func() {
		waitErr := sess.Wait()
		conn.notifyExit(extractPTYExitCode(waitErr))
		_ = pw.Close()
	}()
	return conn, nil
}

// Exec 在活跃 SSH 连接上开独立子通道执行单条命令，带超时、取消、输出上限、双层脱敏与「未知」状态判定。
func (ls *LiveSession) Exec(ctx context.Context, command string, maxBytes int) ExecOutcome {
	start := time.Now()
	if maxBytes <= 0 {
		maxBytes = DefaultExecOutputLimit
	}
	ls.mu.RLock()
	client, connected := ls.client, ls.connected
	ls.mu.RUnlock()
	if !connected || client == nil {
		return ExecOutcome{
			Unknown:    true,
			UnknownWhy: "disconnected",
			DurationMS: time.Since(start).Milliseconds(),
			Err:        ErrSessionNotFound,
		}
	}

	sess, err := client.NewSession()
	if err != nil {
		ls.markDisconnected()
		return ExecOutcome{
			Unknown:    true,
			UnknownWhy: "disconnected",
			DurationMS: time.Since(start).Milliseconds(),
			Err:        err,
		}
	}
	defer func() { _ = sess.Close() }()

	capBuf := limitedBuffer{limit: maxBytes}
	sess.Stdout = &capBuf
	sess.Stderr = &capBuf

	if err := sess.Start(command); err != nil {
		return ExecOutcome{
			Unknown:    true,
			UnknownWhy: "disconnected",
			DurationMS: time.Since(start).Milliseconds(),
			Err:        err,
		}
	}

	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()

	var waitErr error
	aborted := false
	select {
	case waitErr = <-done:
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGKILL)
		_ = sess.Close()
		waitErr = ctx.Err()
		aborted = true
	}

	// 因为远端输出可能回显主机库明文密码或通用令牌，所以必须先按主机库密码脱敏再经全局 redact.Text 净化。
	rawOut := capBuf.String()
	if ls.store != nil {
		rawOut = ls.store.RedactHostSecrets(rawOut)
	}
	out := ExecOutcome{
		Output:     RedactText(rawOut),
		Truncated:  capBuf.isTruncated(),
		DurationMS: time.Since(start).Milliseconds(),
	}
	if aborted {
		out.Unknown = true
		out.UnknownWhy = "timeout"
		out.Err = waitErr
		return out
	}
	if waitErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(waitErr, &exitErr) {
			out.ExitCode = exitErr.ExitStatus()
		} else {
			out.Unknown = true
			out.UnknownWhy = "disconnected"
			out.Err = waitErr
			return out
		}
	}
	if out.Truncated {
		out.Unknown = true
		out.UnknownWhy = "output_limit"
	}
	return out
}

type limitedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *limitedBuffer) isTruncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}
