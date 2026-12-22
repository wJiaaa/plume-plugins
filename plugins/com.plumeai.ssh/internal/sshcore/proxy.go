// proxy.go 实现 ProxyJump 多跳跳板机拨号（严格走 TOFU KnownHosts 核验）、
// TCP/SSH Keepalive 定时心跳防假死，以及非持久化 TestHost 探活与按主机 ID 断连辅助。
package sshcore

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	defaultKeepaliveInterval = 30 * time.Second
	defaultKeepaliveTimeout  = 10 * time.Second
	maxKeepaliveMisses       = 3
	maxProxyJumpHops         = 4
)

// TestHostInput 描述非持久化连通性探测的输入参数。
type TestHostInput struct {
	HostID     string
	Address    string
	Port       int
	User       string
	AuthType   string
	Password   string
	KeyPath    string
	Passphrase string
	ProxyJump  string
}

// TestHostResult 描述主机连通性探测结果。
type TestHostResult struct {
	OK                  bool
	LatencyMs           int64
	Message             string
	HostKeyUnknown      bool
	HostKeyMismatch     bool
	ExpectedFingerprint string
	Addr                string
	KeyType             string
	Fingerprint         string
}

func (p *Pool) dialSSHClient(ctx context.Context, h Host, opts ConnectOptions) (*ssh.Client, string, func(), error) {
	timeout := p.currentDialTimeout(opts.DialTimeout)
	var jumpClients []*ssh.Client
	var authCleanups []func()
	closeAll := func() {
		for i := len(jumpClients) - 1; i >= 0; i-- {
			_ = jumpClients[i].Close()
		}
		for i := len(authCleanups) - 1; i >= 0; i-- {
			authCleanups[i]()
		}
	}

	var curDial func(context.Context, string, string) (net.Conn, error)
	baseDialer := &net.Dialer{Timeout: timeout, KeepAlive: 15 * time.Second}
	curDial = baseDialer.DialContext

	if hops := parseProxyJumpSpecs(h.ProxyJump); len(hops) > 0 {
		if len(hops) > maxProxyJumpHops {
			return nil, "", nil, fmt.Errorf("%w: too many proxyJump hops (max %d)", ErrInvalidArgument, maxProxyJumpHops)
		}
		for _, spec := range hops {
			jumpHost := p.resolveJumpHost(ctx, spec, h.User)
			jClient, _, jCleanup, err := p.dialSingleHop(ctx, curDial, jumpHost, timeout, opts.AcceptUnknown)
			if jCleanup != nil {
				authCleanups = append(authCleanups, jCleanup)
			}
			if err != nil {
				closeAll()
				return nil, "", nil, fmt.Errorf("ssh: proxyJump %s: %w", spec, err)
			}
			jumpClients = append(jumpClients, jClient)
			hopClient := jClient
			curDial = func(dctx context.Context, network, addr string) (net.Conn, error) {
				return hopClient.DialContext(dctx, network, addr)
			}
		}
	}

	client, fp, cleanup, err := p.dialSingleHop(ctx, curDial, h, timeout, opts.AcceptUnknown)
	if cleanup != nil {
		authCleanups = append(authCleanups, cleanup)
	}
	if err != nil {
		closeAll()
		return nil, "", nil, err
	}
	// 认证阶段完成后立即关闭 ssh-agent socket 避免长期占用句柄；跳板机连接须随主会话关闭释放。
	for i := len(authCleanups) - 1; i >= 0; i-- {
		authCleanups[i]()
	}
	releaseJumps := func() {
		for i := len(jumpClients) - 1; i >= 0; i-- {
			_ = jumpClients[i].Close()
		}
	}
	return client, fp, releaseJumps, nil
}

func (p *Pool) dialSingleHop(
	ctx context.Context,
	dialFn func(context.Context, string, string) (net.Conn, error),
	h Host,
	timeout time.Duration,
	acceptUnknown func(addr, keyType, fingerprint string) bool,
) (*ssh.Client, string, func(), error) {
	endpoint := h.Endpoint()
	var verifiedFP string
	var cbErr error

	hostKeyCB := func(_ string, _ net.Addr, key ssh.PublicKey) error {
		fp := ssh.FingerprintSHA256(key)
		keyType := key.Type()
		if known, ok := p.store.KnownHost(endpoint); ok {
			if known.Fingerprint != fp {
				cbErr = &HostKeyMismatchError{
					Addr:       endpoint,
					KeyType:    keyType,
					ExpectedFP: known.Fingerprint,
					ActualFP:   fp,
				}
				return cbErr
			}
			verifiedFP = fp
			return nil
		}
		if acceptUnknown != nil && acceptUnknown(endpoint, keyType, fp) {
			if err := p.store.TrustHostKeyIfAbsent(endpoint, keyType, fp); err != nil {
				cbErr = err
				return err
			}
			verifiedFP = fp
			return nil
		}
		cbErr = &HostKeyUnknownError{
			Addr:        endpoint,
			KeyType:     keyType,
			Fingerprint: fp,
		}
		return cbErr
	}

	authMethods, authCleanup, err := buildAuthMethods(h)
	if err != nil {
		return nil, "", nil, err
	}

	cfg := &ssh.ClientConfig{
		User:            h.User,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCB,
		Timeout:         timeout,
	}

	rawConn, err := dialFn(ctx, "tcp", endpoint)
	if err != nil {
		return nil, "", authCleanup, fmt.Errorf("ssh: dial %s: %w", endpoint, err)
	}
	if tcpConn, ok := rawConn.(*net.TCPConn); ok {
		_ = tcpConn.SetKeepAlive(true)
		_ = tcpConn.SetKeepAlivePeriod(15 * time.Second)
	}

	type hsRes struct {
		c     ssh.Conn
		chans <-chan ssh.NewChannel
		reqs  <-chan *ssh.Request
		err   error
	}
	hsCh := make(chan hsRes, 1)
	go func() {
		c, chans, reqs, herr := ssh.NewClientConn(rawConn, endpoint, cfg)
		hsCh <- hsRes{c: c, chans: chans, reqs: reqs, err: herr}
	}()

	var res hsRes
	select {
	case res = <-hsCh:
	case <-ctx.Done():
		_ = rawConn.Close()
		return nil, "", authCleanup, ctx.Err()
	}
	if res.err != nil {
		_ = rawConn.Close()
		if cbErr != nil {
			return nil, "", authCleanup, cbErr
		}
		return nil, "", authCleanup, fmt.Errorf("ssh: handshake %s: %w", endpoint, res.err)
	}
	return ssh.NewClient(res.c, res.chans, res.reqs), verifiedFP, authCleanup, nil
}

func (p *Pool) currentDialTimeout(override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	p.mu.RLock()
	t := p.timeout
	p.mu.RUnlock()
	if t <= 0 {
		return DefaultDialTimeout
	}
	return t
}

func parseProxyJumpSpecs(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (p *Pool) resolveJumpHost(ctx context.Context, spec, fallbackUser string) Host {
	// 1. 优先匹配已保存主机（按名称或 ID），复用其认证配置。
	if p.store != nil {
		if saved, ok := p.store.findSecretHostByNameOrID(ctx, spec); ok {
			return saved
		}
	}
	// 2. 尝试匹配本机 ~/.ssh/config 别名。
	if locals, err := ParseLocalSSHConfig(); err == nil {
		for _, item := range locals {
			if strings.EqualFold(item.Alias, spec) {
				return Host{
					Name:     item.Alias,
					Address:  item.HostName,
					Port:     item.Port,
					User:     item.User,
					AuthType: AuthTypeAuto,
					KeyPath:  item.IdentityFile,
				}
			}
		}
	}
	// 3. 解析 user@host:port 直连跳板机（使用 auto 认证走本机 ssh-agent / 默认私钥）。
	user := strings.TrimSpace(fallbackUser)
	if user == "" {
		user = defaultLocalSSHUser()
	}
	rest := strings.TrimSpace(spec)
	if at := strings.LastIndexByte(rest, '@'); at >= 0 {
		if u := strings.TrimSpace(rest[:at]); u != "" {
			user = u
		}
		rest = strings.TrimSpace(rest[at+1:])
	}
	addr, port := rest, DefaultSSHPort
	if h, ps, err := net.SplitHostPort(rest); err == nil {
		addr = h
		if pn, perr := strconv.Atoi(ps); perr == nil && pn >= 1 && pn <= 65535 {
			port = pn
		}
	}
	return Host{
		Name:     spec,
		Address:  addr,
		Port:     port,
		User:     user,
		AuthType: AuthTypeAuto,
	}
}

// startSessionKeepalive 定期发送 keepalive@openssh.com 全局探测包，连续失联主动断连防止 NAT 静默断网造成终端假死。
func startSessionKeepalive(ls *LiveSession, client *ssh.Client) {
	if ls == nil || client == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(defaultKeepaliveInterval)
		defer ticker.Stop()
		misses := 0
		for {
			select {
			case <-ls.Done():
				return
			case <-ticker.C:
				errCh := make(chan error, 1)
				go func() {
					_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
					errCh <- err
				}()
				timer := time.NewTimer(defaultKeepaliveTimeout)
				select {
				case <-ls.Done():
					timer.Stop()
					return
				case err := <-errCh:
					timer.Stop()
					if err != nil {
						misses++
						if misses >= maxKeepaliveMisses {
							ls.notifyRemoteExit(-1)
							_ = ls.Close()
							return
						}
					} else {
						misses = 0
					}
				case <-timer.C:
					misses++
					if misses >= maxKeepaliveMisses {
						ls.notifyRemoteExit(-1)
						_ = ls.Close()
						return
					}
				}
			}
		}
	}()
}

// TestHost 执行非持久化连通性与认证测试，校验 TOFU/指纹变更并返回耗时（绝不登记活跃会话或落盘主机）。
func (s *Service) TestHost(ctx context.Context, in TestHostInput) (TestHostResult, error) {
	var target Host
	if id := strings.TrimSpace(in.HostID); id != "" {
		saved, ok := s.store.getSecretHost(ctx, id)
		if !ok {
			return TestHostResult{}, ErrHostNotFound
		}
		target = saved
		if strings.TrimSpace(in.Address) != "" {
			target.Address = strings.TrimSpace(in.Address)
		}
		if in.Port > 0 {
			target.Port = in.Port
		}
		if strings.TrimSpace(in.User) != "" {
			target.User = strings.TrimSpace(in.User)
		}
		if strings.TrimSpace(in.AuthType) != "" {
			target.AuthType = NormalizeAuthType(in.AuthType)
		}
		if in.Password != "" {
			target.Password = in.Password
		}
		if strings.TrimSpace(in.KeyPath) != "" {
			target.KeyPath = strings.TrimSpace(in.KeyPath)
		}
		if in.Passphrase != "" {
			target.Passphrase = in.Passphrase
		}
		if strings.TrimSpace(in.ProxyJump) != "" {
			target.ProxyJump = strings.TrimSpace(in.ProxyJump)
		}
	} else {
		port := in.Port
		if port == 0 {
			port = DefaultSSHPort
		}
		target = Host{
			Name:       strings.TrimSpace(in.Address),
			Address:    strings.TrimSpace(in.Address),
			Port:       port,
			User:       strings.TrimSpace(in.User),
			AuthType:   NormalizeAuthType(in.AuthType),
			Password:   in.Password,
			KeyPath:    strings.TrimSpace(in.KeyPath),
			Passphrase: in.Passphrase,
			ProxyJump:  strings.TrimSpace(in.ProxyJump),
		}
	}
	if target.Address == "" || target.User == "" || target.Port < 1 || target.Port > 65535 {
		return TestHostResult{}, ErrInvalidHost
	}

	testCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	start := time.Now()
	client, _, releaseJumps, err := s.pool.dialSSHClient(testCtx, target, ConnectOptions{DialTimeout: 10 * time.Second})
	latency := time.Since(start).Milliseconds()
	if err != nil {
		var unk *HostKeyUnknownError
		if errors.As(err, &unk) && unk != nil {
			return TestHostResult{
				OK:             false,
				LatencyMs:      latency,
				Message:        s.redactText(unk.Error()),
				HostKeyUnknown: true,
				Addr:           unk.Addr,
				KeyType:        unk.KeyType,
				Fingerprint:    unk.Fingerprint,
			}, nil
		}
		var mis *HostKeyMismatchError
		if errors.As(err, &mis) && mis != nil {
			return TestHostResult{
				OK:                  false,
				LatencyMs:           latency,
				Message:             s.redactText(mis.Error()),
				HostKeyMismatch:     true,
				ExpectedFingerprint: mis.ExpectedFP,
				Addr:                mis.Addr,
				KeyType:             mis.KeyType,
				Fingerprint:         mis.ActualFP,
			}, nil
		}
		return TestHostResult{
			OK:        false,
			LatencyMs: latency,
			Message:   s.redactText(err.Error()),
		}, nil
	}
	_ = client.Close()
	if releaseJumps != nil {
		releaseJumps()
	}
	return TestHostResult{
		OK:        true,
		LatencyMs: max(int64(1), latency),
	}, nil
}
