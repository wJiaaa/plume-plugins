// pool.go 基于 enginekit.ProcessPool 实现按会话隔离复用的 Pi RPC 子进程池与短生命周期探活进程管理。
package host

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	defaultPoolIdleTimeout   = 8 * time.Minute
	defaultGracefulStopWait  = 2 * time.Second
	defaultHandshakeTimeout  = 20 * time.Second
	defaultMaxConcurrentInit = 4
)

// Options 配置 PiPool 进程池的受控 stdio 通道、空闲超时与桥接脚本落盘目录。
type Options struct {
	ProcessStdio       protocol.ProcessStdio
	GetSettings        func(ctx context.Context) (protocol.PluginSettings, error)
	BridgeDir          string
	IdleTimeout        time.Duration
	DisableIdleTimeout bool
	GracefulStopWait   time.Duration
	HandshakeTimeout   time.Duration
	MaxLineBytes       int
	Logger             protocol.Logger
}

// Status 描述 Pi 进程池当前活跃状态摘要，供原生设置页诊断展示。
type Status struct {
	ActiveProcesses int    `json:"activeProcesses"`
	BridgePath      string `json:"bridgePath,omitempty"`
	BridgeError     string `json:"bridgeError,omitempty"`
}

// SessionProcess 封装单个已就绪的会话级 Pi RPC 子进程及其初始状态。
type SessionProcess struct {
	PoolKey      string
	ProcID       string
	PID          int
	CWD          string
	SpecHash     string
	BridgeLoaded bool
	Client       *protocol.Client
	InitialState protocol.PiSessionState
}

// SessionAcquireSpec 描述获取或拉起某个会话 Pi RPC 进程所需的启动规格。
type SessionAcquireSpec struct {
	SessionID   string
	CWD         string
	SessionFile string
	ReadOnly    bool
}

// PiPool 管理所有会话级长跑 Pi RPC 子进程与隔离短任务进程。
type PiPool struct {
	stdio              protocol.ProcessStdio
	getSettings        func(ctx context.Context) (protocol.PluginSettings, error)
	bridgeDir          string
	idleTimeout        time.Duration
	disableIdleTimeout bool
	gracefulStopWait   time.Duration
	handshakeTimeout   time.Duration
	maxLineBytes       int
	logger             protocol.Logger

	mu          sync.Mutex
	pool        *enginekit.ProcessPool
	specHashes  map[string]string
	bridgePath  string
	bridgeError string
}

// New 创建基于 enginekit.ProcessPool 的 Pi 进程池。
func New(opts Options) *PiPool {
	idle := opts.IdleTimeout
	if idle == 0 && !opts.DisableIdleTimeout {
		idle = defaultPoolIdleTimeout
	}
	if opts.DisableIdleTimeout {
		idle = 0
	}
	graceful := opts.GracefulStopWait
	if graceful <= 0 {
		graceful = defaultGracefulStopWait
	}
	hsTimeout := opts.HandshakeTimeout
	if hsTimeout <= 0 {
		hsTimeout = defaultHandshakeTimeout
	}
	maxLine := opts.MaxLineBytes
	if maxLine <= 0 {
		maxLine = protocol.DefaultMaxLineBytes
	}

	p := &PiPool{
		stdio:              opts.ProcessStdio,
		getSettings:        opts.GetSettings,
		bridgeDir:          strings.TrimSpace(opts.BridgeDir),
		idleTimeout:        idle,
		disableIdleTimeout: opts.DisableIdleTimeout,
		gracefulStopWait:   graceful,
		handshakeTimeout:   hsTimeout,
		maxLineBytes:       maxLine,
		logger:             opts.Logger,
		specHashes:         make(map[string]string),
	}
	if opts.ProcessStdio != nil {
		if pool, err := p.buildPool(); err == nil {
			p.pool = pool
		}
	}
	return p
}

func (p *PiPool) buildPool() (*enginekit.ProcessPool, error) {
	return enginekit.NewProcessPool(enginekit.ProcessPoolOptions{
		Bridge:              p.stdio,
		MaxConcurrentStarts: defaultMaxConcurrentInit,
		IdleTimeout:         p.idleTimeout,
		DisableIdleTimeout:  p.disableIdleTimeout,
		GracefulStopWait:    p.gracefulStopWait,
		OnRetire:            p.onRetire,
	})
}

func (p *PiPool) currentPool() *enginekit.ProcessPool {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	pool := p.pool
	p.mu.Unlock()
	return pool
}

// PoolKeyForSession 返回 Plume 会话 ID 对应的稳定池键。
func PoolKeyForSession(sessionID string) string {
	return "pi-session:" + strings.TrimSpace(sessionID)
}

func (p *PiPool) readSettings(ctx context.Context) protocol.PluginSettings {
	if p.getSettings != nil {
		if st, err := p.getSettings(ctx); err == nil {
			return st
		}
	}
	return protocol.DefaultPluginSettings()
}

func (p *PiPool) ensureBridgeScript(enabled bool) (string, bool) {
	if !enabled {
		p.mu.Lock()
		p.bridgePath = ""
		p.bridgeError = ""
		p.mu.Unlock()
		return "", false
	}
	scriptPath, err := bridge.MaterializeScript(p.bridgeDir)
	p.mu.Lock()
	if err != nil {
		p.bridgePath = ""
		p.bridgeError = err.Error()
		p.mu.Unlock()
		if p.logger != nil {
			p.logger.Warn("Failed to materialize Pi bridge extension, falling back to plain RPC", "error", err.Error())
		}
		return "", false
	}
	p.bridgePath = scriptPath
	p.bridgeError = ""
	p.mu.Unlock()
	return scriptPath, true
}

// AcquireSession 获取或启动会话对应的 Pi RPC 子进程，并返回活跃租约释放函数。
// 当工作目录、沙箱或插件关键设置变化时，会自动退休旧进程并用最新规格重拉。
func (p *PiPool) AcquireSession(ctx context.Context, spec SessionAcquireSpec) (*SessionProcess, func(), error) {
	pool := p.currentPool()
	if pool == nil {
		return nil, nil, errors.New("pi process pool is unavailable")
	}
	sid := strings.TrimSpace(spec.SessionID)
	if sid == "" {
		return nil, nil, errors.New("sessionId is required to acquire Pi process")
	}
	key := PoolKeyForSession(sid)
	settings := p.readSettings(ctx)
	bridgePath, bridgeLoaded := p.ensureBridgeScript(settings.EnableBridge)

	sandboxMode := NormalizeSandboxMode(settings.SandboxMode)
	// 不将纯 RPC 只读会话强降为 read-only 沙箱：Pi 读取 settings.json/auth.json 需在 ~/.pi/agent 建 .lock 目录，
	// 只读约束已通过 --tools read,grep,find,ls 与桥接审批强制执行。
	if sandboxMode == "read-only" {
		sandboxMode = "workspace-write"
	}
	cwd := strings.TrimSpace(spec.CWD)
	cwdMode := "workspace"
	if cwd == "" {
		cwdMode = "isolated-empty"
	}

	args := BuildSessionLaunchArgs(SessionLaunchArgsOptions{
		SessionFile:           spec.SessionFile,
		ProjectTrust:          settings.ProjectTrust,
		BridgePath:            bridgePath,
		ReadOnly:              spec.ReadOnly && !bridgeLoaded,
		DisableUserExtensions: !settings.LoadUserExtensions,
		ExtraArgs:             settings.ExtraArgs,
	})
	specHash := enginekit.ShortHash(strings.Join([]string{
		cwd,
		cwdMode,
		sandboxMode,
		settings.OverridePath,
		settings.ProjectTrust,
		bridgePath,
		strconv.FormatBool(settings.LoadUserExtensions),
		strings.Join(FilterSafeExtraArgs(settings.ExtraArgs), "\x00"),
	}, "\x01"))

	p.mu.Lock()
	prevHash := p.specHashes[key]
	p.mu.Unlock()
	if prevHash != "" && prevHash != specHash && pool.LeaseCount(key) == 0 {
		p.RetireSession(sid, "spec_changed")
	}

	spawnReq := pluginsdk.ProcessSpawnRequest{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(settings.OverridePath),
		Args:         args,
		CWD:          cwd,
		CWDMode:      cwdMode,
		StripEnv:     append([]string(nil), StripEnvPatterns...),
		SandboxMode:  sandboxMode,
	}
	if sandboxMode == "workspace-write" {
		spawnReq.AllowWriteDirs = []string{PiAgentAllowWriteDir}
	}

	handle, err := pool.Acquire(ctx, key, spawnReq, func(initCtx context.Context, h *enginekit.ProcessHandle) (any, error) {
		client, cerr := protocol.NewClient(protocol.ClientOptions{
			Bridge:       p.stdio,
			ProcID:       h.ProcID,
			MaxLineBytes: p.maxLineBytes,
			Logger:       p.logger,
			OnExit: func(_ int, _ string, exitErr error) {
				pool.NotifyExited(key, h.ProcID, "process_exited", exitErr)
			},
		})
		if cerr != nil {
			return nil, cerr
		}

		hsCtx, cancel := context.WithTimeout(initCtx, p.handshakeTimeout)
		defer cancel()
		st, serr := client.GetState(hsCtx, p.handshakeTimeout)
		if serr != nil {
			client.Close(serr)
			return nil, fmt.Errorf("pi rpc handshake (get_state) failed: %w", serr)
		}
		return &SessionProcess{
			PoolKey:      key,
			ProcID:       h.ProcID,
			PID:          h.PID,
			CWD:          h.ResolvedCWD,
			SpecHash:     specHash,
			BridgeLoaded: bridgeLoaded,
			Client:       client,
			InitialState: st,
		}, nil
	})
	if err != nil {
		return nil, nil, err
	}

	sp, ok := handle.Meta.(*SessionProcess)
	if !ok || sp == nil || sp.Client == nil {
		p.RetireSession(sid, "invalid_meta")
		return nil, nil, errors.New("pi process handle missing initialized client")
	}
	release, lerr := pool.AcquireLease(key)
	if lerr != nil {
		return nil, nil, lerr
	}
	p.mu.Lock()
	p.specHashes[key] = sp.SpecHash
	p.mu.Unlock()
	return sp, release, nil
}

// GetSession 返回指定会话当前活跃的 Pi 会话进程（不存在则返回 nil）。
func (p *PiPool) GetSession(sessionID string) *SessionProcess {
	pool := p.currentPool()
	if pool == nil {
		return nil
	}
	h := pool.Get(PoolKeyForSession(sessionID))
	if h == nil {
		return nil
	}
	sp, _ := h.Meta.(*SessionProcess)
	return sp
}

// RetireSession 优雅关闭并移除指定会话的 Pi 子进程。
func (p *PiPool) RetireSession(sessionID, reason string) {
	pool := p.currentPool()
	if pool == nil {
		return
	}
	key := PoolKeyForSession(sessionID)
	p.mu.Lock()
	delete(p.specHashes, key)
	p.mu.Unlock()
	pool.Retire(key, reason)
}

// ShutdownAll 优雅关闭全部活跃 Pi 会话子进程并重建干净的进程池供后续请求继续使用。
func (p *PiPool) ShutdownAll(reason string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	oldPool := p.pool
	clear(p.specHashes)
	if p.stdio != nil {
		if rebuilt, err := p.buildPool(); err == nil {
			p.pool = rebuilt
		}
	}
	p.mu.Unlock()

	if oldPool != nil {
		oldPool.DisposeAll()
	}
}

// Dispose 彻底释放进程池（仅在插件退出时调用，不再重建）。
func (p *PiPool) Dispose() {
	if p == nil {
		return
	}
	p.mu.Lock()
	oldPool := p.pool
	p.pool = nil
	clear(p.specHashes)
	p.mu.Unlock()
	if oldPool != nil {
		oldPool.DisposeAll()
	}
}

// GetStatus 返回当前进程池活跃进程数与桥接扩展落盘诊断信息。
func (p *PiPool) GetStatus() Status {
	if p == nil {
		return Status{}
	}
	p.mu.Lock()
	pool := p.pool
	bp := p.bridgePath
	be := p.bridgeError
	p.mu.Unlock()
	active := 0
	if pool != nil {
		active = pool.Size()
	}
	return Status{
		ActiveProcesses: active,
		BridgePath:      bp,
		BridgeError:     be,
	}
}

func (p *PiPool) onRetire(handle *enginekit.ProcessHandle, reason string) {
	if handle == nil {
		return
	}
	p.mu.Lock()
	delete(p.specHashes, handle.Key)
	p.mu.Unlock()
	if sp, ok := handle.Meta.(*SessionProcess); ok && sp != nil && sp.Client != nil {
		sp.Client.Close(errors.New(reason))
	}
}

// EphemeralClient 封装用于模型探测、命令发现或 oneshot 的一次性短生命周期 Pi RPC 客户端。
type EphemeralClient struct {
	ProcID string
	Client *protocol.Client
	close  func()
}

// Close 优雅关闭一次性子进程并回收资源（幂等）。
func (e *EphemeralClient) Close() {
	if e != nil && e.close != nil {
		e.close()
	}
}

// SpawnEphemeral 启动一次性隔离 Pi RPC 子进程（不加入长驻池，用完即收割）。
// 若 allowAgentWrite 为 true（例如 oneshot 需要刷新 OAuth 凭据或执行临时分支操作），
// 在 workspace-write 沙箱下开放 ~/.pi/agent 写权限同时用 isolated-empty 保护用户项目目录。
func (p *PiPool) SpawnEphemeral(ctx context.Context, cwd, cwdMode string, args []string, allowAgentWrite bool) (*EphemeralClient, error) {
	if p == nil || p.stdio == nil {
		return nil, errors.New("pi stdio bridge is unavailable")
	}
	settings := p.readSettings(ctx)
	if cwdMode == "" {
		if strings.TrimSpace(cwd) != "" {
			cwdMode = "workspace"
		} else {
			cwdMode = "isolated-empty"
		}
	}
	sandboxMode := NormalizeSandboxMode(settings.SandboxMode)
	var allowWriteDirs []string
	if sandboxMode != "none" {
		if allowAgentWrite {
			sandboxMode = "workspace-write"
			allowWriteDirs = []string{PiAgentAllowWriteDir}
		} else {
			sandboxMode = "read-only"
		}
	}

	spawnRes, err := p.stdio.Spawn(ctx, pluginsdk.ProcessSpawnRequest{
		Binary:         BinaryName,
		OverridePath:   strings.TrimSpace(settings.OverridePath),
		Args:           args,
		CWD:            strings.TrimSpace(cwd),
		CWDMode:        cwdMode,
		StripEnv:       append([]string(nil), StripEnvPatterns...),
		SandboxMode:    sandboxMode,
		AllowWriteDirs: allowWriteDirs,
	})
	if err != nil {
		return nil, err
	}
	client, err := protocol.NewClient(protocol.ClientOptions{
		Bridge:       p.stdio,
		ProcID:       spawnRes.ProcID,
		MaxLineBytes: p.maxLineBytes,
		Logger:       p.logger,
	})
	if err != nil {
		kctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = p.stdio.Kill(kctx, spawnRes.ProcID, true)
		cancel()
		return nil, err
	}

	var closeOnce sync.Once
	closeFn := func() {
		closeOnce.Do(func() {
			client.Close(errors.New("ephemeral_closed"))
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = p.stdio.CloseStdin(cctx, spawnRes.ProcID)
			_, _ = p.stdio.Kill(cctx, spawnRes.ProcID, true)
		})
	}
	return &EphemeralClient{
		ProcID: spawnRes.ProcID,
		Client: client,
		close:  closeFn,
	}, nil
}
