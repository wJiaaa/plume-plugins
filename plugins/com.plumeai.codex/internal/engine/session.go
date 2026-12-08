// session.go 定义 Codex 会话协调器与回合入口（RunTurn / SteerTurn / CancelTurn）。
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/policy"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	turnStartTimeout       = 30 * time.Second
	turnSteerTimeout       = 15 * time.Second
	turnInterruptTimeout   = 10 * time.Second
	abortSettleTimeout     = 10 * time.Second
	defaultSteerReadyWait  = 3 * time.Second
	maxCompletedTurnPerThr = 64
)

var reActiveTurnNotSteerable = regexp.MustCompile(`(?i)activeTurnNotSteerable`)

// TurnRun 抽象单回合执行期所需的请求上下文、流式事件发射、审批/问答与会话 KV 存储。
type TurnRun interface {
	policy.TurnActor
	Request() pluginapi.EngineTurnRequest
	Emit(ctx context.Context, ev pluginapi.EngineTurnEvent) error
	SessionStore() KVStore
}

// SDKTurnRun 将 pluginsdk.EngineTurnRun 适配为 TurnRun。
type SDKTurnRun struct {
	Run pluginsdk.EngineTurnRun
}

// Request 返回当前回合请求。
func (s SDKTurnRun) Request() pluginapi.EngineTurnRequest { return s.Run.Request }

// Emit 发送流式事件通知。
func (s SDKTurnRun) Emit(ctx context.Context, ev pluginapi.EngineTurnEvent) error {
	return s.Run.Emit(ctx, ev)
}

// Approve 发起宿主人工审批。
func (s SDKTurnRun) Approve(ctx context.Context, req pluginsdk.ApproveRequest) (pluginsdk.ApproveResult, error) {
	return s.Run.Approve(ctx, req)
}

// AskHuman 发起宿主人工提问。
func (s SDKTurnRun) AskHuman(ctx context.Context, req pluginsdk.AskHumanRequest) (pluginsdk.AskHumanResult, error) {
	return s.Run.AskHuman(ctx, req)
}

// SessionStore 返回当前会话级 KV 客户端。
func (s SDKTurnRun) SessionStore() KVStore { return s.Run.SessionStore() }

// SessionStoreFor 返回面向指定会话 ID 的 KV 客户端（用于 action="fork" 读取源会话绑定）。
func (s SDKTurnRun) SessionStoreFor(sessionID string) KVStore {
	return s.Run.SessionStoreFor(sessionID)
}

// ReadMedia 通过宿主受控 media.rw 分块读取只读媒体附件字节。
func (s SDKTurnRun) ReadMedia(ctx context.Context, uri string) ([]byte, string, bool, error) {
	return readMediaChunkedViaHost(ctx, s.Run.Host, uri)
}

// SessionHost 抽象会话协调器依赖的宿主池能力。
type SessionHost interface {
	EnsureStarted(ctx context.Context, codexVersion string) (protocol.InitializeResponse, error)
	Request(ctx context.Context, method string, params any, timeout time.Duration, codexVersion string) (json.RawMessage, error)
	SubscribeThread(threadID string, handlers protocol.ThreadSubscriptionHandlers) func()
	IsThreadLoaded(threadID string) bool
	MarkThreadLoaded(threadID string)
	WaitForThreadClosed(ctx context.Context, threadID string, timeout time.Duration) bool
	Restart(ctx context.Context, reason, codexVersion string) (protocol.InitializeResponse, error)
	GetStatus() host.Status
}

// SessionDiscovery 抽象会话协调器依赖的 CLI 与模型元数据发现能力。
type SessionDiscovery interface {
	ProbeCLI(ctx context.Context, force bool) (CLIInfo, error)
	LoadCachedModelMeta(ctx context.Context, modelID string) (CachedModelMeta, bool)
}

// SessionOptions 配置 SessionCoordinator 所需依赖。
type SessionOptions struct {
	Host                    SessionHost
	Discovery               SessionDiscovery
	GetSettings             func(ctx context.Context) (protocol.PluginSettings, error)
	OnObservedContextWindow func(ctx context.Context, modelID string, windowTokens int)
	Logger                  protocol.Logger
	SteerReadyWait          time.Duration
	OverloadRetryBaseDelay  time.Duration
}

type activeTurnEntry struct {
	mu               sync.Mutex
	turnID           string
	sessionID        string
	threadID         string
	codexTurnID      string
	codexVersion     string
	permissionMode   string
	readOnly         bool
	interruptReq     bool
	interruptSentFor string
	readyCh          chan struct{}
	readyClosed      bool
	triggerInterrupt func()
}

type turnTerminalState struct {
	kind           string // "completed" | "aborted" | "transport_error"
	status         string
	errorMsg       string
	codexErrorInfo any
}

// SessionCoordinator 协调 Plume 会话线程绑定与单个回合的完整生命周期。
type SessionCoordinator struct {
	host                    SessionHost
	discovery               SessionDiscovery
	getSettings             func(ctx context.Context) (protocol.PluginSettings, error)
	onObservedContextWindow func(ctx context.Context, modelID string, windowTokens int)
	logger                  protocol.Logger
	steerReadyWait          time.Duration
	overloadRetryBaseDelay  time.Duration
	bindings                *enginekit.SessionBindingStore[StoredThreadState]

	mu                       sync.Mutex
	activeTurns              map[string]*activeTurnEntry
	sessionThreadByID        map[string]string
	completedTurnsByThr      map[string][]string
	lastServiceTierByThr     map[string]string
	threadModelByThr         map[string]string
	additionalCtxUnsupported map[string]bool
	summaryUnsupported       map[string]bool
}

// NewSessionCoordinator 创建新的 Codex 会话协调器。
func NewSessionCoordinator(opts SessionOptions) *SessionCoordinator {
	wait := opts.SteerReadyWait
	if wait <= 0 {
		wait = defaultSteerReadyWait
	}
	overloadBase := opts.OverloadRetryBaseDelay
	if overloadBase <= 0 {
		overloadBase = time.Second
	}
	coord := &SessionCoordinator{
		host:                     opts.Host,
		discovery:                opts.Discovery,
		getSettings:              opts.GetSettings,
		onObservedContextWindow:  opts.OnObservedContextWindow,
		logger:                   opts.Logger,
		steerReadyWait:           wait,
		overloadRetryBaseDelay:   overloadBase,
		activeTurns:              make(map[string]*activeTurnEntry),
		sessionThreadByID:        make(map[string]string),
		completedTurnsByThr:      make(map[string][]string),
		lastServiceTierByThr:     make(map[string]string),
		additionalCtxUnsupported: make(map[string]bool),
	}
	coord.bindings = enginekit.NewSessionBindingStore[StoredThreadState](SessionThreadStateKey, coord.onSessionBindingInvalidated)
	return coord
}

// GetActiveTurnCount 返回当前运行中的回合总数。
func (c *SessionCoordinator) GetActiveTurnCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.activeTurns)
}

// RunTurn 根据 req.Action 路由单次 Codex 外部引擎回合（供引擎层单测直接调用）。
func (c *SessionCoordinator) RunTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	switch strings.TrimSpace(run.Request().Action) {
	case enginekit.ActionOneshot:
		return c.RunOneshotTurn(ctx, run)
	case enginekit.ActionCompact:
		return c.RunCompactTurn(ctx, run)
	case enginekit.ActionTitle:
		return c.RunTitleTurn(ctx, run)
	case enginekit.ActionRevert:
		return c.RunRevertTurn(ctx, run)
	case enginekit.ActionFork:
		return c.RunForkTurn(ctx, run)
	default:
		return c.RunStandardTurn(ctx, run)
	}
}

func (c *SessionCoordinator) probeReadyCLI(ctx context.Context) (CLIInfo, *pluginapi.EngineTurnResult) {
	if ctx.Err() != nil {
		res := pluginapi.EngineTurnResult{StopReason: "aborted"}
		return CLIInfo{}, &res
	}
	cli, err := c.discovery.ProbeCLI(ctx, false)
	if err != nil {
		res := abortOrErrorTurnResult(ctx, err)
		return CLIInfo{}, &res
	}
	if !cli.Found {
		msg := cli.Error
		if msg == "" {
			msg = cliNotFoundError
		}
		res := pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: msg}
		return CLIInfo{}, &res
	}
	return cli, nil
}

// RunStandardTurn 执行常规对话回合。
func (c *SessionCoordinator) RunStandardTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	cli, early := c.probeReadyCLI(ctx)
	if early != nil {
		return *early
	}
	req := run.Request()
	ver := derefStr(cli.Version)
	if _, err := c.host.EnsureStarted(ctx, ver); err != nil {
		return abortOrErrorTurnResult(ctx, err)
	}
	var settings protocol.PluginSettings
	if c.getSettings != nil {
		if st, serr := c.getSettings(ctx); serr == nil {
			settings = st
		}
	}
	cwd := strings.TrimSpace(req.CWD)
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	reqModel := strings.TrimSpace(req.ModelID)
	supportsGranular := ver == "" || host.IsCodexVersionAtLeast(ver, 0, 143, 0)
	supportsExcludeTurns := ver == "" || host.IsCodexVersionAtLeast(ver, 0, 125, 0)
	var reqMeta *CachedModelMeta
	if reqModel != "" {
		if m, ok := c.discovery.LoadCachedModelMeta(ctx, reqModel); ok {
			reqMeta = &m
		}
	}
	devInstr := strings.TrimSpace(req.SystemPromptAppend)
	devInstrHash := hashShortString(devInstr)
	mcpCfg, mcpFP, mcpNames := BuildCodexMCPConfigWithNames(req.MCPServers)
	basePolicy := policy.ResolveTurnPolicy(policy.TurnPolicyInput{
		PermissionMode: req.PermissionMode, ReadOnly: req.ReadOnly, Model: reqModel,
		DeveloperInstructions: devInstr, ExtraWritableRoots: req.ExtraRoots, SupportsGranularApproval: &supportsGranular,
	})
	var reqSupportsFast *bool
	if reqMeta != nil {
		reqSupportsFast = reqMeta.SupportsFast
	}
	reqEffort := resolveValidatedEffort(req.ThinkingEffort, settings.DefaultEffort, reqMeta)
	ensured, err := c.ensureThread(ctx, ensureThreadParams{
		run: run, cwd: cwd, model: reqModel, effort: reqEffort, settings: settings,
		requestedSupportsFast: reqSupportsFast, turnPolicy: basePolicy, supportsExcludeTurns: supportsExcludeTurns,
		codexVersion: ver, resetSession: req.ResetSession, developerInstructions: devInstr, devInstrHash: devInstrHash,
		mcpConfig: mcpCfg, mcpFingerprint: mcpFP, mcpServerNames: mcpNames,
	})
	if err != nil {
		return abortOrErrorTurnResult(ctx, err)
	}
	threadID := ensured.threadID
	if ensured.hasTier && ensured.serviceTier == "fast" {
		c.setLastServiceTierIfUnset(threadID, "fast")
	}
	effectiveModel := reqModel
	if effectiveModel == "" {
		effectiveModel = ensured.model
	}
	var modelMeta *CachedModelMeta
	if effectiveModel != "" {
		if reqMeta != nil && effectiveModel == reqModel {
			modelMeta = reqMeta
		} else if m, ok := c.discovery.LoadCachedModelMeta(ctx, effectiveModel); ok {
			modelMeta = &m
		}
	}
	effort := resolveValidatedEffort(req.ThinkingEffort, settings.DefaultEffort, modelMeta)
	turnPolicy := policy.ResolveTurnPolicy(policy.TurnPolicyInput{
		PermissionMode: req.PermissionMode, ReadOnly: req.ReadOnly, Model: effectiveModel, Effort: effort,
		DeveloperInstructions: devInstr, ExtraWritableRoots: req.ExtraRoots, SupportsGranularApproval: &supportsGranular,
	})
	var effSupportsFast *bool
	if modelMeta != nil {
		effSupportsFast = modelMeta.SupportsFast
	}
	tierVal, hasTier, tierNull := c.resolveTurnServiceTier(threadID, settings, effSupportsFast)
	return c.executeTurnOnThread(ctx, run, ensured, cwd, effectiveModel, effort, ver, turnPolicy, tierVal, hasTier, tierNull, mcpFP, mcpNames, devInstrHash, c.resolveProtectedDirs(cli))
}

// SteerTurn 向运行中的 Codex 回合发送 turn/steer 追问。
func (c *SessionCoordinator) SteerTurn(ctx context.Context, req pluginapi.EngineTurnSteerRequest) pluginapi.EngineTurnSteerResponse {
	entry := c.findActiveTurn(req.TurnID, req.SessionID)
	if entry == nil {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "no active codex turn"}
	}

	entry.mu.Lock()
	if entry.interruptReq {
		entry.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "active codex turn is being cancelled"}
	}
	if strings.TrimSpace(req.PermissionMode) != "" && normalizeSteerPermissionMode(req.PermissionMode) != normalizeSteerPermissionMode(entry.permissionMode) {
		entry.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "permission mode changed; cannot steer active turn"}
	}
	if req.ReadOnly != nil && *req.ReadOnly != entry.readOnly {
		entry.mu.Unlock()
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "read-only mode changed; cannot steer active turn"}
	}
	expectedID := entry.codexTurnID
	codexVer := entry.codexVersion
	readyCh := entry.readyCh
	entry.mu.Unlock()
	if expectedID == "" && c.steerReadyWait > 0 && readyCh != nil {
		timer := time.NewTimer(c.steerReadyWait)
		select {
		case <-readyCh:
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
		entry.mu.Lock()
		if entry.interruptReq {
			entry.mu.Unlock()
			return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "active codex turn is being cancelled"}
		}
		expectedID = entry.codexTurnID
		entry.mu.Unlock()
	}
	if expectedID == "" || c.findActiveTurn(req.TurnID, req.SessionID) != entry {
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: "no active codex turn"}
	}

	params := map[string]any{
		"threadId":       entry.threadID,
		"expectedTurnId": expectedID,
		"input":          []map[string]any{{"type": "text", "text": translator.SanitizeUTF8(req.Text)}},
	}
	raw, err := c.host.Request(ctx, protocol.MethodTurnSteer, params, turnSteerTimeout, codexVer)
	if err != nil {
		corpus := collectErrorCorpus(err)
		if c.logger != nil {
			if reActiveTurnNotSteerable.MatchString(corpus) {
				c.logger.Warn("Codex active turn is not steerable", "threadId", entry.threadID, "expectedTurnId", expectedID, "error", corpus)
			} else {
				c.logger.Warn("Codex turn/steer failed", "threadId", entry.threadID, "expectedTurnId", expectedID, "error", corpus)
			}
		}
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: translator.FormatErrorMessage(err)}
	}

	var resp struct {
		TurnID string `json:"turnId"`
	}
	_ = json.Unmarshal(raw, &resp)
	retID := strings.TrimSpace(resp.TurnID)
	if retID != "" && retID != expectedID {
		msg := fmt.Sprintf("codex turn/steer turnId mismatch (expected %s, got %s)", expectedID, retID)
		if c.logger != nil {
			c.logger.Warn("Codex turn/steer returned mismatched turnId", "threadId", entry.threadID, "expectedTurnId", expectedID, "returnedTurnId", retID)
		}
		return pluginapi.EngineTurnSteerResponse{Accepted: false, Message: msg}
	}
	return pluginapi.EngineTurnSteerResponse{Accepted: true}
}

// CancelTurn 按 turnId（回退 sessionId）触发活跃回合的 turn/interrupt，重复调用幂等安全。
func (c *SessionCoordinator) CancelTurn(body pluginapi.EngineTurnCancelBody) {
	if entry := c.findActiveTurn(body.TurnID, body.SessionID); entry != nil {
		entry.triggerInterrupt()
	}
}
