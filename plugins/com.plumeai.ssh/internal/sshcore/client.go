// client.go 实现租约绑定的纯 Go SSH 连接池、严格 TOFU KnownHosts 指纹核验与连接关闭通知。
package sshcore

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// LiveSession 表示连接池中的一条活跃 SSH 连接及其交互 PTY 通道、租约归属与关闭通知。
type LiveSession struct {
	ID          string
	HostID      string
	HostName    string
	Group       string
	User        string
	Addr        string
	Fingerprint string
	ConnectedAt int64

	mu           sync.RWMutex
	store        *Store
	client       *ssh.Client
	releaseJumps func()
	pty          *PTYConn
	sftpMu       sync.Mutex
	sftpCli      *SFTPClient
	connected    bool
	closed       bool
	exitCode     int
	hasExitCode  bool
	metrics      MetricsSnapshot
	done         chan struct{}
	closedOnce   sync.Once
	exitOnce     sync.Once
	onRemoteExit func(int)
	nextCloseID  uint64
	onClose      map[uint64]func()
}

// Snapshot 返回脱敏只读会话快照。
func (ls *LiveSession) Snapshot() SessionSnapshot {
	ls.mu.RLock()
	defer ls.mu.RUnlock()
	return SessionSnapshot{
		ConnectionID: ls.ID,
		HostID:       ls.HostID,
		HostName:     ls.HostName,
		Group:        ls.Group,
		User:         ls.User,
		Addr:         ls.Addr,
		Fingerprint:  ls.Fingerprint,
		Connected:    ls.connected,
		ConnectedAt:  ls.ConnectedAt,
		Metrics:      ls.metrics,
	}
}

// Done 返回在会话断开、关闭或租约撤销时立即关闭的只读通道。
func (ls *LiveSession) Done() <-chan struct{} {
	return ls.done
}

// OnClose 注册会话关闭时触发的回调并返回幂等取消注册函数；若会话已关闭则立即锁外触发一次。
func (ls *LiveSession) OnClose(fn func()) func() {
	if fn == nil {
		return func() {}
	}
	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		fn()
		return func() {}
	}
	ls.nextCloseID++
	id := ls.nextCloseID
	if ls.onClose == nil {
		ls.onClose = map[uint64]func(){}
	}
	ls.onClose[id] = fn
	ls.mu.Unlock()

	return func() {
		ls.mu.Lock()
		delete(ls.onClose, id)
		ls.mu.Unlock()
	}
}

// PTY 返回当前会话绑定的交互终端连接句柄。
func (ls *LiveSession) PTY() *PTYConn {
	ls.mu.RLock()
	defer ls.mu.RUnlock()
	return ls.pty
}

// SetMetrics 更新该连接最近一次监控指标。
func (ls *LiveSession) SetMetrics(m MetricsSnapshot) {
	ls.mu.Lock()
	ls.metrics = m
	ls.mu.Unlock()
}

// OpenSFTP 在当前活跃 SSH 连接上开启 SFTP v3 子系统会话。
func (ls *LiveSession) OpenSFTP(ctx context.Context) (*SFTPClient, error) {
	ls.mu.RLock()
	client, connected := ls.client, ls.connected
	ls.mu.RUnlock()
	if !connected || client == nil {
		return nil, ErrSessionNotFound
	}
	return DialSFTP(ctx, client)
}

func (ls *LiveSession) markDisconnected() {
	ls.mu.Lock()
	ls.connected = false
	ls.mu.Unlock()
}

// SetOnRemoteExit 注册远端 PTY 退出或底层传输意外断开的退出码回调；若已发生远端断开则立即在锁外触发一次。
func (ls *LiveSession) SetOnRemoteExit(fn func(int)) {
	if ls == nil || fn == nil {
		return
	}
	ls.mu.Lock()
	if ls.hasExitCode {
		code := ls.exitCode
		ls.mu.Unlock()
		fn(code)
		return
	}
	ls.onRemoteExit = fn
	ls.mu.Unlock()
}

// MarkDisconnected 将会话标记为已断开并幂等触发远端退出回调（主动 Close 后调用不重复触发）。
func (ls *LiveSession) MarkDisconnected(exitCode int) {
	if ls == nil {
		return
	}
	ls.notifyRemoteExit(exitCode)
}

func (ls *LiveSession) notifyRemoteExit(exitCode int) {
	ls.exitOnce.Do(func() {
		ls.mu.Lock()
		if ls.closed {
			ls.mu.Unlock()
			return
		}
		ls.connected = false
		ls.exitCode = exitCode
		ls.hasExitCode = true
		cb := ls.onRemoteExit
		ls.onRemoteExit = nil
		ls.mu.Unlock()
		if cb != nil {
			cb(exitCode)
		}
	})
}

// Close 幂等关闭 PTY、底层 SSH TCP 连接与 Done 通道，并在锁外触发全部已注册的 OnClose 回调。
func (ls *LiveSession) Close() error {
	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		return nil
	}
	ls.connected = false
	ls.closed = true
	pty := ls.pty
	client := ls.client
	releaseJumps := ls.releaseJumps
	ls.pty = nil
	ls.client = nil
	ls.releaseJumps = nil
	var callbacks []func()
	if len(ls.onClose) > 0 {
		callbacks = make([]func(), 0, len(ls.onClose))
		for _, fn := range ls.onClose {
			callbacks = append(callbacks, fn)
		}
		ls.onClose = nil
	}
	ls.mu.Unlock()

	ls.sftpMu.Lock()
	sharedSFTP := ls.sftpCli
	ls.sftpCli = nil
	ls.sftpMu.Unlock()

	// 因为外部监听 Done 或 OnClose 后可能立刻断言 PTY 已断开，所以先关闭 SFTP、PTY、主连接与跳板连接再通知等待方。
	var errs []error
	if sharedSFTP != nil {
		_ = sharedSFTP.Close()
	}
	if pty != nil {
		if err := pty.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if client != nil {
		if err := client.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	if releaseJumps != nil {
		releaseJumps()
	}
	ls.closedOnce.Do(func() {
		close(ls.done)
	})
	for _, fn := range callbacks {
		fn()
	}
	return errors.Join(errs...)
}

// Pool 管理所有活跃的 SSH 终端会话，并实现严格 TOFU KnownHosts 校验与按租约回收。
type Pool struct {
	mu       sync.RWMutex
	store    *Store
	sessions map[string]*LiveSession
	order    []string
	timeout  time.Duration
}

// NewPool 创建绑定指定加密主机库的 SSH 连接池。
func NewPool(store *Store) *Pool {
	return &Pool{
		store:    store,
		sessions: map[string]*LiveSession{},
		timeout:  DefaultDialTimeout,
	}
}

// SetDialTimeout 配置默认建连超时时间。
func (p *Pool) SetDialTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	p.mu.Lock()
	p.timeout = d
	p.mu.Unlock()
}

// ConnectOptions 控制单次 SSH 建连时的 PTY 初始尺寸与可选的未知指纹核验回调。
type ConnectOptions struct {
	Cols          int
	Rows          int
	AcceptUnknown func(addr, keyType, fingerprint string) bool
	DialTimeout   time.Duration
	SkipPTY       bool
	// Ephemeral 为 true 时不将新建连接注册进全局可见连接池。
	Ephemeral bool
}

// Connect 根据 lease 与 hostID 建立严格 TOFU 认证的 SSH 连接及可选 PTY 通道，并在成功后更新最近连接时间。
func (p *Pool) Connect(ctx context.Context, hostID string, opts ConnectOptions) (*LiveSession, error) {
	if p.store == nil {
		return nil, ErrHostNotFound
	}
	h, ok := p.store.getSecretHost(ctx, strings.TrimSpace(hostID))
	if !ok {
		return nil, ErrHostNotFound
	}
	return p.connectHost(ctx, h, opts)
}

func (p *Pool) connectHost(ctx context.Context, h Host, opts ConnectOptions) (*LiveSession, error) {
	endpoint := h.Endpoint()
	client, verifiedFP, releaseJumps, err := p.dialSSHClient(ctx, h, opts)
	if err != nil {
		return nil, err
	}

	var ptyConn *PTYConn
	if !opts.SkipPTY {
		cols, rows := opts.Cols, opts.Rows
		if cols <= 0 {
			cols = 100
		}
		if rows <= 0 {
			rows = 30
		}
		ptyConn, err = openPTYConn(client, cols, rows)
		if err != nil {
			_ = client.Close()
			if releaseJumps != nil {
				releaseJumps()
			}
			return nil, err
		}
	}

	ls := &LiveSession{
		ID:           "ssh-" + randomShortHex(),
		HostID:       h.ID,
		HostName:     h.Name,
		Group:        h.Group,
		User:         h.User,
		Addr:         endpoint,
		Fingerprint:  verifiedFP,
		ConnectedAt:  time.Now().UnixMilli(),
		store:        p.store,
		client:       client,
		releaseJumps: releaseJumps,
		pty:          ptyConn,
		connected:    true,
		done:         make(chan struct{}),
	}

	// 绑定远端 PTY 退出回调：远端 shell 主动 exit 时立即透传退出码并标为断连。
	if ptyConn != nil {
		ptyConn.SetOnExit(func(code int) {
			ls.notifyRemoteExit(code)
		})
	}

	// 定时发送 keepalive@openssh.com 心跳并在远端失联或 TCP 主动断开时同步收尾，杜绝终端静默假死。
	startSessionKeepalive(ls, client)
	go func() {
		_ = client.Wait()
		ls.notifyRemoteExit(-1)
		_ = ls.Close()
	}()

	if !opts.Ephemeral {
		p.mu.Lock()
		p.sessions[ls.ID] = ls
		p.order = append(p.order, ls.ID)
		p.mu.Unlock()
		// 更新最近连接时间仅作排序提示，失败不影响已建立连接。
		_ = p.store.TouchConnected(h.ID)
	}
	return ls, nil
}

// Get 按连接 ID 查找活跃连接。
func (p *Pool) Get(connectionID string) (*LiveSession, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	ls, ok := p.sessions[strings.TrimSpace(connectionID)]
	return ls, ok
}

// FindByHostID 查找指定主机当前首个已连接的活跃会话。
func (p *Pool) FindByHostID(hostID string) (*LiveSession, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, id := range p.order {
		if ls := p.sessions[id]; ls != nil && ls.HostID == hostID {
			if ls.Snapshot().Connected {
				return ls, true
			}
		}
	}
	return nil, false
}

// ListSnapshots 按建立顺序返回全部活跃会话的脱敏快照。
func (p *Pool) ListSnapshots() []SessionSnapshot {
	p.mu.RLock()
	list := p.collectLocked(nil)
	p.mu.RUnlock()

	out := make([]SessionSnapshot, 0, len(list))
	for _, ls := range list {
		out = append(out, ls.Snapshot())
	}
	return out
}

func (p *Pool) collectLocked(match func(*LiveSession) bool) []*LiveSession {
	list := make([]*LiveSession, 0, len(p.order))
	for _, id := range p.order {
		ls := p.sessions[id]
		if ls == nil {
			continue
		}
		if match == nil || match(ls) {
			list = append(list, ls)
		}
	}
	return list
}

// Disconnect 关闭并从连接池移除指定会话。
func (p *Pool) Disconnect(connectionID string) error {
	id := strings.TrimSpace(connectionID)
	p.mu.Lock()
	ls := p.sessions[id]
	delete(p.sessions, id)
	p.order = slices.DeleteFunc(p.order, func(cur string) bool { return cur == id })
	p.mu.Unlock()
	if ls == nil {
		return nil
	}
	return ls.Close()
}

// CloseAll 断开并清理全部活跃 SSH 会话。
func (p *Pool) CloseAll() {
	p.mu.Lock()
	all := make([]*LiveSession, 0, len(p.sessions))
	for _, ls := range p.sessions {
		all = append(all, ls)
	}
	p.sessions = map[string]*LiveSession{}
	p.order = nil
	p.mu.Unlock()
	for _, ls := range all {
		_ = ls.Close()
	}
}
