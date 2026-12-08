// session_oneshot.go 实现 v2.2 action="oneshot" 无工具纯文本隔离单轮生成与 SessionBindingStore / state.sync 绑定管理。
package engine

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/policy"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	oneshotToollessDirective = "Respond in plain text only. Do not invoke any tools, shell commands, web search, or file edits."
	oneshotUnsubTimeout      = 2 * time.Second
)

// HandleStateSync 响应宿主下发的 state.sync(scope="sessionStore") 清理或更新通知，
// 同步驱逐 enginekit.SessionBindingStore 内存镜像与协调器内部线程状态缓存。
func (c *SessionCoordinator) HandleStateSync(body pluginapi.StateSyncBody) bool {
	if c == nil || c.bindings == nil {
		return false
	}
	handled, _ := c.bindings.HandleStateSync(body)
	return handled
}

// CachedSessionBinding 返回指定会话当前内存镜像中的 Codex 线程绑定副本（供诊断与单测核验）。
func (c *SessionCoordinator) CachedSessionBinding(sessionID string) (StoredThreadState, bool) {
	if c == nil || c.bindings == nil {
		return StoredThreadState{}, false
	}
	return c.bindings.Cached(sessionID)
}

func (c *SessionCoordinator) onSessionBindingInvalidated(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sessionID == "" {
		clear(c.sessionThreadByID)
		clear(c.completedTurnsByThr)
		clear(c.lastServiceTierByThr)
		clear(c.threadModelByThr)
		return
	}
	if tid := c.sessionThreadByID[sessionID]; tid != "" {
		delete(c.completedTurnsByThr, tid)
		delete(c.lastServiceTierByThr, tid)
		delete(c.threadModelByThr, tid)
	}
	delete(c.sessionThreadByID, sessionID)
}

func (c *SessionCoordinator) loadSessionBinding(ctx context.Context, sessionID string, store KVStore) (StoredThreadState, bool, error) {
	if c.bindings == nil {
		return StoredThreadState{}, false, nil
	}
	st, ok, err := c.bindings.Load(ctx, sessionID, store)
	if err == nil && ok && strings.TrimSpace(sessionID) != "" && strings.TrimSpace(st.ThreadID) != "" {
		c.recordSessionThread(sessionID, st.ThreadID)
	}
	return st, ok, err
}

func (c *SessionCoordinator) saveSessionBinding(ctx context.Context, sessionID string, store KVStore, st StoredThreadState) error {
	if c.bindings == nil {
		return nil
	}
	if err := c.bindings.Save(ctx, sessionID, store, st); err != nil {
		return err
	}
	if strings.TrimSpace(sessionID) != "" && strings.TrimSpace(st.ThreadID) != "" {
		c.recordSessionThread(sessionID, st.ThreadID)
	}
	return nil
}

func (c *SessionCoordinator) recordSessionThread(sessionID, threadID string) {
	sid, tid := strings.TrimSpace(sessionID), strings.TrimSpace(threadID)
	if sid == "" || tid == "" {
		return
	}
	c.mu.Lock()
	if c.sessionThreadByID == nil {
		c.sessionThreadByID = make(map[string]string)
	}
	c.sessionThreadByID[sid] = tid
	c.mu.Unlock()
}

type protectedDirsProvider interface {
	ProtectedDirs() []string
}

func (c *SessionCoordinator) resolveProtectedDirs(cli CLIInfo) []string {
	var extra []string
	if p, ok := c.discovery.(protectedDirsProvider); ok {
		extra = p.ProtectedDirs()
	}
	return enginekit.MergeBlockedRoots(cli.ProtectedDirs, extra)
}

// RunOneshotTurn 执行 v2.2 action="oneshot" 无工具纯文本隔离单轮生成。
func (c *SessionCoordinator) RunOneshotTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	cli, early := c.probeReadyCLI(ctx)
	if early != nil {
		return *early
	}
	return c.runOneshotTurn(ctx, run, cli)
}

func isOneshotForbiddenToolEvent(kind string) bool {
	switch kind {
	case "tool_use_start", "tool_use_delta", "tool_start", "tool_output_delta", "tool_done", "file_will_write", "file_changed":
		return true
	default:
		return false
	}
}

// runOneshotTurn 执行 v2.2 action="oneshot" 无工具纯文本隔离单轮生成：
// - 使用 ephemeral + read-only 临时线程，拒绝任何反向工具审批/问答请求；
// - 一旦检测到实际工具活动事件立即中止回合并返回失败，绝不吞掉工具事件报成功；
// - 绝不读取或写入 run.SessionStore()，不污染或新建持久化会话绑定；
// - 返回真实正文、思考与 token 用量，失败或取消时原样返回真实停止原因与错误。
func (c *SessionCoordinator) runOneshotTurn(ctx context.Context, run TurnRun, cli CLIInfo) pluginapi.EngineTurnResult {
	if ctx.Err() != nil {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}
	}
	req := run.Request()
	rawText := req.Text
	if strings.TrimSpace(rawText) == "" {
		rawText = req.DisplayText
	}
	assembled := enginekit.AssembleTurnPrompt(enginekit.PromptAssemblyInput{
		UserText:                      rawText,
		Briefing:                      req.Briefing,
		SystemPromptAppend:            req.SystemPromptAppend,
		IsNewSession:                  true,
		SystemPromptSupportedNatively: true,
	})
	if strings.TrimSpace(assembled.CombinedText) == "" {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: "oneshot prompt is empty"}
	}

	ver := derefStr(cli.Version)
	if _, err := c.host.EnsureStarted(ctx, ver); err != nil {
		return abortOrErrorTurnResult(ctx, err)
	}

	cwd := strings.TrimSpace(req.CWD)
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	devInstr := oneshotToollessDirective
	if assembled.NativeSystemPrompt != "" {
		devInstr = assembled.NativeSystemPrompt + "\n\n" + oneshotToollessDirective
	}

	startParams := map[string]any{
		"cwd":                   cwd,
		"approvalPolicy":        "on-request",
		"approvalsReviewer":     policy.DefaultApprovalsReviewer,
		"sandbox":               "read-only",
		"ephemeral":             true,
		"developerInstructions": devInstr,
	}
	if m := strings.TrimSpace(req.ModelID); m != "" {
		startParams["model"] = m
	}

	rawStart, err := c.requestThreadWithConfigFallback(ctx, protocol.MethodThreadStart, startParams, ver)
	if err != nil {
		return abortOrErrorTurnResult(ctx, err)
	}
	thr := parseThreadResponse(rawStart, "")
	if thr.threadID == "" {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: "Codex thread/start did not return a thread id for oneshot"}
	}
	defer func() {
		uctx, ucancel := context.WithTimeout(context.Background(), oneshotUnsubTimeout)
		defer ucancel()
		_, _ = c.host.Request(uctx, protocol.MethodThreadUnsubscribe, map[string]any{"threadId": thr.threadID}, oneshotUnsubTimeout, ver)
	}()

	var (
		transMu       sync.Mutex
		turnIDMu      sync.Mutex
		violationMu   sync.Mutex
		toolViolation string
		codexTurnID   string
		doneCh        = make(chan turnTerminalState, 1)
		settleOnce    sync.Once
		interruptOnce sync.Once
	)
	settle := func(st turnTerminalState) { settleOnce.Do(func() { doneCh <- st }) }
	interruptTurn := func() {
		interruptOnce.Do(func() {
			turnIDMu.Lock()
			target := codexTurnID
			turnIDMu.Unlock()
			if target == "" {
				return
			}
			ictx, icancel := context.WithTimeout(context.Background(), turnInterruptTimeout)
			_, _ = c.host.Request(ictx, protocol.MethodTurnInterrupt, map[string]any{
				"threadId": thr.threadID,
				"turnId":   target,
			}, turnInterruptTimeout, ver)
			icancel()
		})
	}
	trans := translator.New(translator.Options{
		Emit: func(ev pluginapi.EngineTurnEvent) error {
			// oneshot 严禁任何工具调用或文件写操作：一旦产生工具活动事件立即判失败并中止回合。
			if isOneshotForbiddenToolEvent(ev.Kind) {
				msg := "oneshot turn aborted: tool activity is forbidden (" + ev.Kind + ")"
				violationMu.Lock()
				if toolViolation == "" {
					toolViolation = msg
				}
				violationMu.Unlock()
				go interruptTurn()
				settle(turnTerminalState{kind: "completed", status: "failed", errorMsg: msg})
				return nil
			}
			if ev.Kind != "text" && ev.Kind != "thinking" {
				return nil
			}
			violationMu.Lock()
			violated := toolViolation != ""
			violationMu.Unlock()
			if violated {
				return nil
			}
			return run.Emit(ctx, ev)
		},
	})

	disposeSub := c.host.SubscribeThread(thr.threadID, protocol.ThreadSubscriptionHandlers{
		OnNotification: func(method string, params map[string]any) {
			if method == "turn/started" {
				if tid := extractTurnIDFromParams(params); tid != "" {
					turnIDMu.Lock()
					if codexTurnID == "" {
						codexTurnID = tid
					}
					turnIDMu.Unlock()
				}
			}
			transMu.Lock()
			_ = trans.HandleNotification(method, params)
			transMu.Unlock()
			if method == "turn/completed" {
				info := extractTurnCompletedInfo(params)
				settle(turnTerminalState{kind: "completed", status: info.status, errorMsg: info.errorMsg, codexErrorInfo: info.codexErrorInfo})
			}
		},
		OnServerRequest: func(_ context.Context, method string, _ map[string]any, _ protocol.RPCID) (any, error) {
			return nil, &protocol.RPCError{
				Code:    protocol.CodeMethodNotFound,
				Message: "Interactive request disallowed during oneshot: " + method,
				Method:  method,
			}
		},
		OnTransportError: func(err error) {
			settle(turnTerminalState{kind: "transport_error", errorMsg: translator.FormatErrorMessage(err)})
		},
	})
	defer disposeSub()

	turnParams := map[string]any{
		"threadId":          thr.threadID,
		"input":             []map[string]any{{"type": "text", "text": assembled.CombinedText}},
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
	if eff := normalizeEffortSetting(req.ThinkingEffort); eff != "" {
		turnParams["effort"] = eff
	}

	rawTurn, err := c.requestEphemeralTurnWithFallback(ctx, turnParams, ver)
	if err != nil {
		return abortOrErrorTurnResult(ctx, err)
	}
	if tid := extractTurnIDFromStartResp(rawTurn); tid != "" {
		turnIDMu.Lock()
		codexTurnID = tid
		turnIDMu.Unlock()
		transMu.Lock()
		trans.SetExpectedTurnID(tid)
		transMu.Unlock()
	}

	var terminal turnTerminalState
	select {
	case terminal = <-doneCh:
	case <-ctx.Done():
		interruptTurn()
		return pluginapi.EngineTurnResult{StopReason: "aborted"}
	}

	aborted := ctx.Err() != nil
	res := finalizeTurnResult(&transMu, trans, terminal, aborted, nil)
	violationMu.Lock()
	violation := toolViolation
	violationMu.Unlock()
	if violation != "" {
		res.StopReason = "error"
		res.ErrorMessage = violation
	}
	return res
}

func (c *SessionCoordinator) requestEphemeralTurnWithFallback(ctx context.Context, params map[string]any, codexVersion string) (json.RawMessage, error) {
	cur := params
	strippedSummary := false
	for {
		raw, err := c.host.Request(ctx, protocol.MethodTurnStart, cur, turnStartTimeout, codexVersion)
		if err == nil {
			if strippedSummary {
				c.markSummaryUnsupported(codexVersion)
			}
			return raw, nil
		}
		if isAbortErr(ctx, err) {
			return nil, err
		}
		corpus := collectErrorCorpus(err)
		if reInvalidParamsError.MatchString(corpus) {
			if cur["approvalsReviewer"] != nil && reApprovalsReviewerError.MatchString(corpus) {
				cur = stripParamKey(cur, "approvalsReviewer")
				continue
			}
			if cur["summary"] != nil {
				strippedSummary = true
				cur = stripParamKey(cur, "summary")
				continue
			}
			if cur["approvalsReviewer"] != nil {
				cur = stripParamKey(cur, "approvalsReviewer")
				continue
			}
		}
		return nil, err
	}
}
