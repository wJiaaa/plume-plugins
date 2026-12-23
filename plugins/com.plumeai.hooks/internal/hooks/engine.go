// engine.go 实现 com.plumeai.hooks 的 9 大生命周期核心调度引擎：
// 单快照收集与匹配、按会话有界并发隔离、SessionStart 不可回滚首触标记、独立 3 次 Stop 续跑上限、
// 异步任务截断代际核验与优雅关停子进程全树回收。
package hooks

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"
)

// EngineConfig 配置钩子引擎的存储、子进程执行器、记录上限与时钟。
type EngineConfig struct {
	Store                *Store
	Executor             CommandExecutor
	MaxRecordsPerSession int
	MaxGlobalRecords     int
	MaxStopContinuations int
	QuitTimeout          time.Duration
	Clock                func() time.Time
	OnSessionRecordAdded func(sessionID string)
}

// Engine 协调 9 大钩子事件的快照加载、匹配、信任核验、并发执行与纯内存运行记录。
type Engine struct {
	store                *Store
	executor             CommandExecutor
	records              *RecordBuffer
	maxStop              int
	quitTimeout          time.Duration
	nowFn                func() time.Time
	onSessionRecordAdded func(sessionID string)

	stateMu        sync.Mutex
	sessionStarted map[string]bool
	sessionGen     map[string]uint64
	stopCounts     map[string]int // sessionID + "\x00" + turnID
	stopFailDone   map[string]bool
	sessionSems    map[string]chan struct{}

	bgMu     sync.Mutex
	closed   bool
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
}

// NewEngine 创建钩子调度引擎。
func NewEngine(cfg EngineConfig) *Engine {
	execImpl := cfg.Executor
	if execImpl == nil {
		execImpl = NewOSExecutor()
	}
	maxStop := cfg.MaxStopContinuations
	if maxStop <= 0 {
		maxStop = MaxStopContinuations
	}
	quitTimeout := cfg.QuitTimeout
	if quitTimeout <= 0 {
		quitTimeout = SessionEndQuitTimeout
	}
	nowFn := cfg.Clock
	if nowFn == nil {
		nowFn = time.Now
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Engine{
		store:                cfg.Store,
		executor:             execImpl,
		records:              NewRecordBuffer(cfg.MaxRecordsPerSession, cfg.MaxGlobalRecords),
		maxStop:              maxStop,
		quitTimeout:          quitTimeout,
		nowFn:                nowFn,
		onSessionRecordAdded: cfg.OnSessionRecordAdded,
		sessionStarted:       map[string]bool{},
		sessionGen:           map[string]uint64{},
		stopCounts:           map[string]int{},
		stopFailDone:         map[string]bool{},
		sessionSems:          map[string]chan struct{}{},
		bgCtx:                bgCtx,
		bgCancel:             bgCancel,
	}
}

// Records 返回底层内存环形运行记录缓冲区。
func (e *Engine) Records() *RecordBuffer { return e.records }

// Store 返回底层配置与信任存储。
func (e *Engine) Store() *Store { return e.store }

// IsSessionStarted 报告指定会话是否已触发过首次 SessionStart。
func (e *Engine) IsSessionStarted(sessionID string) bool {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.sessionStarted[sessionID]
}

// ResetSessionStarted 清除指定会话的首次启动标记（用于 workspace_changed 或全量截断后重新触发）。
func (e *Engine) ResetSessionStarted(sessionID string) {
	e.stateMu.Lock()
	delete(e.sessionStarted, sessionID)
	e.stateMu.Unlock()
}

// ClaimStopFailure 按 sessionID + turnID 幂等认领一次 StopFailure，防止 turn.finished 与 turn.recovered 重复触发。
func (e *Engine) ClaimStopFailure(sessionID, turnID string) bool {
	if strings.TrimSpace(sessionID) == "" {
		return true
	}
	key := stopTurnKey(sessionID, turnID)
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if e.stopFailDone[key] {
		return false
	}
	if len(e.stopFailDone) > 4096 {
		e.stopFailDone = map[string]bool{}
	}
	e.stopFailDone[key] = true
	return true
}

// ClearSession 清理会话维度全部运行态（SessionStart 标记、Stop 续跑计数、异步代际与内存记录）。
func (e *Engine) ClearSession(sessionID string) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	e.stateMu.Lock()
	delete(e.sessionStarted, sessionID)
	e.sessionGen[sessionID]++
	prefix := sessionID + "\x00"
	for k := range e.stopCounts {
		if strings.HasPrefix(k, prefix) {
			delete(e.stopCounts, k)
		}
	}
	for k := range e.stopFailDone {
		if strings.HasPrefix(k, prefix) {
			delete(e.stopFailDone, k)
		}
	}
	delete(e.sessionSems, sessionID)
	e.stateMu.Unlock()
	e.records.ClearSession(sessionID)
}

// TruncateSession 裁切指定会话 >= cutoffMs 的内存记录、推进异步代际并重置续跑计数（cutoffMs == 0 时清除首启标记）。
func (e *Engine) TruncateSession(sessionID string, cutoffMs int64) {
	if strings.TrimSpace(sessionID) == "" {
		return
	}
	e.stateMu.Lock()
	e.sessionGen[sessionID]++
	prefix := sessionID + "\x00"
	for k := range e.stopCounts {
		if strings.HasPrefix(k, prefix) {
			delete(e.stopCounts, k)
		}
	}
	if cutoffMs <= 0 {
		delete(e.sessionStarted, sessionID)
		for k := range e.stopFailDone {
			if strings.HasPrefix(k, prefix) {
				delete(e.stopFailDone, k)
			}
		}
	}
	e.stateMu.Unlock()
	e.records.TruncateSession(sessionID, cutoffMs)
}

// Close 立即取消并强杀所有在途同步/异步子进程树，在 ctx 预算内等待全部异步协程收敛。
func (e *Engine) Close(ctx context.Context) error {
	e.bgMu.Lock()
	e.closed = true
	e.bgMu.Unlock()
	e.bgCancel()
	if e.executor != nil {
		e.executor.KillAll()
	}
	done := make(chan struct{})
	go func() {
		e.bgWG.Wait()
		close(done)
	}()
	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) acquireSessionSlot(ctx context.Context, sessionID string) (func(), error) {
	if strings.TrimSpace(sessionID) == "" {
		return func() {}, nil
	}
	e.stateMu.Lock()
	sem := e.sessionSems[sessionID]
	if sem == nil {
		sem = make(chan struct{}, MaxPerSessionConcurrent)
		e.sessionSems[sessionID] = sem
	}
	e.stateMu.Unlock()

	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Dispatch 执行指定生命周期事件的全部匹配钩子并返回聚合裁决与上下文注入结果。
func (e *Engine) Dispatch(ctx context.Context, in DispatchInput) (DispatchResult, error) {
	res := DispatchResult{Event: in.Event}
	if !IsValidEvent(in.Event) {
		return res, fmt.Errorf("hooks: unsupported event %q", in.Event)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// SessionStart 在单会话生命周期内仅运行一次；一经认领即保留首次标记，后续 UserPromptSubmit 阻断绝不回滚。
	if in.Event == EventSessionStart && in.SessionID != "" {
		e.stateMu.Lock()
		already := e.sessionStarted[in.SessionID]
		if !already {
			e.sessionStarted[in.SessionID] = true
		}
		e.stateMu.Unlock()
		if already {
			return res, nil
		}
	}

	release, err := e.acquireSessionSlot(ctx, in.SessionID)
	if err != nil {
		return res, err
	}
	defer release()

	eventCtx := ctx
	var eventCancel context.CancelFunc
	if in.Event == EventSessionEnd && strings.EqualFold(strings.TrimSpace(in.Reason), SessionEndQuit) {
		eventCtx, eventCancel = context.WithTimeout(ctx, e.quitTimeout)
		defer eventCancel()
	}

	eventTS := e.nowFn().UnixMilli()
	e.stateMu.Lock()
	curGen := e.sessionGen[in.SessionID]
	e.stateMu.Unlock()

	candidates, loadErrs := e.collectEventHooks(in.Event, in.WorkspaceDir)
	for _, le := range loadErrs {
		rec := e.appendRecord(RunRecord{
			Timestamp: eventTS,
			SessionID: in.SessionID,
			TurnID:    in.TurnID,
			CallID:    in.CallID,
			Event:     in.Event,
			Scope:     ScopeProject,
			Status:    RunStatusFailed,
			ExitCode:  -1,
			Error:     le,
		})
		res.Records = append(res.Records, rec)
	}
	if len(candidates) == 0 {
		return res, nil
	}

	curStopCount := 0
	if in.Event == EventStop {
		e.stateMu.Lock()
		curStopCount = e.stopCounts[stopTurnKey(in.SessionID, in.TurnID)]
		e.stateMu.Unlock()
		res.ContinuationCount = curStopCount
	}

	stdinBytes, err := EncodeStdinPayload(in, curStopCount)
	if err != nil {
		return res, fmt.Errorf("hooks: encode stdin payload: %w", err)
	}

	target := MatchTarget(in)
	stopRequested := false
	stopReason := ""

	for _, cand := range candidates {
		if eventCtx.Err() != nil {
			break
		}
		if !cand.Definition.IsEnabled() {
			continue
		}
		matched, merr := Matches(in.Event, cand.Matcher, target)
		if merr != nil {
			res.Records = append(res.Records, e.appendSimpleRecord(eventTS, cand, in, RunStatusFailed, -1, "", merr.Error(), false))
			continue
		}
		if !matched {
			continue
		}
		res.MatchedCount++

		// 未信任的项目钩子绝不执行，仅记录 untrusted。
		if cand.Scope == ScopeProject && cand.Trust != TrustApproved {
			res.Records = append(res.Records, e.appendSimpleRecord(eventTS, cand, in, RunStatusUntrusted, -1, "untrusted project hook blocked", "", false))
			continue
		}

		// 异步模式：不阻塞当前拦截返回，完成后复核会话代际再入队。
		if cand.Definition.IsAsync() {
			if e.launchAsync(eventTS, curGen, cand, in, stdinBytes) {
				res.Records = append(res.Records, e.appendSimpleRecord(eventTS, cand, in, RunStatusAsync, 0, "dispatched in background", "", true))
			}
			continue
		}

		execRes := e.executor.Execute(eventCtx, ExecRequest{
			Hook:      cand.Definition,
			Event:     in.Event,
			SessionID: in.SessionID,
			WorkDir:   in.WorkspaceDir,
			Stdin:     stdinBytes,
			Timeout:   cand.Definition.EffectiveTimeout(),
		})
		blockedNow, wantsStopContinue, stopWhy, inputUpdated := e.applyExecResult(eventTS, &res, cand, in, execRes)
		if inputUpdated && in.Event == EventPreToolUse && !in.InputTruncated && len(res.UpdatedInput) > 0 {
			nextInput := make(map[string]any, len(in.ToolInput)+len(res.UpdatedInput))
			maps.Copy(nextInput, in.ToolInput)
			maps.Copy(nextInput, res.UpdatedInput)
			in.ToolInput = nextInput
			if reEncoded, rerr := EncodeStdinPayload(in, curStopCount); rerr == nil {
				stdinBytes = reEncoded
			}
		}
		if wantsStopContinue {
			stopRequested = true
			if stopWhy != "" {
				stopReason = stopWhy
			}
		}
		if blockedNow && (in.Event == EventPreToolUse || in.Event == EventUserPromptSubmit || in.Event == EventPermissionRequest) {
			break
		}
	}

	if in.Event == EventStop && stopRequested {
		e.applyStopContinuation(&res, in, stopReason)
	}
	return res, nil
}

func (e *Engine) applyExecResult(
	eventTS int64,
	res *DispatchResult,
	cand ResolvedHook,
	in DispatchInput,
	execRes ExecResult,
) (blockedNow bool, wantsStopContinue bool, stopWhy string, inputUpdated bool) {
	rec := RunRecord{
		Timestamp:   eventTS,
		SessionID:   in.SessionID,
		TurnID:      in.TurnID,
		CallID:      in.CallID,
		Event:       in.Event,
		Scope:       cand.Scope,
		HookName:    hookDisplayName(cand.Definition),
		Matcher:     cand.Matcher,
		Fingerprint: cand.Fingerprint,
		Command:     RedactedCommandDisplay(cand.Definition),
		ExitCode:    execRes.ExitCode,
		DurationMs:  execRes.Duration.Milliseconds(),
	}

	if execRes.TimedOut {
		rec.Status = RunStatusTimeout
		if execRes.Err != nil {
			rec.Error = execRes.Err.Error()
		}
		res.Records = append(res.Records, e.appendRecord(rec))
		return false, false, "", false
	}

	if execRes.ExitCode == 2 {
		reason := firstNonEmpty(strings.TrimSpace(string(execRes.Stderr)), strings.TrimSpace(string(execRes.Stdout)), "blocked by hook (exit code 2)")
		reason = RedactText(reason)
		rec.Status = RunStatusBlocked
		rec.Summary = reason
		res.Records = append(res.Records, e.appendRecord(rec))

		if IsNotificationOnlyEvent(in.Event) {
			return false, false, "", false
		}
		if in.Event == EventStop {
			return false, true, reason, false
		}
		res.Blocked = true
		if res.BlockReason == "" {
			res.BlockReason = reason
		}
		if in.Event == EventPreToolUse || in.Event == EventPermissionRequest {
			res.PermissionDecision = DecisionDeny
			if res.PermissionReason == "" {
				res.PermissionReason = reason
			}
		}
		return true, false, "", false
	}

	if execRes.ExitCode != 0 || execRes.Err != nil {
		rec.Status = RunStatusFailed
		errText := strings.TrimSpace(string(execRes.Stderr))
		if errText == "" && execRes.Err != nil {
			errText = execRes.Err.Error()
		}
		rec.Error = errText
		res.Records = append(res.Records, e.appendRecord(rec))
		return false, false, "", false
	}

	rec.Status = RunStatusOK
	if IsNotificationOnlyEvent(in.Event) {
		res.Records = append(res.Records, e.appendRecord(rec))
		return false, false, "", false
	}

	parsed, hasJSON, perr := ParseStdoutJSON(execRes.Stdout)
	if perr != nil {
		rec.Summary = "non-json stdout ignored"
		res.Records = append(res.Records, e.appendRecord(rec))
		return false, false, "", false
	}
	if !hasJSON {
		res.Records = append(res.Records, e.appendRecord(rec))
		return false, false, "", false
	}

	if parsed.SystemMessage != "" && res.SystemMessage == "" {
		res.SystemMessage = parsed.SystemMessage
	}
	if strings.TrimSpace(parsed.AdditionalContext) != "" {
		res.AdditionalContexts = append(res.AdditionalContexts, strings.TrimSpace(parsed.AdditionalContext))
	}

	blockedNow, wantsStopContinue, stopWhy, inputUpdated = applyEventDecision(res, &rec, in.Event, in.InputTruncated, parsed)
	res.Records = append(res.Records, e.appendRecord(rec))
	return blockedNow, wantsStopContinue, stopWhy, inputUpdated
}

func applyEventDecision(res *DispatchResult, rec *RunRecord, ev Event, inputTruncated bool, parsed ParsedOutput) (blockedNow bool, wantsStopContinue bool, stopWhy string, inputUpdated bool) {
	switch ev {
	case EventUserPromptSubmit:
		if parsed.Decision == "block" || (parsed.ContinueSet && !parsed.Continue) {
			reason := firstNonEmpty(parsed.Reason, parsed.StopReason, "blocked by UserPromptSubmit hook")
			rec.Status = RunStatusBlocked
			rec.Summary = reason
			res.Blocked = true
			res.BlockReason = reason
			return true, false, "", false
		}
	case EventPreToolUse:
		dec := parsed.PermissionDecision
		if parsed.ContinueSet && !parsed.Continue {
			dec = DecisionDeny
		}
		if !inputTruncated && len(parsed.UpdatedInput) > 0 {
			if res.UpdatedInput == nil {
				res.UpdatedInput = map[string]any{}
			}
			maps.Copy(res.UpdatedInput, parsed.UpdatedInput)
			inputUpdated = true
			// 后序钩子改写参数但自身未给出明确裁决时，立即废止前序钩子针对旧参数的 allow 预批准（ask/deny 保持单调收紧）。
			if res.PermissionDecision == DecisionAllow && dec == DecisionNone {
				res.PermissionDecision = DecisionNone
				res.PermissionReason = ""
			}
		}
		if dec != DecisionNone {
			res.PermissionDecision = stricterPermission(res.PermissionDecision, dec)
			if reason := firstNonEmpty(parsed.PermissionDecisionReason, parsed.Reason, parsed.StopReason); reason != "" {
				res.PermissionReason = reason
			}
			if res.PermissionDecision == DecisionDeny {
				rec.Status = RunStatusBlocked
				rec.Summary = firstNonEmpty(res.PermissionReason, "denied by PreToolUse hook")
				res.Blocked = true
				res.BlockReason = rec.Summary
				return true, false, "", inputUpdated
			}
		}
	case EventPermissionRequest:
		dec := parsed.PermissionDecision
		if parsed.ContinueSet && !parsed.Continue {
			dec = DecisionDeny
		}
		if dec == DecisionAllow || dec == DecisionDeny || dec == DecisionAsk {
			res.PermissionDecision = stricterPermission(res.PermissionDecision, dec)
			if reason := firstNonEmpty(parsed.PermissionDecisionReason, parsed.Reason, parsed.StopReason); reason != "" {
				res.PermissionReason = reason
			}
			if res.PermissionDecision == DecisionDeny {
				rec.Status = RunStatusBlocked
				rec.Summary = firstNonEmpty(res.PermissionReason, "denied by PermissionRequest hook")
				res.Blocked = true
				res.BlockReason = rec.Summary
				return true, false, "", false
			}
		}
	case EventStop:
		if parsed.Decision == "block" {
			why := firstNonEmpty(parsed.Reason, parsed.StopReason, "hook requested continuation")
			rec.Status = RunStatusBlocked
			rec.Summary = why
			return false, true, why, false
		}
	case EventPostToolUse, EventPostToolUseFailure:
		if parsed.Decision == "block" {
			reason := firstNonEmpty(parsed.Reason, parsed.StopReason, "blocked by post-tool hook")
			rec.Status = RunStatusBlocked
			rec.Summary = reason
			res.Blocked = true
			res.BlockReason = reason
		}
	}
	return false, false, "", inputUpdated
}

func (e *Engine) applyStopContinuation(res *DispatchResult, in DispatchInput, reason string) {
	key := stopTurnKey(in.SessionID, in.TurnID)
	e.stateMu.Lock()
	cur := e.stopCounts[key]
	if cur < e.maxStop {
		cur++
		e.stopCounts[key] = cur
		e.stateMu.Unlock()
		res.Blocked = true
		res.BlockReason = reason
		res.ShouldContinue = true
		res.ContinuationCount = cur
		return
	}
	e.stateMu.Unlock()

	res.Blocked = false
	res.ShouldContinue = false
	res.StopLimitReached = true
	res.ContinuationCount = cur
}

func (e *Engine) collectEventHooks(ev Event, workspaceDir string) ([]ResolvedHook, []string) {
	if e.store == nil {
		return nil, nil
	}
	var out []ResolvedHook
	var errs []string
	userSet, err := e.store.LoadUserHooks()
	if err != nil {
		errs = append(errs, err.Error())
	} else {
		for gIdx, g := range userSet.Events[ev] {
			for hIdx, h := range g.Hooks {
				out = append(out, ResolvedHook{
					Scope:       ScopeUser,
					Event:       ev,
					GroupIndex:  gIdx,
					HookIndex:   hIdx,
					Matcher:     g.Matcher,
					Fingerprint: Fingerprint(ev, g.Matcher, h),
					Trust:       TrustApproved,
					Definition:  h,
				})
			}
		}
	}
	if strings.TrimSpace(workspaceDir) != "" {
		// 单次快照同时完成读取、指纹计算与信任核验，彻底杜绝并发改写 config.json 导致校验与执行错位。
		insp, _ := e.store.InspectWorkspace(workspaceDir)
		if insp.LoadError != "" {
			errs = append(errs, insp.LoadError)
		}
		for _, list := range [][]ResolvedHook{insp.Trusted, insp.Pending, insp.Rejected} {
			for _, item := range list {
				if item.Event == ev {
					out = append(out, item)
				}
			}
		}
	}
	return out, errs
}

func (e *Engine) appendRecord(rec RunRecord) RunRecord {
	saved := e.records.Append(rec)
	if e.onSessionRecordAdded != nil && strings.TrimSpace(saved.SessionID) != "" {
		e.onSessionRecordAdded(saved.SessionID)
	}
	return saved
}

func (e *Engine) appendSimpleRecord(eventTS int64, cand ResolvedHook, in DispatchInput, status RunStatus, exitCode int, summary, errMsg string, async bool) RunRecord {
	return e.appendRecord(RunRecord{
		Timestamp:   eventTS,
		SessionID:   in.SessionID,
		TurnID:      in.TurnID,
		CallID:      in.CallID,
		Event:       in.Event,
		Scope:       cand.Scope,
		HookName:    hookDisplayName(cand.Definition),
		Matcher:     cand.Matcher,
		Fingerprint: cand.Fingerprint,
		Command:     RedactedCommandDisplay(cand.Definition),
		Status:      status,
		ExitCode:    exitCode,
		Summary:     summary,
		Error:       errMsg,
		Async:       async,
	})
}

func (e *Engine) launchAsync(eventTS int64, expectedGen uint64, cand ResolvedHook, in DispatchInput, stdinBytes []byte) bool {
	e.bgMu.Lock()
	if e.closed {
		e.bgMu.Unlock()
		return false
	}
	e.bgWG.Add(1)
	e.bgMu.Unlock()

	go func() {
		defer e.bgWG.Done()
		execRes := e.executor.Execute(e.bgCtx, ExecRequest{
			Hook:      cand.Definition,
			Event:     in.Event,
			SessionID: in.SessionID,
			WorkDir:   in.WorkspaceDir,
			Stdin:     stdinBytes,
			Timeout:   cand.Definition.EffectiveTimeout(),
		})
		// 异步完成入队前复核所属会话未被删除或截断，避免已撤回回合的迟到结果污染新状态。
		e.stateMu.Lock()
		stillValid := e.sessionGen[in.SessionID] == expectedGen
		e.stateMu.Unlock()
		if !stillValid {
			return
		}
		rec := RunRecord{
			Timestamp:   eventTS,
			SessionID:   in.SessionID,
			TurnID:      in.TurnID,
			CallID:      in.CallID,
			Event:       in.Event,
			Scope:       cand.Scope,
			HookName:    hookDisplayName(cand.Definition),
			Matcher:     cand.Matcher,
			Fingerprint: cand.Fingerprint,
			Command:     RedactedCommandDisplay(cand.Definition),
			ExitCode:    execRes.ExitCode,
			DurationMs:  execRes.Duration.Milliseconds(),
			Async:       true,
		}
		switch {
		case execRes.TimedOut:
			rec.Status = RunStatusTimeout
			if execRes.Err != nil {
				rec.Error = execRes.Err.Error()
			}
		case execRes.ExitCode != 0 || execRes.Err != nil:
			rec.Status = RunStatusFailed
			if msg := strings.TrimSpace(string(execRes.Stderr)); msg != "" {
				rec.Error = msg
			} else if execRes.Err != nil {
				rec.Error = execRes.Err.Error()
			}
		default:
			rec.Status = RunStatusOK
		}
		e.appendRecord(rec)
	}()
	return true
}

func stopTurnKey(sessionID, turnID string) string {
	return sessionID + "\x00" + turnID
}

func hookDisplayName(h HookDefinition) string {
	if strings.TrimSpace(h.Name) != "" {
		return strings.TrimSpace(h.Name)
	}
	if strings.TrimSpace(h.ID) != "" {
		return strings.TrimSpace(h.ID)
	}
	return RedactedCommandDisplay(h)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
