// session.go 实现 Pi 会话协调器、持久会话绑定管理、标准流式回合执行、实时插话与中止控制。
package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// SessionBindingStoreKey 是保存在宿主 session_store 中的 Pi 会话绑定键名。
	SessionBindingStoreKey = "pi_session_binding"

	promptRPCTimeout     = 30 * time.Second
	steerRPCTimeout      = 10 * time.Second
	abortRPCTimeout      = 8 * time.Second
	abortSettleTimeout   = 8 * time.Second
	bridgeSyncTimeout    = 8 * time.Second
	postTurnQueryTimeout = 5 * time.Second
)

// TurnRun 抽象单回合执行期间所需的请求信息、流式事件发射、审批/提问与会话 KV 访问。
type TurnRun interface {
	Request() pluginapi.EngineTurnRequest
	Emit(ctx context.Context, ev pluginapi.EngineTurnEvent) error
	Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error)
	AskHuman(ctx context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error)
	SessionStore() enginekit.SessionKV
	SessionStoreFor(sessionID string) enginekit.SessionKV
}

// SDKTurnRun 将 pluginsdk.EngineTurnRun 适配为 TurnRun 与 MediaReader。
type SDKTurnRun struct {
	Run pluginsdk.EngineTurnRun
}

func (s SDKTurnRun) Request() pluginapi.EngineTurnRequest { return s.Run.Request }
func (s SDKTurnRun) Emit(ctx context.Context, ev pluginapi.EngineTurnEvent) error {
	return s.Run.Emit(ctx, ev)
}
func (s SDKTurnRun) Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	return s.Run.Approve(ctx, req)
}
func (s SDKTurnRun) AskHuman(ctx context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	return s.Run.AskHuman(ctx, req)
}
func (s SDKTurnRun) SessionStore() enginekit.SessionKV { return s.Run.SessionStore() }
func (s SDKTurnRun) SessionStoreFor(sessionID string) enginekit.SessionKV {
	return s.Run.SessionStoreFor(sessionID)
}

// InfoNotifier 是支持向宿主发送 info 级别轻量通知的扩展接口（由 SDKTurnRun 实现）。
type InfoNotifier interface {
	NotifyInfo(ctx context.Context, message string)
}

func (s SDKTurnRun) ReadMedia(ctx context.Context, uri string) ([]byte, string, bool, error) {
	return readMediaChunkedViaHost(ctx, s.Run.Host, uri)
}

func (s SDKTurnRun) NotifyInfo(ctx context.Context, message string) {
	if s.Run.Host == nil || strings.TrimSpace(message) == "" {
		return
	}
	_ = s.Run.Host.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionNotify,
		Payload: map[string]any{"message": strings.TrimSpace(message), "tone": string(uischema.ToneInfo)},
	})
}

// SessionBinding 保存单个 Plume 会话与本机 Pi JSONL 会话文件的持久绑定状态。
type SessionBinding struct {
	PiSessionID       string   `json:"piSessionId,omitempty"`
	SessionFile       string   `json:"sessionFile,omitempty"`
	CWD               string   `json:"cwd,omitempty"`
	ModelID           string   `json:"modelId,omitempty"`
	ThinkingLevel     string   `json:"thinkingLevel,omitempty"`
	BriefingDelivered bool     `json:"briefingDelivered,omitempty"`
	TurnEntryIDs      []string `json:"turnEntryIds,omitempty"`
	UpdatedAtMs       int64    `json:"updatedAtMs,omitempty"`
}

// SessionOptions 配置 SessionCoordinator 所需依赖。
type SessionOptions struct {
	Pool              *host.PiPool
	Discovery         *DiscoveryService
	GetSettings       func(ctx context.Context) (protocol.PluginSettings, error)
	Logger            protocol.Logger
	OnExtensionStatus func(sessionID, key, text string)
	OnExtensionWidget func(sessionID, key string, lines []string, placement string)
	OnSessionCleared  func(sessionID string)
}

type activeTurn struct {
	mu             sync.Mutex
	turnID         string
	sessionID      string
	permissionMode string
	readOnly       bool
	streaming      bool
	interruptReq   bool
	client         *protocol.Client
	triggerAbort   func()
}

// SessionCoordinator 协调 Pi 会话绑定、多动作回合执行、并发插话与中止收口。
type SessionCoordinator struct {
	pool              *host.PiPool
	discovery         *DiscoveryService
	getSettings       func(ctx context.Context) (protocol.PluginSettings, error)
	logger            protocol.Logger
	onExtensionStatus func(sessionID, key, text string)
	onExtensionWidget func(sessionID, key string, lines []string, placement string)
	onSessionCleared  func(sessionID string)
	bindings          *enginekit.SessionBindingStore[SessionBinding]
	bridgeSeq         atomic.Uint64

	mu          sync.Mutex
	activeTurns map[string]*activeTurn
}

// NewSessionCoordinator 构造 Pi 会话协调器。
func NewSessionCoordinator(opts SessionOptions) *SessionCoordinator {
	c := &SessionCoordinator{
		pool:              opts.Pool,
		discovery:         opts.Discovery,
		getSettings:       opts.GetSettings,
		logger:            opts.Logger,
		onExtensionStatus: opts.OnExtensionStatus,
		onExtensionWidget: opts.OnExtensionWidget,
		onSessionCleared:  opts.OnSessionCleared,
		activeTurns:       make(map[string]*activeTurn),
	}
	c.bindings = enginekit.NewSessionBindingStore[SessionBinding](SessionBindingStoreKey, func(sessionID string) {
		if c.onSessionCleared != nil {
			c.onSessionCleared(sessionID)
		}
		if c.pool == nil {
			return
		}
		if sessionID == "" {
			c.pool.ShutdownAll("session_store_cleared")
			return
		}
		c.pool.RetireSession(sessionID, "session_binding_invalidated")
	})
	return c
}

// GetActiveTurnCount 返回当前正在执行中的回合总数。
func (c *SessionCoordinator) GetActiveTurnCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.activeTurns)
}

// HandleStateSync 响应宿主下发的 sessionStore 清理/同步通知。
func (c *SessionCoordinator) HandleStateSync(body pluginapi.StateSyncBody) {
	if c != nil && c.bindings != nil {
		_, _ = c.bindings.HandleStateSync(body)
	}
}

func (c *SessionCoordinator) readSettings(ctx context.Context) protocol.PluginSettings {
	if c.getSettings != nil {
		if st, err := c.getSettings(ctx); err == nil {
			return st
		}
	}
	return protocol.DefaultPluginSettings()
}

func (c *SessionCoordinator) probeReadyCLI(ctx context.Context) (CLIInfo, *pluginapi.EngineTurnResult) {
	if ctx.Err() != nil {
		res := pluginapi.EngineTurnResult{StopReason: "aborted"}
		return CLIInfo{}, &res
	}
	if c.discovery == nil {
		return CLIInfo{Found: true}, nil
	}
	cli, err := c.discovery.ProbeCLI(ctx, false)
	if err != nil {
		res := abortOrErrorResult(ctx, err)
		return CLIInfo{}, &res
	}
	if !cli.Found {
		msg := strings.TrimSpace(cli.Error)
		if msg == "" {
			msg = cliNotFoundError
		}
		res := pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msg}
		return CLIInfo{}, &res
	}
	return cli, nil
}

// RunTurn 按 req.Action 分派单次 Pi 引擎回合（供测试与内部统一调用）。
func (c *SessionCoordinator) RunTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	switch strings.TrimSpace(run.Request().Action) {
	case enginekit.ActionOneshot:
		return c.RunOneshotTurn(ctx, run)
	case enginekit.ActionTitle:
		return c.RunTitleTurn(ctx, run)
	case enginekit.ActionCompact:
		return c.RunCompactTurn(ctx, run)
	case enginekit.ActionRevert:
		return c.RunRevertTurn(ctx, run)
	case enginekit.ActionFork:
		return c.RunForkTurn(ctx, run)
	default:
		return c.RunStandardTurn(ctx, run)
	}
}

// RunStandardTurn 执行完整的 Pi 流式对话回合。
func (c *SessionCoordinator) RunStandardTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	cli, early := c.probeReadyCLI(ctx)
	if early != nil {
		return *early
	}
	req := run.Request()
	settings := c.readSettings(ctx)

	binding, found, _ := c.bindings.Load(ctx, req.SessionID, run.SessionStore())
	if req.ResetSession {
		if c.onSessionCleared != nil {
			c.onSessionCleared(req.SessionID)
		}
		_ = c.bindings.Delete(ctx, req.SessionID, run.SessionStore())
		binding = SessionBinding{}
		found = false
	}

	cwd := strings.TrimSpace(req.CWD)
	if cwd == "" {
		cwd = strings.TrimSpace(binding.CWD)
	}
	sp, release, err := c.pool.AcquireSession(ctx, host.SessionAcquireSpec{
		SessionID:   req.SessionID,
		CWD:         cwd,
		SessionFile: binding.SessionFile,
		ReadOnly:    req.ReadOnly,
	})
	if err != nil {
		return abortOrErrorResult(ctx, err)
	}
	defer release()

	// 若现有会话进程开启的并非同一会话文件且 req.ResetSession 已清旧绑定，确保重置会话状态。
	if req.ResetSession && sp.InitialState.MessageCount > 0 {
		if _, nerr := sp.Client.NewSession(ctx, "", promptRPCTimeout); nerr != nil && c.logger != nil {
			c.logger.Warn("Pi new_session on reset failed", "sessionId", req.SessionID, "error", nerr.Error())
		}
	}

	assembly := enginekit.AssembleTurnPrompt(enginekit.PromptAssemblyInput{
		UserText:                      req.Text,
		Briefing:                      req.Briefing,
		SystemPromptAppend:            req.SystemPromptAppend,
		ResetSession:                  req.ResetSession,
		IsNewSession:                  !found || binding.SessionFile == "",
		BriefingAlreadyDelivered:      binding.BriefingDelivered,
		SystemPromptSupportedNatively: sp.BridgeLoaded,
	})

	effModelID := strings.TrimSpace(req.ModelID)
	if effModelID == "" {
		effModelID = strings.TrimSpace(binding.ModelID)
	}
	ctxWin := 0
	if effModelID != "" {
		if provider, modelID, ok := SplitModelID(effModelID); ok {
			if m, merr := sp.Client.SetModel(ctx, provider, modelID, promptRPCTimeout); merr == nil {
				if m.ContextWindow > 0 {
					ctxWin = m.ContextWindow
				}
			} else if c.logger != nil {
				c.logger.Warn("Pi set_model failed", "model", effModelID, "error", merr.Error())
			}
		}
	}
	if ctxWin == 0 && c.discovery != nil && effModelID != "" {
		ctxWin = c.discovery.LookupContextWindow(effModelID)
	}
	if ctxWin == 0 && sp.InitialState.Model != nil && sp.InitialState.Model.ContextWindow > 0 {
		ctxWin = sp.InitialState.Model.ContextWindow
	}

	effThinking := NormalizeThinkingEffort(req.ThinkingEffort, settings.DefaultThinking)
	if effThinking != "" {
		if terr := sp.Client.SetThinkingLevel(ctx, effThinking, promptRPCTimeout); terr != nil && c.logger != nil {
			c.logger.Warn("Pi set_thinking_level failed", "level", effThinking, "error", terr.Error())
		}
	}

	trans := translator.New(translator.Options{
		Emit:          func(ev pluginapi.EngineTurnEvent) error { return run.Emit(ctx, ev) },
		ContextWindow: ctxWin,
	})

	var (
		transMu   sync.Mutex
		ackMu     sync.Mutex
		ackWaiter = make(map[string]chan bridge.Ack)
	)
	deliverAck := func(ack bridge.Ack) {
		ackMu.Lock()
		ch := ackWaiter[ack.ReqID]
		if ch != nil {
			delete(ackWaiter, ack.ReqID)
		}
		ackMu.Unlock()
		if ch != nil {
			ch <- ack
		}
	}

	var infoNotifier InfoNotifier
	if n, ok := run.(InfoNotifier); ok {
		infoNotifier = n
	}

	hostMCPNames := make([]string, 0, len(req.MCPServers))
	for _, srv := range req.MCPServers {
		if n := strings.TrimSpace(srv.Name); n != "" {
			hostMCPNames = append(hostMCPNames, n)
		}
	}

	uiRouter := NewExtensionUIRouter(ExtensionUIRouterOptions{
		Run:    run,
		Client: sp.Client,
		Policy: ApprovalPolicyContext{
			PermissionMode: req.PermissionMode,
			ReadOnly:       req.ReadOnly,
			CWD:            cwd,
			ExtraRoots:     req.ExtraRoots,
			ProtectedDirs:  cli.ProtectedDirs,
			HostMCPServers: hostMCPNames,
		},
		OnFileEvent: func(fev bridge.FileEvent) {
			transMu.Lock()
			_ = trans.EmitBridgeFileEvent(fev)
			transMu.Unlock()
		},
		OnAck: deliverAck,
		OnWarning: func(msg string) {
			_ = run.Emit(ctx, pluginapi.EngineTurnEvent{Kind: "warning", Text: msg})
		},
		OnInfo: func(msg string) {
			if infoNotifier != nil {
				infoNotifier.NotifyInfo(ctx, msg)
			}
		},
		OnSessionTitle: func(title string) {
			_ = run.Emit(ctx, pluginapi.EngineTurnEvent{Kind: "session_title", Text: title})
		},
		OnStatus: func(key, text string) {
			if c.onExtensionStatus != nil {
				c.onExtensionStatus(req.SessionID, key, text)
			}
		},
		OnWidget: func(key string, lines []string, placement string) {
			if c.onExtensionWidget != nil {
				c.onExtensionWidget(req.SessionID, key, lines, placement)
			}
		},
	})

	settledCh := make(chan struct{})
	var settledOnce sync.Once
	markSettled := func() { settledOnce.Do(func() { close(settledCh) }) }

	wq := newSerialQueue()
	sp.Client.SetHandlers(
		func(ev protocol.RawEvent) {
			wq.Enqueue(func() {
				transMu.Lock()
				_ = trans.HandleEvent(ev)
				done := trans.Settled()
				transMu.Unlock()
				if done {
					markSettled()
				}
			})
		},
		func(uiReq protocol.ExtensionUIRequest) {
			uiRouter.Handle(ctx, uiReq)
		},
	)

	// 若加载了 Plume 桥接扩展，每回合通过 stdin 私有命令实时同步权限、系统提示与回环 HTTP MCP（零磁盘敏感落盘）。
	if sp.BridgeLoaded {
		syncReqID := fmt.Sprintf("sync-%d", c.bridgeSeq.Add(1))
		ackCh := make(chan bridge.Ack, 1)
		ackMu.Lock()
		ackWaiter[syncReqID] = ackCh
		ackMu.Unlock()

		syncCmd, encErr := bridge.EncodeSyncCommand(bridge.SyncPayload{
			ReqID:              syncReqID,
			ReadOnly:           req.ReadOnly,
			PermissionMode:     req.PermissionMode,
			CWD:                cwd,
			SystemPromptAppend: assembly.NativeSystemPrompt,
			RequireApproval:    true,
			MCPServers:         req.MCPServers,
		})
		if encErr == nil {
			if _, serr := sp.Client.Prompt(ctx, syncCmd, nil, "", bridgeSyncTimeout); serr == nil {
				timer := time.NewTimer(bridgeSyncTimeout)
				select {
				case ack := <-ackCh:
					timer.Stop()
					for _, w := range ack.Warnings {
						_ = run.Emit(ctx, pluginapi.EngineTurnEvent{Kind: "warning", Text: w})
					}
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
				}
			}
		}
		ackMu.Lock()
		delete(ackWaiter, syncReqID)
		ackMu.Unlock()
	}

	var mediaReader MediaReader
	if mr, ok := run.(MediaReader); ok {
		mediaReader = mr
	}
	promptText, images := BuildPromptInputWithMedia(ctx, assembly.CombinedText, req.Attachments, mediaReader)

	active := &activeTurn{
		turnID:         req.TurnID,
		sessionID:      req.SessionID,
		permissionMode: req.PermissionMode,
		readOnly:       req.ReadOnly,
		client:         sp.Client,
	}
	active.triggerAbort = func() {
		uiRouter.AbortAll()
		active.mu.Lock()
		if active.interruptReq {
			active.mu.Unlock()
			return
		}
		active.interruptReq = true
		active.mu.Unlock()
		go func() {
			actx, cancel := context.WithTimeout(context.Background(), abortRPCTimeout)
			defer cancel()
			_ = sp.Client.ClearQueue(actx, abortRPCTimeout)
			_ = sp.Client.Abort(actx, abortRPCTimeout)
		}()
	}

	c.mu.Lock()
	c.activeTurns[req.TurnID] = active
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.activeTurns, req.TurnID)
		c.mu.Unlock()
		uiRouter.AbortAll()
		sp.Client.SetHandlers(nil, nil)
		wq.Drain()
	}()

	promptResp, perr := sp.Client.Prompt(ctx, promptText, images, "", promptRPCTimeout)
	if perr != nil {
		return abortOrErrorResult(ctx, perr)
	}

	var transportErr string
	if promptResp.Disposition != "handled" {
		active.mu.Lock()
		active.streaming = true
		alreadyAbort := active.interruptReq
		active.mu.Unlock()
		if alreadyAbort {
			active.triggerAbort()
		}

		select {
		case <-settledCh:
		case <-sp.Client.Closed():
			if err := sp.Client.CloseErr(); err != nil {
				transportErr = err.Error()
			} else {
				transportErr = "pi process closed unexpectedly"
			}
		case <-ctx.Done():
			active.triggerAbort()
			timer := time.NewTimer(abortSettleTimeout)
			select {
			case <-settledCh:
				timer.Stop()
			case <-sp.Client.Closed():
				timer.Stop()
			case <-timer.C:
			}
		}
	}

	wq.Drain()

	active.mu.Lock()
	aborted := ctx.Err() != nil || active.interruptReq
	active.mu.Unlock()

	// 回合收尾查询最新会话文件、上下文统计与分叉节点列表并落盘绑定。
	if !sp.Client.IsClosed() && !aborted {
		c.refreshPostTurnState(ctx, req.SessionID, cwd, effModelID, effThinking, assembly.NextBriefingDelivered, run.SessionStore(), sp.Client, trans, &transMu)
	}

	transMu.Lock()
	res := trans.Finalize(aborted, transportErr)
	transMu.Unlock()
	return res
}

func (c *SessionCoordinator) refreshPostTurnState(
	ctx context.Context,
	sessionID, cwd, modelID, thinking string,
	briefingDelivered bool,
	store enginekit.SessionKV,
	client *protocol.Client,
	trans *translator.Translator,
	transMu *sync.Mutex,
) {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postTurnQueryTimeout)
	defer cancel()

	prev, _, _ := c.bindings.Load(qctx, sessionID, store)
	next := prev
	next.CWD = cwd
	if modelID != "" {
		next.ModelID = modelID
	}
	if thinking != "" {
		next.ThinkingLevel = thinking
	}
	next.BriefingDelivered = briefingDelivered || prev.BriefingDelivered
	next.UpdatedAtMs = time.Now().UnixMilli()

	if st, err := client.GetState(qctx, postTurnQueryTimeout); err == nil {
		if strings.TrimSpace(st.SessionID) != "" {
			next.PiSessionID = strings.TrimSpace(st.SessionID)
		}
		if strings.TrimSpace(st.SessionFile) != "" {
			next.SessionFile = strings.TrimSpace(st.SessionFile)
		}
		if st.Model != nil {
			if encoded := EncodeModelID(st.Model.Provider, st.Model.ID); encoded != "" {
				next.ModelID = encoded
			}
		}
		if strings.TrimSpace(st.ThinkingLevel) != "" {
			next.ThinkingLevel = strings.TrimSpace(st.ThinkingLevel)
		}
	}
	if stats, err := client.GetSessionStats(qctx, postTurnQueryTimeout); err == nil && stats.ContextUsage != nil && stats.ContextUsage.Tokens != nil {
		transMu.Lock()
		_ = trans.EmitContextUsage(*stats.ContextUsage.Tokens, stats.ContextUsage.ContextWindow)
		transMu.Unlock()
	}
	if forkMsgs, err := client.GetForkMessages(qctx, postTurnQueryTimeout); err == nil && len(forkMsgs) > 0 {
		ids := make([]string, 0, len(forkMsgs))
		for _, m := range forkMsgs {
			if id := strings.TrimSpace(m.EntryID); id != "" {
				ids = append(ids, id)
			}
		}
		next.TurnEntryIDs = ids
	}
	_ = c.bindings.Save(qctx, sessionID, store, next)
}

// SteerTurn 向运行中的 Pi 回合注入实时插话指令（通过原生 steer RPC）。
func (c *SessionCoordinator) SteerTurn(ctx context.Context, req pluginapi.EngineTurnSteerRequest) pluginapi.EngineTurnSteerResponse {
	entry := c.findActiveTurn(req.TurnID, req.SessionID)
	if entry == nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "no active pi turn"}
	}
	entry.mu.Lock()
	if entry.interruptReq {
		entry.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "active pi turn is cancelling"}
	}
	if !entry.streaming || entry.client == nil || entry.client.IsClosed() {
		entry.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "active pi turn is not streaming"}
	}
	if strings.TrimSpace(req.PermissionMode) != "" && !strings.EqualFold(strings.TrimSpace(req.PermissionMode), strings.TrimSpace(entry.permissionMode)) {
		entry.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "permission mode changed; cannot steer active turn"}
	}
	if req.ReadOnly != nil && *req.ReadOnly != entry.readOnly {
		entry.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "read-only mode changed; cannot steer active turn"}
	}
	client := entry.client
	entry.mu.Unlock()

	if _, err := client.Steer(ctx, enginekit.SanitizeUTF8(req.Text), nil, steerRPCTimeout); err != nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: translator.FormatErrorMessage(err)}
	}
	return pluginapi.EngineTurnSteerResponse{Accepted: true}
}

// CancelTurn 幂等中止指定活跃回合。
func (c *SessionCoordinator) CancelTurn(body pluginapi.EngineTurnCancelBody) {
	if entry := c.findActiveTurn(body.TurnID, body.SessionID); entry != nil && entry.triggerAbort != nil {
		entry.triggerAbort()
	}
}

func (c *SessionCoordinator) findActiveTurn(turnID, sessionID string) *activeTurn {
	c.mu.Lock()
	defer c.mu.Unlock()
	if tid := strings.TrimSpace(turnID); tid != "" {
		if entry := c.activeTurns[tid]; entry != nil {
			return entry
		}
	}
	if sid := strings.TrimSpace(sessionID); sid != "" {
		for _, entry := range c.activeTurns {
			if entry.sessionID == sid {
				return entry
			}
		}
	}
	return nil
}

func abortOrErrorResult(ctx context.Context, err error) pluginapi.EngineTurnResult {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}
	}
	return pluginapi.EngineTurnResult{
		StopReason:   "error",
		ErrorMessage: translator.FormatErrorMessage(err),
	}
}

// serialQueue 保证单回合内所有异步事件严格按到达顺序串行翻译与发射，且绝不阻塞 stdio 读协程。
type serialQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	tasks  []func()
	closed bool
	done   chan struct{}
}

func newSerialQueue() *serialQueue {
	q := &serialQueue{done: make(chan struct{})}
	q.cond = sync.NewCond(&q.mu)
	go q.loop()
	return q
}

func (q *serialQueue) Enqueue(fn func()) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	if !q.closed {
		q.tasks = append(q.tasks, fn)
		q.cond.Signal()
	}
	q.mu.Unlock()
}

func (q *serialQueue) Drain() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		q.cond.Broadcast()
	}
	q.mu.Unlock()
	<-q.done
}

func (q *serialQueue) loop() {
	defer close(q.done)
	for {
		q.mu.Lock()
		for len(q.tasks) == 0 && !q.closed {
			q.cond.Wait()
		}
		if len(q.tasks) == 0 && q.closed {
			q.mu.Unlock()
			return
		}
		fn := q.tasks[0]
		q.tasks[0] = nil
		q.tasks = q.tasks[1:]
		if len(q.tasks) == 0 {
			q.tasks = nil
		}
		q.mu.Unlock()
		fn()
	}
}
