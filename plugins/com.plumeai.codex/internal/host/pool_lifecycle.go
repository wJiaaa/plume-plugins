// pool_lifecycle.go 基于 enginekit.ProcessPool 实现 codex app-server 启动重试、握手与优雅退休回收。
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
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
	if h.pool == nil {
		return protocol.InitializeResponse{}, errors.New("Codex process pool is not initialized")
	}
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
	defer func() { unsubEarly() }()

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

	initFn := func(initCtx context.Context, handle *enginekit.ProcessHandle) (any, error) {
		sess := &activeSession{
			procID:   handle.ProcID,
			pid:      handle.PID,
			exitedCh: make(chan struct{}),
		}
		earlyMu.Lock()
		var initForProc []pluginapi.ProcessStdioEvent
		for _, ev := range earlyEvents {
			if ev.ProcID == handle.ProcID {
				initForProc = append(initForProc, ev)
			}
		}
		earlyMu.Unlock()

		// protocol.NewClient 必须是 handle.ProcID 的首个 OnEvent 订阅者，确保完整承接 SDK 缓冲的早到 stderr/exit 事件。
		client := protocol.NewClient(protocol.ClientOptions{
			ProcessStdio:            h.stdio,
			ProcID:                  handle.ProcID,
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
			sess.unsubscribeExit = h.stdio.OnEvent(handle.ProcID, func(ev pluginapi.ProcessStdioEvent) {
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

		rawInit, err := client.Request(initCtx, protocol.MethodInitialize, initParams, h.requestTimeout)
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
			client.Close(err)
			if sess.unsubscribeExit != nil {
				sess.unsubscribeExit()
			}
			return nil, err
		}

		var initResp protocol.InitializeResponse
		_ = json.Unmarshal(rawInit, &initResp)
		sess.initResp = initResp
		h.mu.Lock()
		if h.startingSession == sess {
			h.startingSession = nil
		}
		h.session = sess
		h.mu.Unlock()
		return sess, nil
	}

	handle, err := h.pool.Acquire(sctx, sharedServerPoolKey, spawnReq, initFn)
	if err != nil {
		return protocol.InitializeResponse{}, err
	}
	sess, _ := handle.Meta.(*activeSession)
	if sess == nil {
		return protocol.InitializeResponse{}, errors.New("Codex app-server session metadata missing")
	}
	h.attachLeasesForActiveSubscriptions()
	return sess.initResp, nil
}

func (h *AppServerHost) attachLeasesForActiveSubscriptions() {
	if h.pool == nil {
		return
	}
	h.mu.Lock()
	var need []*threadSubscription
	for _, sub := range h.subscriptions {
		if sub.releaseLease == nil {
			need = append(need, sub)
		}
	}
	h.mu.Unlock()
	for _, sub := range need {
		release, err := h.pool.AcquireLease(sharedServerPoolKey)
		if err != nil {
			return
		}
		h.mu.Lock()
		stillSub := false
		for _, cur := range h.subscriptions {
			if cur == sub {
				stillSub = true
				break
			}
		}
		if stillSub && sub.releaseLease == nil {
			sub.releaseLease = release
		} else {
			h.mu.Unlock()
			release()
			continue
		}
		h.mu.Unlock()
	}
}

func (h *AppServerHost) handleUnexpectedExit(sess *activeSession, exitErr *protocol.ProcessExitError) {
	h.mu.Lock()
	if h.session != sess {
		h.mu.Unlock()
		return
	}
	h.session = nil
	subs := make([]*threadSubscription, 0, len(h.subscriptions))
	for _, sub := range h.subscriptions {
		subs = append(subs, sub)
	}
	h.clearSessionScopedStateLocked()
	h.mu.Unlock()

	if sess.unsubscribeExit != nil {
		sess.unsubscribeExit()
	}
	if h.pool != nil {
		go h.pool.NotifyExited(sharedServerPoolKey, sess.procID, "unexpected_exit", exitErr)
	}
	for _, sub := range subs {
		if sub.handlers.OnTransportError != nil {
			sub.handlers.OnTransportError(exitErr)
		}
	}
}

func (h *AppServerHost) onPoolRetire(handle *enginekit.ProcessHandle, reason string) {
	if handle == nil {
		return
	}
	sess, _ := handle.Meta.(*activeSession)
	if sess == nil {
		return
	}
	h.mu.Lock()
	var (
		subsToNotify    []*threadSubscription
		threadsToUnload []string
	)
	if h.session == sess {
		h.session = nil
		for _, sub := range h.subscriptions {
			subsToNotify = append(subsToNotify, sub)
		}
		for tid := range h.loadedThreads {
			threadsToUnload = append(threadsToUnload, tid)
		}
		h.clearSessionScopedStateLocked()
	}
	h.mu.Unlock()

	if len(subsToNotify) > 0 {
		err := fmt.Errorf("Codex app-server %s", reason)
		for _, sub := range subsToNotify {
			if sub.handlers.OnTransportError != nil {
				sub.handlers.OnTransportError(err)
			}
		}
	}
	if len(threadsToUnload) > 0 && !sess.isExited() && !sess.client.IsClosed() {
		var wg sync.WaitGroup
		for _, tid := range threadsToUnload {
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
	if sess.unsubscribeExit != nil {
		sess.unsubscribeExit()
	}
}

func (h *AppServerHost) isGeneration(gen uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.generation == gen
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
