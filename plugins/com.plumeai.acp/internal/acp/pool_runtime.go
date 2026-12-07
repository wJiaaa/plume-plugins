// pool_runtime.go 实现共享 ACP 子进程池的内部运行机制：
// 信号量限流启动、强制 isolated-empty、按 sessionId 隔离路由与空闲回收。
package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (p *SharedServerPool) runInFlightStart(opts AcquireOptions, holder *inFlightStart) {
	defer func() {
		if holder.startCancel != nil {
			holder.startCancel()
		}
	}()
	rec, err := p.startServer(holder.startCtx, opts, holder)
	p.mu.Lock()
	if p.starting[opts.ProfileKey] == holder {
		delete(p.starting, opts.ProfileKey)
	}
	p.mu.Unlock()

	holder.rec = rec
	holder.err = err
	close(holder.done)
}

func (p *SharedServerPool) waitInFlight(ctx context.Context, profileKey string, holder *inFlightStart) (*SharedServerEntry, error) {
	select {
	case <-holder.done:
		if holder.err != nil {
			return nil, holder.err
		}
		return holder.rec.entry, nil
	case <-ctx.Done():
		p.releaseInFlightWaiter(profileKey, holder)
		return nil, ctx.Err()
	}
}

func (p *SharedServerPool) releaseInFlightWaiter(profileKey string, holder *inFlightStart) {
	var (
		shouldAbort bool
		pid         string
		cancelStart context.CancelFunc
	)
	p.mu.Lock()
	holder.mu.Lock()
	holder.waiters--
	if holder.waiters <= 0 && !holder.cancelled {
		holder.cancelled = true
		shouldAbort = true
		pid = holder.procID
		cancelStart = holder.startCancel
	}
	holder.mu.Unlock()
	if shouldAbort && p.starting[profileKey] == holder {
		delete(p.starting, profileKey)
	}
	p.mu.Unlock()

	if shouldAbort {
		if cancelStart != nil {
			cancelStart()
		}
		if pid != "" {
			p.killBestEffort(pid)
		}
	}
}

func (p *SharedServerPool) startServer(ctx context.Context, opts AcquireOptions, holder *inFlightStart) (*serverRecord, error) {
	select {
	case p.startSem <- struct{}{}:
		defer func() { <-p.startSem }()
	case <-p.dispCh:
		return nil, errors.New("SharedServerPool disposed")
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if p.isAborted(holder) {
		return nil, fmt.Errorf("ACP server start cancelled for profileKey %q", opts.ProfileKey)
	}

	spawnReq := pluginsdk.ProcessSpawnRequest{
		Binary:         opts.LaunchSpec.Binary,
		OverridePath:   opts.LaunchSpec.OverridePath,
		Args:           StripDangerousArgs(opts.LaunchSpec.Args),
		CWDMode:        "isolated-empty",
		Env:            opts.LaunchSpec.Env,
		StripEnv:       opts.LaunchSpec.StripEnv,
		SandboxMode:    opts.LaunchSpec.SandboxMode,
		AllowWriteDirs: opts.LaunchSpec.AllowWriteDirs,
		TempDir:        opts.LaunchSpec.TempDir,
		TempDirEnvKey:  opts.LaunchSpec.TempDirEnvKey,
	}
	spawnedAt := time.Now()
	spawned, err := p.bridge.Spawn(ctx, spawnReq)
	if err != nil {
		return nil, err
	}
	holder.mu.Lock()
	holder.procID = spawned.ProcID
	holder.mu.Unlock()

	if p.isAborted(holder) {
		p.killBestEffort(spawned.ProcID)
		return nil, fmt.Errorf("ACP server start cancelled after spawn for profileKey %q", opts.ProfileKey)
	}

	rec := &serverRecord{
		sessions:     make(map[string]*sessionSlot),
		earlyUpdates: make(map[string][]RawSessionUpdate),
	}
	rpc, err := NewRPCClient(RPCClientOptions{
		Bridge:          p.bridge,
		ProcID:          spawned.ProcID,
		MaxLineBytes:    opts.MaxLineBytes,
		DefaultTimeout:  opts.RPCTimeout,
		OnStderr:        opts.OnStderr,
		OnProtocolError: opts.OnProtocolError,
		OnClose: func(info CloseInfo) {
			p.mu.Lock()
			if p.entries[opts.ProfileKey] == rec {
				delete(p.entries, opts.ProfileKey)
			}
			p.mu.Unlock()
			p.teardownRecord(rec, info.Reason, false)
		},
	})
	if err != nil {
		p.killBestEffort(spawned.ProcID)
		return nil, err
	}

	conn, err := NewConnection(rpc, opts.Dialect, p.buildRoutingHandlers(rec, opts.OnUnroutedSessionUpdate))
	if err != nil {
		rpc.Dispose("conn_init_failed", err)
		p.killBestEffort(spawned.ProcID)
		return nil, err
	}

	initTimeout := opts.InitTimeout
	if initTimeout <= 0 {
		initTimeout = 30 * time.Second
	}
	initRes, err := conn.Initialize(ctx, opts.ClientName, opts.ClientVersion, initTimeout)
	if err != nil || p.isAborted(holder) || rpc.IsClosed() {
		rpc.Dispose("start_failed", err)
		p.killBestEffort(spawned.ProcID)
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("ACP server start aborted after initialize for profileKey %q", opts.ProfileKey)
	}

	rec.entry = &SharedServerEntry{
		ProfileKey:  opts.ProfileKey,
		ProcID:      spawned.ProcID,
		PID:         spawned.PID,
		ResolvedCWD: spawned.ResolvedCWD,
		TempDir:     spawned.TempDir,
		SpawnedAt:   spawnedAt,
		RPC:         rpc,
		Connection:  conn,
		InitResult:  initRes,
		Dialect:     opts.Dialect,
	}

	p.mu.Lock()
	if p.disposed || holder.isCancelled() {
		p.mu.Unlock()
		rpc.Dispose("pool_disposed", nil)
		p.killBestEffort(spawned.ProcID)
		return nil, errors.New("SharedServerPool start aborted")
	}
	p.entries[opts.ProfileKey] = rec
	p.mu.Unlock()

	rec.mu.Lock()
	p.scheduleIdleTimerLocked(rec)
	rec.mu.Unlock()
	return rec, nil
}

func (p *SharedServerPool) buildRoutingHandlers(rec *serverRecord, onUnrouted func(string, RawSessionUpdate)) ConnectionHandlers {
	return ConnectionHandlers{
		OnSessionUpdate: func(sessionID string, update RawSessionUpdate) {
			rec.mu.Lock()
			slot := rec.sessions[sessionID]
			if slot != nil {
				if slot.replaying {
					slot.pending = append(slot.pending, update)
					rec.mu.Unlock()
					return
				}
				fn := slot.handlers.OnSessionUpdate
				rec.mu.Unlock()
				if fn != nil {
					fn(update)
				}
				return
			}
			if rec.creatingCount > 0 && sessionID != "" {
				bufferEarlyUpdateLocked(rec, sessionID, update)
				rec.mu.Unlock()
				return
			}
			rec.mu.Unlock()
			if onUnrouted != nil {
				onUnrouted(sessionID, update)
			}
		},
		OnPermission: func(ctx context.Context, req PermissionRequest) PermissionOutcome {
			rec.mu.Lock()
			slot := rec.sessions[req.SessionID]
			var fn func(context.Context, PermissionRequest) PermissionOutcome
			if slot != nil {
				fn = slot.handlers.OnPermission
			}
			rec.mu.Unlock()
			if fn == nil {
				return PermissionOutcome{Outcome: "cancelled"}
			}
			return fn(ctx, req)
		},
		OnElicitation: func(ctx context.Context, req ElicitationRequest) ElicitationResult {
			if req.SessionID == "" {
				return ElicitationResult{Action: "cancel"}
			}
			rec.mu.Lock()
			slot := rec.sessions[req.SessionID]
			var fn func(context.Context, ElicitationRequest) ElicitationResult
			if slot != nil {
				fn = slot.handlers.OnElicitation
			}
			rec.mu.Unlock()
			if fn == nil {
				return ElicitationResult{Action: "cancel"}
			}
			return fn(ctx, req)
		},
		OnNotification: func(method string, params json.RawMessage) {
			var obj map[string]any
			if len(params) == 0 || json.Unmarshal(params, &obj) != nil {
				return
			}
			target := firstNonEmptyString(obj, "rootSessionId", "parentSessionId", "sessionId")
			if target == "" {
				return
			}
			rec.mu.Lock()
			slot := rec.sessions[target]
			var fn func(string, json.RawMessage)
			if slot != nil {
				fn = slot.handlers.OnNotification
			}
			rec.mu.Unlock()
			if fn != nil {
				fn(method, params)
			}
		},
	}
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (h *inFlightStart) isCancelled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cancelled
}

func (p *SharedServerPool) isAborted(holder *inFlightStart) bool {
	p.mu.Lock()
	disp := p.disposed
	p.mu.Unlock()
	if disp {
		return true
	}
	holder.mu.Lock()
	defer holder.mu.Unlock()
	return holder.cancelled
}

func (p *SharedServerPool) scheduleIdleTimerLocked(rec *serverRecord) {
	p.clearIdleTimerLocked(rec)
	if rec.retired || p.idleTimeout <= 0 || rec.entry == nil {
		return
	}
	profileKey := rec.entry.ProfileKey
	rec.idleTimer = time.AfterFunc(p.idleTimeout, func() {
		rec.mu.Lock()
		empty := !rec.retired && len(rec.sessions) == 0
		rec.mu.Unlock()
		if !empty {
			return
		}
		p.mu.Lock()
		same := p.entries[profileKey] == rec
		p.mu.Unlock()
		if same {
			p.Retire(profileKey, "idle_timeout")
		}
	})
}

func (p *SharedServerPool) clearIdleTimerLocked(rec *serverRecord) {
	if rec.idleTimer != nil {
		rec.idleTimer.Stop()
		rec.idleTimer = nil
	}
}

func (p *SharedServerPool) teardownRecord(rec *serverRecord, reason string, shouldKill bool) {
	rec.mu.Lock()
	if rec.retired {
		rec.mu.Unlock()
		return
	}
	rec.retired = true
	p.clearIdleTimerLocked(rec)
	clear(rec.sessions)
	clear(rec.earlyUpdates)
	rec.earlyOrder = nil
	rec.creatingCount = 0
	entry := rec.entry
	rec.mu.Unlock()

	if entry == nil {
		return
	}
	if !entry.RPC.IsClosed() {
		entry.RPC.Dispose(reason, nil)
	}
	if shouldKill {
		p.killBestEffort(entry.ProcID)
	}
	if p.onServerRetired != nil {
		p.onServerRetired(entry.ProfileKey, reason)
	}
}

func (p *SharedServerPool) killBestEffort(procID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 退休或清理阶段的强杀，若进程已提前退出则安全忽略错误。
	_, _ = p.bridge.Kill(ctx, procID, true)
}
