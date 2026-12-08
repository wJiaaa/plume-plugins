// session_actions.go 实现 Codex 扩展动作回合：原生 thread/compact/start 上下文压缩与 ephemeral 隔离自动会话标题生成。
package engine

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/policy"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	compactActionTimeout = 60 * time.Second
	compactSettleGrace   = 120 * time.Millisecond
	titleActionTimeout   = 20 * time.Second
	maxTitleInputRunes   = 500
	maxTitleOutputRunes  = 30
	minTitleOutputRunes  = 2
)

// RunCompactTurn 执行 action="compact" 原生上下文压缩动作。
func (c *SessionCoordinator) RunCompactTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	cli, early := c.probeReadyCLI(ctx)
	if early != nil {
		return *early
	}
	return c.runCompactTurn(ctx, run, cli)
}

func (c *SessionCoordinator) runCompactTurn(ctx context.Context, run TurnRun, cli CLIInfo) pluginapi.EngineTurnResult {
	store := run.SessionStore()
	sid := run.Request().SessionID
	var stored *StoredThreadState
	if st, found, err := c.loadSessionBinding(ctx, sid, store); err == nil && found && strings.TrimSpace(st.ThreadID) != "" {
		stored = &st
	}
	if stored == nil {
		return pluginapi.EngineTurnResult{
			StopReason:   "error",
			ErrorMessage: "当前会话尚未建立可压缩的 Codex 原生线程。",
		}
	}

	ver := derefStr(cli.Version)
	if _, err := c.host.EnsureStarted(ctx, ver); err != nil {
		if isAbortErr(ctx, err) {
			return pluginapi.EngineTurnResult{StopReason: "aborted"}
		}
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: translator.FormatErrorMessage(err)}
	}

	threadID := strings.TrimSpace(stored.ThreadID)
	cwd := strings.TrimSpace(stored.CWD)
	if cwd == "" {
		cwd = strings.TrimSpace(run.Request().CWD)
	}
	coldResumed := false
	if !c.host.IsThreadLoaded(threadID) {
		resumeParams := map[string]any{
			"threadId":          threadID,
			"cwd":               cwd,
			"approvalPolicy":    "on-request",
			"approvalsReviewer": policy.DefaultApprovalsReviewer,
			"sandbox":           "read-only",
		}
		resumed, ok, err := c.tryResumeThread(ctx, threadID, resumeParams, ver)
		if err != nil {
			if isAbortErr(ctx, err) {
				return pluginapi.EngineTurnResult{StopReason: "aborted"}
			}
			return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: translator.FormatErrorMessage(err)}
		}
		if !ok {
			return pluginapi.EngineTurnResult{
				StopReason:   "error",
				ErrorMessage: "未找到可压缩的 Codex 线程记录，请先发送一条消息建立会话。",
			}
		}
		threadID = resumed.threadID
		coldResumed = true
		// 压缩冷恢复未携带正常回合的 MCP/developerInstructions，严禁标记为可热复用，并清空上下文指纹迫使下轮完整重载。
		if stored.MCPFingerprint != "" || stored.DevInstrHash != "" || len(stored.MCPServerNames) > 0 {
			c.persistThreadState(ctx, sid, store, threadID, cwd, stored.Model, "", "", nil, "", stored.BriefingDelivered)
		}
	}
	_ = coldResumed

	var (
		mu            sync.Mutex
		usedTokens    int
		winTokens     int
		compactTurnID string
		doneCh        = make(chan turnTerminalState, 1)
		compactedCh   = make(chan struct{}, 1)
		settleOnce    sync.Once
		compactedOnce sync.Once
	)
	settle := func(st turnTerminalState) { settleOnce.Do(func() { doneCh <- st }) }
	markCompacted := func() { compactedOnce.Do(func() { compactedCh <- struct{}{} }) }
	recordCompactTurn := func(tid string) {
		tid = strings.TrimSpace(tid)
		if tid == "" {
			return
		}
		mu.Lock()
		compactTurnID = tid
		mu.Unlock()
		c.recordCompletedTurnID(threadID, tid)
	}

	disposeSub := c.host.SubscribeThread(threadID, protocol.ThreadSubscriptionHandlers{
		OnNotification: func(method string, params map[string]any) {
			if tid := extractTurnIDFromParams(params); tid != "" {
				recordCompactTurn(tid)
			}
			switch method {
			case "thread/tokenUsage/updated":
				if u, w := extractCompactTokenEstimate(params); u > 0 || w > 0 {
					mu.Lock()
					if u > 0 {
						usedTokens = u
					}
					if w > 0 {
						winTokens = w
					}
					mu.Unlock()
				}
			case "thread/compacted":
				markCompacted()
			case "item/completed":
				if item, ok := params["item"].(map[string]any); ok {
					if strings.EqualFold(strVal(item["type"]), "contextCompaction") {
						markCompacted()
					}
				}
			case "turn/completed":
				info := extractTurnCompletedInfo(params)
				recordCompactTurn(info.turnID)
				settle(turnTerminalState{kind: "completed", status: info.status, errorMsg: info.errorMsg})
			}
		},
		OnServerRequest: func(_ context.Context, method string, _ map[string]any, _ protocol.RPCID) (any, error) {
			return nil, &protocol.RPCError{Code: protocol.CodeMethodNotFound, Message: "Interactive request disallowed during compact: " + method, Method: method}
		},
		OnTransportError: func(err error) {
			settle(turnTerminalState{kind: "transport_error", errorMsg: translator.FormatErrorMessage(err)})
		},
	})
	defer func() {
		disposeSub()
		mu.Lock()
		tid := compactTurnID
		mu.Unlock()
		if tid != "" {
			c.recordCompletedTurnID(threadID, tid)
		}
	}()

	cctx, cancel := context.WithTimeout(ctx, compactActionTimeout)
	defer cancel()
	rawCompact, err := c.host.Request(cctx, protocol.MethodThreadCompactStart, map[string]any{"threadId": threadID}, compactActionTimeout, ver)
	if err != nil {
		if isAbortErr(ctx, err) {
			return pluginapi.EngineTurnResult{StopReason: "aborted"}
		}
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: translator.FormatErrorMessage(err)}
	}
	var compactResp map[string]any
	if json.Unmarshal(rawCompact, &compactResp) == nil {
		recordCompactTurn(extractTurnIDFromParams(compactResp))
	}

	var terminal turnTerminalState
	select {
	case terminal = <-doneCh:
	case <-compactedCh:
		// 短暂等待紧随 thread/compacted 的 thread/tokenUsage/updated 与 turn/completed，避免残留事件串扰下轮。
		grace := time.NewTimer(compactSettleGrace)
		select {
		case terminal = <-doneCh:
			grace.Stop()
		case <-grace.C:
			terminal = turnTerminalState{kind: "completed", status: "completed"}
		case <-cctx.Done():
			grace.Stop()
			terminal = turnTerminalState{kind: "completed", status: "completed"}
		}
	case <-cctx.Done():
		if ctx.Err() != nil {
			return pluginapi.EngineTurnResult{StopReason: "aborted"}
		}
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: "Codex 上下文压缩超时，请稍后重试。"}
	}

	if terminal.kind == "transport_error" || terminal.status == "failed" {
		msg := terminal.errorMsg
		if msg == "" {
			msg = "Codex 上下文压缩失败。"
		}
		_ = run.Emit(ctx, pluginapi.EngineTurnEvent{Kind: "compaction", Text: msg, IsError: true})
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msg}
	}
	if terminal.status == "interrupted" || terminal.kind == "aborted" {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}
	}

	mu.Lock()
	u, w := usedTokens, winTokens
	mu.Unlock()
	_ = run.Emit(ctx, pluginapi.EngineTurnEvent{
		Kind:         "compaction",
		Text:         "Context compacted.",
		UsedTokens:   u,
		WindowTokens: w,
	})
	return pluginapi.EngineTurnResult{StopReason: "done", Text: "Context compacted.", InputTokens: u}
}

// RunTitleTurn 执行 action="title" 自动会话标题生成动作。
func (c *SessionCoordinator) RunTitleTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	cli, early := c.probeReadyCLI(ctx)
	if early != nil {
		return *early
	}
	return c.runTitleTurn(ctx, run, cli)
}

func (c *SessionCoordinator) runTitleTurn(ctx context.Context, run TurnRun, cli CLIInfo) pluginapi.EngineTurnResult {
	req := run.Request()
	userMsg, assistantMsg := splitCodexTitlePayload(req.Text, req.DisplayText)
	if strings.TrimSpace(userMsg) == "" {
		return pluginapi.EngineTurnResult{StopReason: "done"}
	}
	ver := derefStr(cli.Version)
	if _, err := c.host.EnsureStarted(ctx, ver); err != nil {
		return pluginapi.EngineTurnResult{StopReason: "done"}
	}

	tctx, cancel := context.WithTimeout(ctx, titleActionTimeout)
	defer cancel()

	cwd := strings.TrimSpace(req.CWD)
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	startParams := map[string]any{
		"cwd":               cwd,
		"approvalPolicy":    "on-request",
		"approvalsReviewer": policy.DefaultApprovalsReviewer,
		"sandbox":           "read-only",
		"ephemeral":         true,
	}
	if m := strings.TrimSpace(req.ModelID); m != "" {
		startParams["model"] = m
	}
	rawStart, err := c.requestThreadWithConfigFallback(tctx, protocol.MethodThreadStart, startParams, ver)
	if err != nil {
		return pluginapi.EngineTurnResult{StopReason: "done"}
	}
	thr := parseThreadResponse(rawStart, "")
	if thr.threadID == "" {
		return pluginapi.EngineTurnResult{StopReason: "done"}
	}
	defer func() {
		uctx, ucancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer ucancel()
		_, _ = c.host.Request(uctx, protocol.MethodThreadUnsubscribe, map[string]any{"threadId": thr.threadID}, 2*time.Second, ver)
	}()

	var (
		transMu    sync.Mutex
		trans      = translator.New(translator.Options{Emit: func(pluginapi.EngineTurnEvent) error { return nil }})
		doneCh     = make(chan turnTerminalState, 1)
		settleOnce sync.Once
	)
	settle := func(st turnTerminalState) { settleOnce.Do(func() { doneCh <- st }) }

	disposeSub := c.host.SubscribeThread(thr.threadID, protocol.ThreadSubscriptionHandlers{
		OnNotification: func(method string, params map[string]any) {
			transMu.Lock()
			_ = trans.HandleNotification(method, params)
			transMu.Unlock()
			if method == "turn/completed" {
				info := extractTurnCompletedInfo(params)
				settle(turnTerminalState{kind: "completed", status: info.status, errorMsg: info.errorMsg})
			}
		},
		OnServerRequest: func(_ context.Context, method string, _ map[string]any, _ protocol.RPCID) (any, error) {
			return nil, &protocol.RPCError{Code: protocol.CodeMethodNotFound, Message: "Interactive request disallowed during title generation: " + method, Method: method}
		},
		OnTransportError: func(err error) {
			settle(turnTerminalState{kind: "transport_error", errorMsg: err.Error()})
		},
	})
	defer disposeSub()

	turnParams := map[string]any{
		"threadId":          thr.threadID,
		"input":             []map[string]any{{"type": "text", "text": buildCodexTitlePrompt(userMsg, assistantMsg)}},
		"cwd":               cwd,
		"approvalPolicy":    "on-request",
		"approvalsReviewer": policy.DefaultApprovalsReviewer,
		"sandboxPolicy":     policy.ResolveTurnPolicy(policy.TurnPolicyInput{ReadOnly: true}).TurnSandboxPolicy,
	}
	if sumVal, ok := c.resolveSummaryForTurn(ver); ok {
		turnParams["summary"] = sumVal
	}
	if m := strings.TrimSpace(req.ModelID); m != "" {
		turnParams["model"] = m
	}
	if _, err := c.requestEphemeralTurnWithFallback(tctx, turnParams, ver); err != nil {
		return pluginapi.EngineTurnResult{StopReason: "done"}
	}

	select {
	case <-doneCh:
	case <-tctx.Done():
		return pluginapi.EngineTurnResult{StopReason: "done"}
	}

	transMu.Lock()
	res := trans.BuildResult("", "")
	transMu.Unlock()
	title := cleanCodexSessionTitle(res.Text)
	if title != "" {
		_ = run.Emit(ctx, pluginapi.EngineTurnEvent{Kind: "session_title", Text: title})
		c.syncBoundThreadName(ctx, req.SessionID, run.SessionStore(), title, ver)
	}
	return pluginapi.EngineTurnResult{StopReason: "done", Text: title}
}

func (c *SessionCoordinator) syncBoundThreadName(ctx context.Context, sessionID string, store KVStore, title, codexVersion string) {
	if store == nil || title == "" {
		return
	}
	st, found, err := c.loadSessionBinding(ctx, sessionID, store)
	if err != nil || !found || strings.TrimSpace(st.ThreadID) == "" {
		return
	}
	nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if ext, ok := c.host.(hostExtendedOps); ok {
		_ = ext.SetThreadName(nctx, strings.TrimSpace(st.ThreadID), title, codexVersion)
		return
	}
	_, _ = c.host.Request(nctx, protocol.MethodThreadNameSet, map[string]any{
		"threadId": strings.TrimSpace(st.ThreadID),
		"name":     title,
	}, 3*time.Second, codexVersion)
}

func extractCompactTokenEstimate(params map[string]any) (used, window int) {
	if params == nil {
		return 0, 0
	}
	tu, _ := params["tokenUsage"].(map[string]any)
	if tu == nil {
		tu = params
	}
	if w, ok := numToInt(tu["modelContextWindow"]); ok && w > 0 {
		window = w
	}
	for _, key := range []string{"last", "total"} {
		if sub, ok := tu[key].(map[string]any); ok {
			if u, ok := numToInt(sub["totalTokens"]); ok && u > 0 {
				used = u
				break
			}
			if u, ok := numToInt(sub["inputTokens"]); ok && u > 0 {
				used = u
				break
			}
		}
	}
	return used, window
}

func numToInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}
