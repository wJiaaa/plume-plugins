// service.go 装配 com.plumeai.hooks 的 pluginsdk.Server、4 大同步拦截器、6 大生命周期事件、2 大宿主定向回调、
// OnShutdown 本地子进程回收、OnUIMount/Unmount 与会话级 composer_above / reply_action 槽位发布。
package hooks

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	slotIDSettings      = "hooks-settings"
	slotIDPendingBanner = "hooks-pending-banner"
	slotIDReplyAction   = "hooks-runs-action"
	slotIDPendingModal  = "hooks-pending-modal"
	slotIDRunsModal     = "hooks-runs-modal"

	actionReviewPending = "review-pending"
	uiEventHooksUpdated = "hooks.updated"
	uiEventRunsUpdated  = "hooks.runsUpdated"

	focusWorkspaceTTL = 30 * time.Second
)

// ServiceOptions 配置 com.plumeai.hooks 插件服务的数据目录、身份标识与可选测试执行器。
type ServiceOptions struct {
	Identity pluginapi.Identity
	DataDir  string
	Executor CommandExecutor
	Clock    func() time.Time
}

type mountedTSXSurface struct {
	surfaceID string
	slotID    string
	mountSeq  uint64
}

type workspaceStatCache struct {
	exists       bool
	modTimeNano  int64
	size         int64
	pendingCount int
}

// Service 承载钩子引擎、配置/信任存储与 pluginsdk.Server 的完整生命周期桥接。
type Service struct {
	srv    *pluginsdk.Server
	store  *Store
	engine *Engine
	clock  func() time.Time

	rev atomic.Uint64

	mu               sync.Mutex
	host             *pluginsdk.Host
	closed           bool
	sessionCWD       map[string]string
	mountedSurfaces  map[string]mountedTSXSurface
	wsStat           map[string]workspaceStatCache
	focusWorkspace   string
	focusWorkspaceAt time.Time
	lastModalSession map[string]string
}

// NewService 构造并注册 com.plumeai.hooks 的全部拦截器、事件与 UI 槽位处理器。
func NewService(opts ServiceOptions) (*Service, error) {
	id := opts.Identity
	if strings.TrimSpace(id.ID) == "" {
		id.ID = PluginID
	}
	if strings.TrimSpace(id.Version) == "" {
		id.Version = DefaultVersion
	}
	if id.API == (pluginapi.VersionRange{}) {
		id.API = pluginapi.V2_13Range
	}

	store := NewStore(opts.DataDir)
	srv := pluginsdk.New(id)
	if err := srv.WithToolConcurrency(PluginConcurrency); err != nil {
		return nil, err
	}

	clk := opts.Clock
	if clk == nil {
		clk = time.Now
	}
	svc := &Service{
		srv:              srv,
		store:            store,
		clock:            clk,
		sessionCWD:       map[string]string{},
		mountedSurfaces:  map[string]mountedTSXSurface{},
		wsStat:           map[string]workspaceStatCache{},
		lastModalSession: map[string]string{},
	}
	svc.engine = NewEngine(EngineConfig{
		Store:                store,
		Executor:             opts.Executor,
		MaxRecordsPerSession: MaxRunRecordsPerSession,
		MaxGlobalRecords:     MaxGlobalRunRecords,
		MaxStopContinuations: MaxStopContinuations,
		QuitTimeout:          SessionEndQuitTimeout,
		Clock:                opts.Clock,
		OnSessionRecordAdded: svc.onSessionRecordAdded,
	})
	if err := svc.registerHandlers(); err != nil {
		return nil, err
	}
	return svc, nil
}

// Server 返回底层 pluginsdk.Server 供 main.go 或 plugintest 驱动。
func (s *Service) Server() *pluginsdk.Server { return s.srv }

// Engine 返回底层钩子调度引擎（供单测核验）。
func (s *Service) Engine() *Engine { return s.engine }

// Store 返回底层配置与信任存储（供单测核验）。
func (s *Service) Store() *Store { return s.store }

// Close 幂等取消并清理全部在途子进程与异步任务。
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_ = s.engine.Close(ctx)
}

func (s *Service) registerHandlers() error {
	if err := s.srv.OnStarted(func(ctx context.Context, host *pluginsdk.Host) {
		s.mu.Lock()
		s.host = host
		s.mu.Unlock()
		s.refreshActiveSessionSlots(ctx, host)
	}); err != nil {
		return err
	}
	// OnShutdown 仅负责本地子进程与资源清理，严禁在回调内调用任何 Host 出站 RPC。
	if err := s.srv.OnShutdown(func(ctx context.Context) {
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		_ = s.engine.Close(ctx)
	}); err != nil {
		return err
	}
	if err := s.srv.OnLocaleChanged(func(ctx context.Context, _ string, host *pluginsdk.Host) error {
		s.refreshAllKnownSessionSlots(ctx, host)
		return nil
	}); err != nil {
		return err
	}
	if err := s.srv.OnUIMount(s.handleUIMount); err != nil {
		return err
	}
	if err := s.srv.OnUIUnmount(s.handleUIUnmount); err != nil {
		return err
	}
	if err := s.srv.OnUIAction(s.handleUIAction); err != nil {
		return err
	}
	if err := s.srv.OnUIRPC(s.handleUIRPC); err != nil {
		return err
	}

	// 4 个同步拦截器（不包含 model.context，杜绝全量历史撞 256 KiB 墙与每步 IPC 开销）。
	if err := s.srv.OnIntercept(pluginapi.InterceptPromptSubmit, pluginapi.PhaseBefore, s.handlePromptSubmit); err != nil {
		return err
	}
	if err := s.srv.OnIntercept(pluginapi.InterceptToolExecute, pluginapi.PhaseBefore, s.handleToolBefore); err != nil {
		return err
	}
	if err := s.srv.OnIntercept(pluginapi.InterceptToolExecute, pluginapi.PhaseAfter, s.handleToolAfter); err != nil {
		return err
	}
	if err := s.srv.OnIntercept(pluginapi.InterceptToolApprove, pluginapi.PhasePrompt, s.handleToolApprovePrompt); err != nil {
		return err
	}
	if err := s.srv.OnIntercept(pluginapi.InterceptStepEnd, pluginapi.PhaseAfter, s.handleStepEnd); err != nil {
		return err
	}

	// 6 个会话级生命周期事件处理器（纯 notify）。
	events := map[pluginapi.EventHook]pluginsdk.HookHandler{
		pluginapi.EventSessionOpened:           s.handleSessionOpened,
		pluginapi.EventSessionWorkspaceChanged: s.handleSessionWorkspaceChanged,
		pluginapi.EventSessionArchived:         s.handleSessionArchived,
		pluginapi.EventSessionDeleted:          s.handleSessionDeleted,
		pluginapi.EventSessionTruncated:        s.handleSessionTruncated,
		pluginapi.EventTurnFinished:            s.handleTurnFinished,
	}
	for ev, fn := range events {
		if err := s.srv.OnHook(string(ev), fn); err != nil {
			return err
		}
	}

	// 2 个宿主定向回调处理器（host.callback，纯 request）。
	if err := s.srv.OnTurnRecovered(s.handleTurnRecovered); err != nil {
		return err
	}
	if err := s.srv.OnAppQuitting(s.handleAppQuitting); err != nil {
		return err
	}
	return nil
}

func (s *Service) handlePromptSubmit(ctx context.Context, req pluginapi.HookInterceptRequest, host *pluginsdk.Host) (pluginapi.HookInterceptResponse, error) {
	s.captureHost(host)
	var in struct {
		SessionID      string `json:"sessionId"`
		TurnID         string `json:"turnId"`
		CWD            string `json:"cwd"`
		PermissionMode string `json:"permissionMode"`
		Text           string `json:"text"`
		Continue       bool   `json:"continue"`
	}
	_ = json.Unmarshal(req.Payload, &in)
	sid := firstNonEmpty(in.SessionID, req.SessionID)
	cwd := strings.TrimSpace(in.CWD)
	if sid != "" && cwd != "" {
		s.rememberSessionCWD(sid, cwd)
		s.maybeRefreshPendingBanner(ctx, host, sid, cwd)
	}

	var contexts []string
	totalMatched := 0

	// Continue 续跑场景：若尚未启动仅补跑一次 SessionStart("resume")，不跑 UserPromptSubmit。
	if in.Continue {
		if sid != "" && !s.engine.IsSessionStarted(sid) {
			res, err := s.engine.Dispatch(ctx, DispatchInput{
				Event:          EventSessionStart,
				SessionID:      sid,
				TurnID:         in.TurnID,
				WorkspaceDir:   cwd,
				PermissionMode: in.PermissionMode,
				Source:         SessionStartResume,
			})
			if err == nil {
				totalMatched += res.MatchedCount
				contexts = append(contexts, res.AdditionalContexts...)
			}
		}
		return buildPromptSubmitResponse(totalMatched, false, "", contexts)
	}

	// 正常发送：首次见该 sessionID 先运行 SessionStart("startup")（一经执行成功即保留首启标记，后续阻断不回滚）。
	if sid != "" && !s.engine.IsSessionStarted(sid) {
		startRes, err := s.engine.Dispatch(ctx, DispatchInput{
			Event:          EventSessionStart,
			SessionID:      sid,
			TurnID:         in.TurnID,
			WorkspaceDir:   cwd,
			PermissionMode: in.PermissionMode,
			Source:         SessionStartStartup,
		})
		if err == nil {
			totalMatched += startRes.MatchedCount
			contexts = append(contexts, startRes.AdditionalContexts...)
		}
	}

	promptRes, err := s.engine.Dispatch(ctx, DispatchInput{
		Event:          EventUserPromptSubmit,
		SessionID:      sid,
		TurnID:         in.TurnID,
		WorkspaceDir:   cwd,
		PermissionMode: in.PermissionMode,
		Prompt:         in.Text,
	})
	if err != nil {
		return pluginapi.HookInterceptResponse{}, nil
	}
	totalMatched += promptRes.MatchedCount
	contexts = append(contexts, promptRes.AdditionalContexts...)
	return buildPromptSubmitResponse(totalMatched, promptRes.Blocked, promptRes.BlockReason, contexts)
}

func buildPromptSubmitResponse(matched int, blocked bool, blockReason string, contexts []string) (pluginapi.HookInterceptResponse, error) {
	if blocked {
		return pluginapi.HookInterceptResponse{
			Action: "block",
			Block:  true,
			Reason: blockReason,
		}, nil
	}
	joined := strings.TrimSpace(strings.Join(contexts, "\n\n"))
	if joined != "" {
		patch, _ := json.Marshal(map[string]any{"appendContext": joined})
		return pluginapi.HookInterceptResponse{
			Action: "pass",
			Patch:  patch,
		}, nil
	}
	if matched > 0 {
		return pluginapi.HookInterceptResponse{Action: "pass"}, nil
	}
	return pluginapi.HookInterceptResponse{}, nil
}

func (s *Service) handleToolBefore(ctx context.Context, req pluginapi.HookInterceptRequest, host *pluginsdk.Host) (pluginapi.HookInterceptResponse, error) {
	s.captureHost(host)
	var in struct {
		SessionID      string          `json:"sessionId"`
		TurnID         string          `json:"turnId"`
		CallID         string          `json:"callId"`
		Tool           string          `json:"tool"`
		Input          json.RawMessage `json:"input"`
		InputTruncated bool            `json:"inputTruncated"`
		CWD            string          `json:"cwd"`
		PermissionMode string          `json:"permissionMode"`
	}
	_ = json.Unmarshal(req.Payload, &in)
	sid := firstNonEmpty(in.SessionID, req.SessionID)
	cwd := strings.TrimSpace(in.CWD)
	if sid != "" && cwd != "" {
		s.rememberSessionCWD(sid, cwd)
		s.maybeRefreshPendingBanner(ctx, host, sid, cwd)
	}

	var inputMap map[string]any
	if len(in.Input) > 0 {
		_ = json.Unmarshal(in.Input, &inputMap)
	}

	res, err := s.engine.Dispatch(ctx, DispatchInput{
		Event:          EventPreToolUse,
		SessionID:      sid,
		TurnID:         in.TurnID,
		CallID:         in.CallID,
		WorkspaceDir:   cwd,
		PermissionMode: in.PermissionMode,
		ToolName:       in.Tool,
		ToolInput:      inputMap,
		InputTruncated: in.InputTruncated,
	})
	if err != nil {
		return pluginapi.HookInterceptResponse{}, nil
	}

	if res.Blocked || res.PermissionDecision == DecisionDeny {
		return pluginapi.HookInterceptResponse{
			Action: "deny",
			Block:  true,
			Reason: firstNonEmpty(res.BlockReason, res.PermissionReason, "blocked by PreToolUse hook"),
		}, nil
	}

	var patchRaw json.RawMessage
	if !in.InputTruncated && len(res.UpdatedInput) > 0 {
		if merged, merr := MergeUpdatedInput(in.Input, res.UpdatedInput); merr == nil && len(merged) > 0 {
			patchObj := map[string]any{"input": json.RawMessage(merged)}
			patchRaw, _ = json.Marshal(patchObj)
		}
	}

	switch res.PermissionDecision {
	case DecisionAsk:
		return pluginapi.HookInterceptResponse{
			Action: "ask",
			Reason: res.PermissionReason,
			Patch:  patchRaw,
		}, nil
	case DecisionAllow:
		return pluginapi.HookInterceptResponse{
			Action: "allow",
			Reason: res.PermissionReason,
			Patch:  patchRaw,
		}, nil
	}
	if len(patchRaw) > 0 {
		return pluginapi.HookInterceptResponse{
			Action: "pass",
			Patch:  patchRaw,
		}, nil
	}
	if res.MatchedCount > 0 {
		return pluginapi.HookInterceptResponse{Action: "pass"}, nil
	}
	return pluginapi.HookInterceptResponse{}, nil
}

func (s *Service) handleToolAfter(ctx context.Context, req pluginapi.HookInterceptRequest, host *pluginsdk.Host) (pluginapi.HookInterceptResponse, error) {
	s.captureHost(host)
	var in struct {
		SessionID      string          `json:"sessionId"`
		TurnID         string          `json:"turnId"`
		CallID         string          `json:"callId"`
		Tool           string          `json:"tool"`
		Input          json.RawMessage `json:"input"`
		CWD            string          `json:"cwd"`
		PermissionMode string          `json:"permissionMode"`
		Output         struct {
			Content string `json:"content"`
			IsError bool   `json:"isError"`
			Status  string `json:"status"`
			Summary string `json:"summary"`
		} `json:"output"`
	}
	_ = json.Unmarshal(req.Payload, &in)
	sid := firstNonEmpty(in.SessionID, req.SessionID)
	cwd := strings.TrimSpace(in.CWD)
	if sid != "" && cwd != "" {
		s.rememberSessionCWD(sid, cwd)
	}

	ev := EventPostToolUse
	var toolResp, toolErr string
	if in.Output.IsError {
		ev = EventPostToolUseFailure
		toolErr = firstNonEmpty(in.Output.Content, in.Output.Summary)
	} else {
		toolResp = in.Output.Content
	}
	var inputMap map[string]any
	if len(in.Input) > 0 {
		_ = json.Unmarshal(in.Input, &inputMap)
	}

	res, err := s.engine.Dispatch(ctx, DispatchInput{
		Event:          ev,
		SessionID:      sid,
		TurnID:         in.TurnID,
		CallID:         in.CallID,
		WorkspaceDir:   cwd,
		PermissionMode: in.PermissionMode,
		ToolName:       in.Tool,
		ToolInput:      inputMap,
		ToolResponse:   toolResp,
		ToolError:      toolErr,
	})
	if err != nil {
		return pluginapi.HookInterceptResponse{}, nil
	}

	appendParts := append([]string(nil), res.AdditionalContexts...)
	if res.Blocked && strings.TrimSpace(res.BlockReason) != "" {
		appendParts = append(appendParts, res.BlockReason)
	}
	if joined := strings.TrimSpace(strings.Join(appendParts, "\n\n")); joined != "" {
		patch, _ := json.Marshal(map[string]any{"appendContent": joined})
		return pluginapi.HookInterceptResponse{Action: "pass", Patch: patch}, nil
	}
	if res.MatchedCount > 0 {
		return pluginapi.HookInterceptResponse{Action: "pass"}, nil
	}
	return pluginapi.HookInterceptResponse{}, nil
}

func (s *Service) handleToolApprovePrompt(ctx context.Context, req pluginapi.HookInterceptRequest, host *pluginsdk.Host) (pluginapi.HookInterceptResponse, error) {
	s.captureHost(host)
	var in struct {
		SessionID      string `json:"sessionId"`
		CallID         string `json:"callId"`
		CWD            string `json:"cwd"`
		PermissionMode string `json:"permissionMode"`
		Protected      bool   `json:"protected"`
		Request        struct {
			ToolName  string          `json:"toolName"`
			Subject   string          `json:"subject"`
			Reason    string          `json:"reason"`
			ToolInput json.RawMessage `json:"toolInput"`
		} `json:"request"`
	}
	_ = json.Unmarshal(req.Payload, &in)
	sid := firstNonEmpty(in.SessionID, req.SessionID)
	cwd := strings.TrimSpace(in.CWD)
	if sid != "" && cwd != "" {
		s.rememberSessionCWD(sid, cwd)
	}
	var inputMap map[string]any
	if len(in.Request.ToolInput) > 0 {
		_ = json.Unmarshal(in.Request.ToolInput, &inputMap)
	}

	res, err := s.engine.Dispatch(ctx, DispatchInput{
		Event:           EventPermissionRequest,
		SessionID:       sid,
		CallID:          in.CallID,
		WorkspaceDir:    cwd,
		PermissionMode:  in.PermissionMode,
		ToolName:        in.Request.ToolName,
		ToolInput:       inputMap,
		ApprovalSubject: in.Request.Subject,
		ApprovalReason:  in.Request.Reason,
		Protected:       in.Protected,
	})
	if err != nil {
		return pluginapi.HookInterceptResponse{}, nil
	}

	switch res.PermissionDecision {
	case DecisionDeny:
		return pluginapi.HookInterceptResponse{
			Action: "deny",
			Block:  true,
			Reason: firstNonEmpty(res.PermissionReason, res.BlockReason, "denied by PermissionRequest hook"),
		}, nil
	case DecisionAllow:
		return pluginapi.HookInterceptResponse{
			Action: "allow",
			Reason: res.PermissionReason,
		}, nil
	case DecisionAsk:
		return pluginapi.HookInterceptResponse{
			Action: "ask",
			Reason: res.PermissionReason,
		}, nil
	}
	// 无匹配钩子或未返回明确权限决策时绝不返回 allow，交回宿主人工审批。
	if res.MatchedCount > 0 {
		return pluginapi.HookInterceptResponse{Action: "pass"}, nil
	}
	return pluginapi.HookInterceptResponse{}, nil
}

func (s *Service) handleStepEnd(ctx context.Context, req pluginapi.HookInterceptRequest, host *pluginsdk.Host) (pluginapi.HookInterceptResponse, error) {
	s.captureHost(host)
	var in struct {
		SessionID      string `json:"sessionId"`
		TurnID         string `json:"turnId"`
		CWD            string `json:"cwd"`
		PermissionMode string `json:"permissionMode"`
		ContinueCount  int    `json:"continueCount"`
		MaxContinues   int    `json:"maxContinues"`
		NaturalFinish  bool   `json:"naturalFinish"`
	}
	_ = json.Unmarshal(req.Payload, &in)
	if !in.NaturalFinish || (in.MaxContinues > 0 && in.ContinueCount >= in.MaxContinues) {
		return pluginapi.HookInterceptResponse{}, nil
	}
	sid := firstNonEmpty(in.SessionID, req.SessionID)
	cwd := strings.TrimSpace(in.CWD)
	res, err := s.engine.Dispatch(ctx, DispatchInput{
		Event:          EventStop,
		SessionID:      sid,
		TurnID:         in.TurnID,
		WorkspaceDir:   cwd,
		PermissionMode: in.PermissionMode,
	})
	if err != nil {
		return pluginapi.HookInterceptResponse{}, nil
	}
	if res.ShouldContinue {
		parts := []string{}
		if strings.TrimSpace(res.BlockReason) != "" {
			parts = append(parts, strings.TrimSpace(res.BlockReason))
		}
		parts = append(parts, res.AdditionalContexts...)
		guidance := strings.TrimSpace(strings.Join(parts, "\n\n"))
		patch, _ := json.Marshal(map[string]any{"guidance": guidance})
		return pluginapi.HookInterceptResponse{
			Action: "continue",
			Reason: res.BlockReason,
			Patch:  patch,
		}, nil
	}
	if res.MatchedCount > 0 {
		return pluginapi.HookInterceptResponse{Action: "pass"}, nil
	}
	return pluginapi.HookInterceptResponse{}, nil
}

func (s *Service) handleSessionOpened(ctx context.Context, ev pluginapi.HookEvent) error {
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return nil
	}
	cwd := extractSessionPathCWD(ev)
	if cwd == "" {
		if host := s.currentHost(); host != nil {
			if sum, err := host.Sessions().Get(ctx, sid); err == nil {
				cwd = strings.TrimSpace(sum.CWD)
			}
		}
	}
	if cwd != "" {
		s.rememberSessionCWD(sid, cwd)
	}
	if host := s.currentHost(); host != nil {
		s.publishPendingBanner(ctx, host, sid, cwd)
		s.publishReplyAction(ctx, host, sid)
	}
	return nil
}

func (s *Service) handleSessionWorkspaceChanged(ctx context.Context, ev pluginapi.HookEvent) error {
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return nil
	}
	p, err := pluginapi.DecodeSessionWorkspaceChangedPayload(ev)
	if err != nil {
		return nil
	}
	prevCWD := strings.TrimSpace(p.PreviousCWD)
	newCWD := strings.TrimSpace(p.CWD)
	if prevCWD != "" {
		_, _ = s.engine.Dispatch(ctx, DispatchInput{
			Event:        EventSessionEnd,
			SessionID:    sid,
			WorkspaceDir: prevCWD,
			Reason:       SessionEndMoved,
		})
	}
	s.engine.ResetSessionStarted(sid)
	s.rememberSessionCWD(sid, newCWD)
	if host := s.currentHost(); host != nil {
		s.publishPendingBanner(ctx, host, sid, newCWD)
	}
	s.notifyTSXSurfaces(uiEventHooksUpdated, map[string]any{"sessionId": sid, "workspaceDir": newCWD})
	return nil
}

func (s *Service) handleSessionArchived(ctx context.Context, ev pluginapi.HookEvent) error {
	p, err := pluginapi.DecodeSessionArchivedPayload(ev)
	if err != nil || !p.Archived {
		// 仅真正归档（archived=true）触发 SessionEndArchived 与状态清理；取消归档（archived=false）严禁误清会话状态。
		return nil
	}
	return s.finalizeEndedSession(ctx, ev.SessionID, strings.TrimSpace(p.CWD), SessionEndArchived)
}

func (s *Service) handleSessionDeleted(ctx context.Context, ev pluginapi.HookEvent) error {
	return s.finalizeEndedSession(ctx, ev.SessionID, extractSessionPathCWD(ev), SessionEndDeleted)
}

func (s *Service) finalizeEndedSession(ctx context.Context, sessionID, payloadCWD, reason string) error {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	cwd := firstNonEmpty(strings.TrimSpace(payloadCWD), s.lookupSessionCWD(sid))
	_, _ = s.engine.Dispatch(ctx, DispatchInput{
		Event:        EventSessionEnd,
		SessionID:    sid,
		WorkspaceDir: cwd,
		Reason:       reason,
	})
	s.engine.ClearSession(sid)
	s.forgetSessionCWD(sid)
	if host := s.currentHost(); host != nil {
		s.publishPendingBanner(ctx, host, sid, "")
		s.publishReplyAction(ctx, host, sid)
	}
	s.notifyTSXSurfaces(uiEventRunsUpdated, map[string]any{"sessionId": sid})
	return nil
}

func (s *Service) handleSessionTruncated(ctx context.Context, ev pluginapi.HookEvent) error {
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return nil
	}
	p, err := pluginapi.DecodeSessionTruncatedPayload(ev)
	if err != nil {
		return nil
	}
	s.engine.TruncateSession(sid, p.CutoffMs)
	if host := s.currentHost(); host != nil {
		s.publishReplyAction(ctx, host, sid)
	}
	s.notifyTSXSurfaces(uiEventRunsUpdated, map[string]any{"sessionId": sid})
	return nil
}

func (s *Service) handleTurnFinished(ctx context.Context, ev pluginapi.HookEvent) error {
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" || len(ev.Payload) == 0 {
		return nil
	}
	p, err := pluginapi.DecodeTurnFinishedPayload(ev)
	if err != nil {
		return nil
	}
	reason := mapStopFailureReason(p.StopReason)
	if reason == "" {
		return nil
	}
	if !s.engine.ClaimStopFailure(sid, ev.TurnID) {
		return nil
	}
	_, _ = s.engine.Dispatch(ctx, DispatchInput{
		Event:        EventStopFailure,
		SessionID:    sid,
		TurnID:       ev.TurnID,
		WorkspaceDir: s.lookupSessionCWD(sid),
		Reason:       reason,
	})
	return nil
}

func (s *Service) handleTurnRecovered(
	ctx context.Context,
	req pluginapi.HostCallbackRequest,
	p pluginapi.TurnRecoveredPayload,
	host *pluginsdk.Host,
) error {
	s.captureHost(host)
	sid := strings.TrimSpace(req.SessionID)
	if sid == "" {
		return nil
	}
	reason := mapStopFailureReason(p.StopReason)
	if reason == "" {
		reason = StopFailureInterrupted
	}
	if !s.engine.ClaimStopFailure(sid, req.TurnID) {
		return nil
	}
	cwd := firstNonEmpty(strings.TrimSpace(p.CWD), s.lookupSessionCWD(sid))
	_, _ = s.engine.Dispatch(ctx, DispatchInput{
		Event:          EventStopFailure,
		SessionID:      sid,
		TurnID:         req.TurnID,
		WorkspaceDir:   cwd,
		PermissionMode: strings.TrimSpace(p.PermissionMode),
		Reason:         reason,
	})
	return nil
}

func (s *Service) handleAppQuitting(ctx context.Context, host *pluginsdk.Host) error {
	s.captureHost(host)
	quitCtx, cancel := context.WithTimeout(ctx, SessionEndQuitTimeout)
	defer cancel()

	s.mu.Lock()
	sessions := make(map[string]string, len(s.sessionCWD))
	for sid, cwd := range s.sessionCWD {
		sessions[sid] = cwd
	}
	s.mu.Unlock()

	if len(sessions) == 0 {
		_, _ = s.engine.Dispatch(quitCtx, DispatchInput{
			Event:  EventSessionEnd,
			Reason: SessionEndQuit,
		})
		return nil
	}
	for sid, cwd := range sessions {
		if quitCtx.Err() != nil {
			break
		}
		_, _ = s.engine.Dispatch(quitCtx, DispatchInput{
			Event:        EventSessionEnd,
			SessionID:    sid,
			WorkspaceDir: cwd,
			Reason:       SessionEndQuit,
		})
	}
	return nil
}

func (s *Service) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	s.captureHost(host)
	// 仅追踪支持 ui.publish 事件的 TSX 视图槽位，避免向声明式原生槽位推送无效事件。
	if req.SlotID == slotIDSettings || req.SlotID == slotIDPendingModal || req.SlotID == slotIDRunsModal {
		s.mu.Lock()
		s.mountedSurfaces[req.SurfaceID] = mountedTSXSurface{
			surfaceID: req.SurfaceID,
			slotID:    req.SlotID,
			mountSeq:  req.MountSeq,
		}
		s.mu.Unlock()
	}

	sid := parseActionSessionID(req.SessionID, req.SurfaceID)
	if sid == "" && (req.SlotID == slotIDPendingBanner || req.SlotID == slotIDReplyAction) {
		if act, err := host.Sessions().Active(ctx); err == nil {
			sid = strings.TrimSpace(act.SessionID)
			if sid != "" && strings.TrimSpace(act.CWD) != "" {
				s.rememberSessionCWD(sid, strings.TrimSpace(act.CWD))
			}
		}
	}
	switch req.SlotID {
	case slotIDPendingBanner:
		if sid != "" {
			s.publishPendingBanner(ctx, host, sid, s.lookupSessionCWD(sid))
		}
	case slotIDReplyAction:
		if sid != "" {
			s.publishReplyAction(ctx, host, sid)
		}
	}
	return nil
}

func (s *Service) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	s.mu.Lock()
	delete(s.mountedSurfaces, body.SurfaceID)
	s.mu.Unlock()
	return nil
}

func (s *Service) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	s.captureHost(host)
	ev, err := pluginsdk.DecodeUIActionEvent(req)
	if err != nil {
		return err
	}
	token := strings.TrimSpace(ev.GestureToken)
	actionSID := parseActionSessionID(req.SessionID, req.SurfaceID)

	switch {
	case req.SlotID == slotIDPendingBanner || ev.ActionID == actionReviewPending:
		if actionSID == "" && host != nil {
			if act, aerr := host.Sessions().Active(ctx); aerr == nil {
				actionSID = strings.TrimSpace(act.SessionID)
				if actionSID != "" && strings.TrimSpace(act.CWD) != "" {
					s.rememberSessionCWD(actionSID, strings.TrimSpace(act.CWD))
				}
			}
		}
		s.mu.Lock()
		s.lastModalSession[slotIDPendingModal] = actionSID
		s.mu.Unlock()
		payload := map[string]any{}
		if actionSID != "" {
			payload["sessionId"] = actionSID
		}
		return host.HostAction(ctx, uischema.HostAction{
			Kind:         uischema.HostActionOpenModal,
			Target:       slotIDPendingModal,
			GestureToken: token,
			Payload:      payload,
		})
	case req.SlotID == slotIDReplyAction || ev.ActionID == slotIDReplyAction:
		if actionSID == "" && host != nil {
			if act, aerr := host.Sessions().Active(ctx); aerr == nil {
				actionSID = strings.TrimSpace(act.SessionID)
			}
		}
		s.mu.Lock()
		s.lastModalSession[slotIDRunsModal] = actionSID
		s.mu.Unlock()
		payload := map[string]any{}
		if actionSID != "" {
			payload["sessionId"] = actionSID
		}
		return host.HostAction(ctx, uischema.HostAction{
			Kind:         uischema.HostActionOpenModal,
			Target:       slotIDRunsModal,
			GestureToken: token,
			Payload:      payload,
		})
	}
	return nil
}

func (s *Service) onSessionRecordAdded(sessionID string) {
	if s.isClosed() {
		return
	}
	host := s.currentHost()
	if host == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	go func() {
		if s.isClosed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		s.publishReplyAction(ctx, host, sessionID)
		s.notifyTSXSurfaces(uiEventRunsUpdated, map[string]any{"sessionId": sessionID})
	}()
}

func (s *Service) publishPendingBanner(ctx context.Context, host *pluginsdk.Host, sid, cwd string) {
	if s.isClosed() || host == nil || strings.TrimSpace(sid) == "" {
		return
	}
	surfaceID := "session:" + sid + ":" + slotIDPendingBanner
	rev := s.rev.Add(1)
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		_ = host.PublishDocumentForSurface(ctx, surfaceID, slotIDPendingBanner, rev, uischema.Document{
			SchemaVersion: uischema.SchemaVersion,
			Slot:          uischema.SlotComposerAbove,
			ID:            slotIDPendingBanner,
			Icon:          "shield-alert",
			Disabled:      true,
		})
		return
	}
	insp, snap := s.store.InspectWorkspace(cwd)
	s.mu.Lock()
	s.wsStat[s.store.workspaceKey(cwd)] = workspaceStatCache{
		exists:       snap.Size > 0 || snap.ModTimeUnix != 0,
		modTimeNano:  snap.ModTimeUnix,
		size:         snap.Size,
		pendingCount: len(insp.Pending),
	}
	s.mu.Unlock()

	if len(insp.Pending) == 0 {
		_ = host.PublishDocumentForSurface(ctx, surfaceID, slotIDPendingBanner, rev, uischema.Document{
			SchemaVersion: uischema.SchemaVersion,
			Slot:          uischema.SlotComposerAbove,
			ID:            slotIDPendingBanner,
			Icon:          "shield-alert",
			Disabled:      true,
		})
		return
	}
	copy := localizedSlotCopy(host.Locale())
	doc := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotComposerAbove,
		ID:            slotIDPendingBanner,
		Icon:          "shield-alert",
		Title:         copy.pendingTitle(len(insp.Pending)),
		Subtitle:      copy.pendingDetail(shortWorkspacePath(cwd)),
		Nodes: []uischema.Node{
			{
				Kind:            uischema.NodeButton,
				ID:              actionReviewPending,
				Label:           copy.pendingReview,
				Style:           uischema.StylePrimary,
				RequiresGesture: true,
			},
		},
	}
	_ = host.PublishDocumentForSurface(ctx, surfaceID, slotIDPendingBanner, rev, doc)
}

func (s *Service) publishReplyAction(ctx context.Context, host *pluginsdk.Host, sid string) {
	if s.isClosed() || host == nil || strings.TrimSpace(sid) == "" {
		return
	}
	surfaceID := "session:" + sid + ":" + slotIDReplyAction
	rev := s.rev.Add(1)
	count, hasDanger, hasWarning := s.engine.Records().SessionSummaryStatus(sid)
	if count == 0 {
		_ = host.PublishDocumentForSurface(ctx, surfaceID, slotIDReplyAction, rev, uischema.Document{
			SchemaVersion: uischema.SchemaVersion,
			Slot:          uischema.SlotReplyAction,
			ID:            slotIDReplyAction,
			Icon:          "webhook",
			Disabled:      true,
		})
		return
	}
	tint := ""
	if hasDanger {
		tint = "danger"
	} else if hasWarning {
		tint = "warning"
	}
	copy := localizedSlotCopy(host.Locale())
	doc := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotReplyAction,
		ID:            slotIDReplyAction,
		Icon:          "webhook",
		Tooltip:       copy.replyTooltip,
		Subtitle:      tint,
	}
	_ = host.PublishDocumentForSurface(ctx, surfaceID, slotIDReplyAction, rev, doc)
}

func (s *Service) maybeRefreshPendingBanner(ctx context.Context, host *pluginsdk.Host, sid, cwd string) {
	if host == nil || strings.TrimSpace(sid) == "" || strings.TrimSpace(cwd) == "" {
		return
	}
	exists, modNano, size := StatProjectConfig(cwd)
	key := s.store.workspaceKey(cwd)
	s.mu.Lock()
	prev, had := s.wsStat[key]
	s.mu.Unlock()
	if had && prev.exists == exists && prev.modTimeNano == modNano && prev.size == size {
		return
	}
	s.publishPendingBanner(ctx, host, sid, cwd)
}

func (s *Service) refreshBannersForWorkspace(ctx context.Context, host *pluginsdk.Host, workspaceDir string) {
	if host == nil || strings.TrimSpace(workspaceDir) == "" {
		return
	}
	targetKey := s.store.workspaceKey(workspaceDir)
	s.mu.Lock()
	delete(s.wsStat, targetKey)
	var matching []string
	for sid, cwd := range s.sessionCWD {
		if s.store.workspaceKey(cwd) == targetKey {
			matching = append(matching, sid)
		}
	}
	s.mu.Unlock()

	if act, err := host.Sessions().Active(ctx); err == nil {
		if actSID := strings.TrimSpace(act.SessionID); actSID != "" && s.store.workspaceKey(act.CWD) == targetKey {
			found := false
			for _, id := range matching {
				if id == actSID {
					found = true
					break
				}
			}
			if !found {
				matching = append(matching, actSID)
				s.rememberSessionCWD(actSID, strings.TrimSpace(act.CWD))
			}
		}
	}
	for _, sid := range matching {
		s.publishPendingBanner(ctx, host, sid, workspaceDir)
	}
}

func (s *Service) refreshActiveSessionSlots(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	act, err := host.Sessions().Active(ctx)
	if err != nil {
		return
	}
	sid := strings.TrimSpace(act.SessionID)
	cwd := strings.TrimSpace(act.CWD)
	if sid == "" {
		return
	}
	if cwd != "" {
		s.rememberSessionCWD(sid, cwd)
	}
	s.publishPendingBanner(ctx, host, sid, cwd)
	s.publishReplyAction(ctx, host, sid)
}

func (s *Service) refreshAllKnownSessionSlots(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	s.mu.Lock()
	copied := make(map[string]string, len(s.sessionCWD))
	for sid, cwd := range s.sessionCWD {
		copied[sid] = cwd
	}
	s.mu.Unlock()
	for sid, cwd := range copied {
		s.publishPendingBanner(ctx, host, sid, cwd)
		s.publishReplyAction(ctx, host, sid)
	}
}

func (s *Service) notifyTSXSurfaces(event string, payloadObj any) {
	s.mu.Lock()
	host := s.host
	if s.closed || host == nil || len(s.mountedSurfaces) == 0 {
		s.mu.Unlock()
		return
	}
	surfaces := make([]mountedTSXSurface, 0, len(s.mountedSurfaces))
	for _, surf := range s.mountedSurfaces {
		surfaces = append(surfaces, surf)
	}
	s.mu.Unlock()

	raw, err := json.Marshal(payloadObj)
	if err != nil {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	for _, surf := range surfaces {
		_ = host.PublishUI(pubCtx, pluginapi.UIPublishBody{
			SurfaceID: surf.surfaceID,
			SlotID:    surf.slotID,
			MountSeq:  surf.mountSeq,
			Event:     event,
			Payload:   raw,
		})
	}
}

func (s *Service) captureHost(host *pluginsdk.Host) {
	if host == nil {
		return
	}
	s.mu.Lock()
	if s.host == nil {
		s.host = host
	}
	s.mu.Unlock()
}

func (s *Service) currentHost() *pluginsdk.Host {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s.host
}

func (s *Service) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

func (s *Service) getLastModalSession(slotID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastModalSession[slotID]
}

func (s *Service) resolveWorkspaceForSession(ctx context.Context, host *pluginsdk.Host, sid string) string {
	if sid != "" {
		if cwd := s.lookupSessionCWD(sid); cwd != "" {
			return cwd
		}
		if host != nil {
			if sum, err := host.Sessions().Get(ctx, sid); err == nil {
				if cwd := strings.TrimSpace(sum.CWD); cwd != "" {
					s.rememberSessionCWD(sid, cwd)
					return cwd
				}
			}
		}
	}
	if host != nil {
		if act, err := host.Sessions().Active(ctx); err == nil {
			if cwd := strings.TrimSpace(act.CWD); cwd != "" {
				if actSID := strings.TrimSpace(act.SessionID); actSID != "" {
					s.rememberSessionCWD(actSID, cwd)
				}
				return cwd
			}
		}
	}
	return ""
}

// parseActionSessionID 优先从 session:<sid>:<slot> 表面标识提取真实归属会话（分屏场景防被活跃会话覆盖），再回退 req.SessionID。
func parseActionSessionID(sessionID, surfaceID string) string {
	const prefix = "session:"
	if strings.HasPrefix(surfaceID, prefix) {
		rest := surfaceID[len(prefix):]
		if idx := strings.IndexByte(rest, ':'); idx > 0 {
			if sid := strings.TrimSpace(rest[:idx]); sid != "" {
				return sid
			}
		}
	}
	return strings.TrimSpace(sessionID)
}

func (s *Service) rememberSessionCWD(sid, cwd string) {
	if strings.TrimSpace(sid) == "" {
		return
	}
	s.mu.Lock()
	s.sessionCWD[strings.TrimSpace(sid)] = strings.TrimSpace(cwd)
	s.mu.Unlock()
}

func (s *Service) lookupSessionCWD(sid string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionCWD[strings.TrimSpace(sid)]
}

func (s *Service) forgetSessionCWD(sid string) {
	s.mu.Lock()
	delete(s.sessionCWD, strings.TrimSpace(sid))
	s.mu.Unlock()
}

func extractSessionPathCWD(ev pluginapi.HookEvent) string {
	if len(ev.Payload) == 0 {
		return ""
	}
	p, err := pluginapi.DecodeSessionPathPayload(ev)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(p.CWD)
}

func mapStopFailureReason(stopReason string) string {
	switch strings.ToLower(strings.TrimSpace(stopReason)) {
	case StopFailureError:
		return StopFailureError
	case StopFailureAborted:
		return StopFailureAborted
	case StopFailureMaxTurns:
		return StopFailureMaxTurns
	case StopFailureStalled:
		return StopFailureStalled
	case StopFailureInterrupted:
		return StopFailureInterrupted
	default:
		return ""
	}
}

func shortWorkspacePath(dir string) string {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return ""
	}
	base := filepath.Base(clean)
	parent := filepath.Base(filepath.Dir(clean))
	if parent != "" && parent != "." && parent != string(filepath.Separator) && parent != base {
		return parent + "/" + base
	}
	return base
}
