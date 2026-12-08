// pool_lifecycle.go 实现 codex app-server 启动重试、握手、优雅关闭与空闲超时回收。
package host

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (h *AppServerHost) startWithRetry(sctx context.Context, gen uint64, codexVersion string) (protocol.InitializeResponse, error) {
	var lastErr error
	for attempt := 1; attempt <= h.maxStartAttempts; attempt++ {
		if !h.isGeneration(gen) {
			return protocol.InitializeResponse{}, errors.New("Codex app-server startup cancelled due to shutdown")
		}
		resp, err := h.startOnce(sctx, gen, codexVersion)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		var exitErr *protocol.ProcessExitError
		isSqlite := errors.As(err, &exitErr) && exitErr.Reason == protocol.ExitReasonSqliteStateInit
		if isSqlite && attempt < h.maxStartAttempts && h.isGeneration(gen) {
			if h.logger != nil {
				h.logger.Warn("Retrying codex app-server start after sqlite_state_initialization", "attempt", attempt, "maxStartAttempts", h.maxStartAttempts)
			}
			delay := time.Duration(minInt(25*attempt, 100)) * time.Millisecond
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-sctx.Done():
				timer.Stop()
				return protocol.InitializeResponse{}, errors.New("Codex app-server startup cancelled due to shutdown")
			}
			continue
		}
		return protocol.InitializeResponse{}, err
	}
	if lastErr != nil {
		return protocol.InitializeResponse{}, lastErr
	}
	return protocol.InitializeResponse{}, errors.New("Failed to start codex app-server")
}

func (h *AppServerHost) startOnce(sctx context.Context, gen uint64, codexVersion string) (protocol.InitializeResponse, error) {
	var settings protocol.PluginSettings
	if h.getSettings != nil {
		var err error
		settings, err = h.getSettings(sctx)
		if err != nil {
			return protocol.InitializeResponse{}, err
		}
	}
	safeExtra := FilterSafeExtraArgs(settings.ExtraArgs)
	shouldSetUnloadDelay := !hasStrictConfigFlag(safeExtra) || IsCodexVersionAtLeast(codexVersion, 0, 154, 0)
	args := []string{"app-server"}
	if shouldSetUnloadDelay {
		args = append(args, "-c", "thread_unload_delay_secs=0")
	}
	args = append(args, safeExtra...)

	var earlyMu sync.Mutex
	var earlyEvents []pluginapi.ProcessStdioEvent
	unsubEarly := func() {}
	if anyStdio, ok := h.stdio.(protocol.AnyEventProcessStdio); ok {
		unsubEarly = anyStdio.OnAnyEvent(func(ev pluginapi.ProcessStdioEvent) {
			earlyMu.Lock()
			earlyEvents = append(earlyEvents, ev)
			earlyMu.Unlock()
		})
	}

	spawnReq := pluginsdk.ProcessSpawnRequest{
		Binary:       "codex",
		OverridePath: strings.TrimSpace(settings.OverridePath),
		Args:         args,
		CWDMode:      "isolated-empty",
		SandboxMode:  "none",
		Env: map[string]string{
			"PYTHONUTF8":                         "1",
			"PYTHONIOENCODING":                   "utf-8",
			"CODEX_INTERNAL_ORIGINATOR_OVERRIDE": "Plume Codex",
		},
	}
	spawned, err := h.stdio.Spawn(sctx, spawnReq)
	if err != nil {
		unsubEarly()
		return protocol.InitializeResponse{}, err
	}

	sess := &activeSession{
		procID:   spawned.ProcID,
		pid:      spawned.PID,
		exitedCh: make(chan struct{}),
	}

	earlyMu.Lock()
	var initForProc []pluginapi.ProcessStdioEvent
	for _, ev := range earlyEvents {
		if ev.ProcID == spawned.ProcID {
			initForProc = append(initForProc, ev)
		}
	}
	earlyMu.Unlock()

	// protocol.NewClient 必须是 spawned.ProcID 的首个 OnEvent 订阅者，确保完整承接 SDK 缓冲的早到 stderr/exit 事件。
	client := protocol.NewClient(protocol.ClientOptions{
		ProcessStdio:            h.stdio,
		ProcID:                  spawned.ProcID,
		InitialEvents:           initForProc,
		MaxLineBytes:            h.maxLineBytes,
		DefaultRequestTimeout:   h.requestTimeout,
		Logger:                  h.logger,
		OnNotification:          h.routeNotification,
		OnOversizedNotification: h.routeOversizedNotification,
		OnServerRequest:         h.routeServerRequest,
		OnExit: func(exitErr *protocol.ProcessExitError) {
			sess.markExited()
			h.handleUnexpectedExit(sess, exitErr)
		},
		OnTransportError: func(err error) {
			var exitErr *protocol.ProcessExitError
			if errors.As(err, &exitErr) {
				return
			}
			h.mu.Lock()
			isCurrent := h.session == sess
			h.mu.Unlock()
			if isCurrent {
				h.broadcastTransportError(err)
			}
		},
	})
	unsubEarly()
	sess.client = client
	if !sess.isExited() {
		sess.unsubscribeExit = h.stdio.OnEvent(spawned.ProcID, func(ev pluginapi.ProcessStdioEvent) {
			if ev.Kind == "exit" || ev.Kind == "error" {
				sess.markExited()
			}
		})
	}

	h.mu.Lock()
	h.startingSession = sess
	h.mu.Unlock()

	initParams := map[string]any{
		"clientInfo": map[string]any{
			"name":    "plume_codex",
			"title":   "Plume Codex",
			"version": h.clientVersion,
		},
		"capabilities": map[string]any{
			"experimentalApi":           true,
			"requiredHumanApproval":     true,
			"optOutNotificationMethods": append([]string(nil), optOutNotificationMethods...),
			"extensions": map[string]any{
				"openai/standard-form-input": map[string]any{},
			},
		},
	}

	rawInit, err := client.Request(sctx, protocol.MethodInitialize, initParams, h.requestTimeout)
	if err == nil {
		err = client.Notify(protocol.MethodInitialized, nil)
	}
	if err == nil && !h.isGeneration(gen) {
		err = errors.New("Codex app-server startup cancelled due to shutdown")
	}
	if err != nil {
		h.mu.Lock()
		if h.startingSession == sess {
			h.startingSession = nil
		}
		h.mu.Unlock()
		h.cleanupFailedAttempt(sess, err)
		return protocol.InitializeResponse{}, err
	}

	var initResp protocol.InitializeResponse
	_ = json.Unmarshal(rawInit, &initResp)
	sess.initResp = initResp

	h.mu.Lock()
	if h.startingSession == sess {
		h.startingSession = nil
	}
	h.session = sess
	if len(h.subscriptions) == 0 {
		h.scheduleIdleShutdownLocked()
	}
	h.mu.Unlock()
	return initResp, nil
}

func (h *AppServerHost) cleanupFailedAttempt(sess *activeSession, err error) {
	sess.client.Close(err)
	if !sess.isExited() {
		kctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, kerr := h.stdio.Kill(kctx, sess.procID, true)
		cancel()
		if kerr != nil && h.logger != nil {
			h.logger.Warn("Failed to kill codex process after startup error", "procId", sess.procID, "error", kerr.Error())
		}
	}
	if sess.unsubscribeExit != nil {
		sess.unsubscribeExit()
	}
}

func (h *AppServerHost) handleUnexpectedExit(sess *activeSession, exitErr *protocol.ProcessExitError) {
	h.mu.Lock()
	if h.session != sess {
		h.mu.Unlock()
		return
	}
	h.session = nil
	h.cancelIdleTimerLocked()
	subs := make([]*threadSubscription, 0, len(h.subscriptions))
	for _, sub := range h.subscriptions {
		subs = append(subs, sub)
	}
	h.clearSessionScopedStateLocked()
	h.mu.Unlock()

	if sess.unsubscribeExit != nil {
		sess.unsubscribeExit()
	}
	for _, sub := range subs {
		if sub.handlers.OnTransportError != nil {
			sub.handlers.OnTransportError(exitErr)
		}
	}
}

func (h *AppServerHost) stopSessionGracefully(sess *activeSession, reason string, threads []string) {
	if len(threads) > 0 && !sess.isExited() && !sess.client.IsClosed() {
		var wg sync.WaitGroup
		for _, tid := range threads {
			wg.Add(1)
			go func(threadID string) {
				defer wg.Done()
				uctx, cancel := context.WithTimeout(context.Background(), unsubscribeShutdownTimeout)
				defer cancel()
				if _, err := sess.client.Request(uctx, protocol.MethodThreadUnsubscribe, map[string]any{"threadId": threadID}, unsubscribeShutdownTimeout); err != nil && h.logger != nil {
					h.logger.Warn("Best-effort thread/unsubscribe failed during codex shutdown", "threadId", threadID, "error", err.Error())
				}
			}(tid)
		}
		wg.Wait()
	}

	sess.client.Close(errors.New(reason))

	if !sess.isExited() {
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := h.stdio.CloseStdin(cctx, sess.procID); err != nil && h.logger != nil {
			h.logger.Warn("closeStdin failed during codex shutdown", "procId", sess.procID, "error", err.Error())
		}
		cancel()
	}

	if !sess.isExited() && h.gracefulShutdown > 0 {
		timer := time.NewTimer(h.gracefulShutdown)
		select {
		case <-sess.exitedCh:
			timer.Stop()
		case <-timer.C:
		}
	}

	if !sess.isExited() {
		kctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if _, err := h.stdio.Kill(kctx, sess.procID, true); err != nil && h.logger != nil {
			h.logger.Warn("Force kill failed during codex shutdown", "procId", sess.procID, "error", err.Error())
		}
		cancel()
	}
	if sess.unsubscribeExit != nil {
		sess.unsubscribeExit()
	}
}

func (h *AppServerHost) isGeneration(gen uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.generation == gen
}

func (h *AppServerHost) touchActivity() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subscriptions) == 0 && h.session != nil {
		h.scheduleIdleShutdownLocked()
	}
}

func (h *AppServerHost) cancelIdleTimerLocked() {
	if h.idleTimer != nil {
		h.idleTimer.Stop()
		h.idleTimer = nil
	}
}

func (h *AppServerHost) scheduleIdleShutdownLocked() {
	h.cancelIdleTimerLocked()
	if h.session == nil || h.idleTimeout <= 0 || len(h.subscriptions) > 0 {
		return
	}
	gen := h.generation
	h.idleTimer = time.AfterFunc(h.idleTimeout, func() {
		h.mu.Lock()
		shouldStop := h.generation == gen && len(h.subscriptions) == 0 && h.session != nil
		h.idleTimer = nil
		h.mu.Unlock()
		if shouldStop {
			h.Shutdown("idle_timeout")
		}
	})
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
