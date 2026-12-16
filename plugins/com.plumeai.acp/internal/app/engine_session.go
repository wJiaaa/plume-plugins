// engine_session.go 封装宿主 KV 适配、基于 acpkit 的多引擎会话建联（含 PreRegisterSession 回放防污染）、
// 模式/Autopilot/模型/思考配置有序下发（模型被拒保留既有 NativeSessionID）与按 engineID 隔离的会话绑定读写。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// pluginKVStore 将动态绑定的宿主 Store 适配为 enginekit.KVStore，供各引擎 ModelCatalogCache 持久化目录。
type pluginKVStore struct {
	plugin *Plugin
}

func (s *pluginKVStore) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	h := s.plugin.boundHost()
	if h == nil {
		return nil, false, errors.New("host is not bound")
	}
	return h.Store().Get(ctx, key)
}

func (s *pluginKVStore) Set(ctx context.Context, key string, val any) error {
	h := s.plugin.boundHost()
	if h == nil {
		return errors.New("host is not bound")
	}
	return h.Store().Set(ctx, key, val)
}

func (s *pluginKVStore) Delete(ctx context.Context, key string) error {
	h := s.plugin.boundHost()
	if h == nil {
		return errors.New("host is not bound")
	}
	return h.Store().Delete(ctx, key)
}

type hostStoreAdapter struct {
	host *pluginsdk.Host
}

func newHostStoreAdapter(host *pluginsdk.Host) *hostStoreAdapter {
	return &hostStoreAdapter{host: host}
}

func (s *hostStoreAdapter) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if s.host == nil {
		return nil, false, errors.New("host is nil")
	}
	return s.host.Store().Get(ctx, key)
}

func (s *hostStoreAdapter) Set(ctx context.Context, key string, val any) error {
	if s.host == nil {
		return errors.New("host is nil")
	}
	return s.host.Store().Set(ctx, key, val)
}

// ModelRejectedError 表示远端仅因目标 modelId 被拒绝而失败，调用方须保留既有 NativeSessionID 且不得标 Poisoned。
type ModelRejectedError struct {
	ModelID string
	Err     error
}

func (e *ModelRejectedError) Error() string {
	return fmt.Sprintf("model %q not found or rejected by ACP agent: %v", e.ModelID, e.Err)
}

func (e *ModelRejectedError) Unwrap() error { return e.Err }

func isModelRejectedErr(err error) bool {
	if err == nil {
		return false
	}
	var mr *ModelRejectedError
	if errors.As(err, &mr) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return antigravity.IsUnknownModelError(err.Error()) ||
		(strings.Contains(lower, "model") && (strings.Contains(lower, "not found") || strings.Contains(lower, "invalid") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "unavailable")))
}

type establishSessionParams struct {
	Preset       presets.Preset
	Pool         *acpkit.SharedServerPool
	ProfileKey   string
	Conn         *acpkit.Connection
	Handlers     acpkit.SessionHandlers
	LaunchFP     string
	Persisted    *acpkit.PersistedSessionState
	SessionCWD   string
	ExtraRoots   []string
	HostMCP      []pluginapi.EngineMCPServer
	SelfExec     string
	SysDelivery  acpkit.SystemPromptDelivery
	ResetSession bool
	OnReplaying  func(replaying bool)
}

type establishSessionOutcome struct {
	Result        acpkit.EstablishSessionResult
	Unregister    func()
	PreRegistered bool
}

func establishSessionForPreset(ctx context.Context, in establishSessionParams) (establishSessionOutcome, error) {
	mcpKeys := acpkit.CollectMCPServerKeys(in.HostMCP)
	mcpFP := acpkit.ComputeMCPFingerprint(in.HostMCP)

	var (
		preUnreg   func()
		preRegSess string
	)
	onBeforeRecovery := func(nativeID string) func() {
		if in.OnReplaying != nil {
			in.OnReplaying(true)
		}
		if in.Pool == nil || strings.TrimSpace(nativeID) == "" {
			return func() {
				if in.OnReplaying != nil {
					in.OnReplaying(false)
				}
			}
		}
		unreg, setPhase, err := in.Pool.PreRegisterSession(in.ProfileKey, nativeID, in.Handlers, acpkit.SessionPhaseReplaying)
		if err != nil {
			return func() {
				if in.OnReplaying != nil {
					in.OnReplaying(false)
				}
			}
		}
		preUnreg = unreg
		preRegSess = nativeID
		return func() {
			if setPhase != nil {
				setPhase(acpkit.SessionPhaseLive)
			}
			if in.OnReplaying != nil {
				in.OnReplaying(false)
			}
		}
	}

	est, err := acpkit.EstablishSession(ctx, in.Conn, acpkit.EstablishSessionInput{
		EngineID:                in.Preset.ID,
		LaunchConfigFingerprint: in.LaunchFP,
		CWD:                     in.SessionCWD,
		AdditionalDirectories:   in.ExtraRoots,
		HostMCPServers:          in.HostMCP,
		SelfExecutable:          in.SelfExec,
		MCPServerKeys:           mcpKeys,
		MCPFingerprint:          mcpFP,
		SystemPrompt:            in.SysDelivery.V2Param,
		Meta:                    in.SysDelivery.SessionMeta,
		PrevState:               in.Persisted,
		ResetSession:            in.ResetSession,
		Dialect:                 in.Preset.Dialect,
		Timeout:                 20 * time.Second,
		DisableAutoAuthenticate: in.Preset.DisableAutoAuthenticate,
		IsFatalAuthErr: func(e error) bool {
			if acpkit.IsDirectoryNotTrustedError(e) {
				return true
			}
			cat := acpkit.ClassifyErrorWithDialect(e, 0, in.Preset.Dialect)
			if cat == acpkit.ErrCatAuthRequired {
				return true
			}
			if in.Preset.ID == presets.EngineAntigravity && antigravity.IsUnauthorizedError(e) {
				return true
			}
			return false
		},
		OnBeforeRecovery: onBeforeRecovery,
	})
	if err != nil {
		if preUnreg != nil {
			preUnreg()
		}
		return establishSessionOutcome{}, err
	}
	if preUnreg != nil && preRegSess != est.Session.SessionID {
		// 恢复失败回落 session/new 产生了新原生会话，先注销旧预注册句柄。
		preUnreg()
		preUnreg = nil
		preRegSess = ""
	}
	if preUnreg != nil {
		return establishSessionOutcome{
			Result:        est,
			Unregister:    preUnreg,
			PreRegistered: true,
		}, nil
	}
	return establishSessionOutcome{Result: est}, nil
}

type applyOptionsInput struct {
	Preset           presets.Preset
	Conn             *acpkit.Connection
	SessionRes       *acpkit.SessionNewResult
	LatestConfigOpts []acpkit.ConfigOption
	LatestModeID     string
	PreferredDefMode string
	PermissionMode   string
	ReadOnly         bool
	ModelID          string
	ThinkingEffort   string
}

type applyOptionsOutcome struct {
	ModeResult       acpkit.DesiredModeResult
	EffectiveModelID string
}

// applySessionOptionsForPreset 按方言规则下发模式/Autopilot、模型与思考档位：
// - Kiro 严禁调 ResolveDesiredACPMode/set_mode，改为显式下发 autopilot: on|off；
// - Qwen 严禁调 session/set_model，固定走 set_config_option("model")，且 ask 档必显式发 "default"；
// - 思考档位兼容 thought_level/thinking/effort/effortLevel/reasoning_effort，且空值绝不盲发 "off"；
// - 仅因目标 modelId 被拒时返回 *ModelRejectedError，便于调用方保留既有 NativeSessionID。
func applySessionOptionsForPreset(ctx context.Context, in applyOptionsInput) (applyOptionsOutcome, error) {
	cfgOpts := acpkit.MergeConfigOptions(in.SessionRes.ConfigOptions, in.LatestConfigOpts)
	if in.Conn != nil {
		cfgOpts = in.Conn.MergeSessionConfigSnapshot(in.SessionRes.SessionID, cfgOpts)
	}
	if modeID := strings.TrimSpace(in.LatestModeID); modeID != "" {
		cfgOpts = acpkit.ApplyModeUpdateToConfigOptions(cfgOpts, modeID)
	}

	var (
		modeRes    acpkit.DesiredModeResult
		preUpdates []acpkit.ConfigOptionSetValue
	)

	if in.Preset.DisableSetMode {
		// Kiro：mode 是 Agent 选单且切 mode 会重置模型，改走显式 autopilot 配置项。
		preUpdates = append(preUpdates, presets.KiroAutopilotConfigOption(in.PermissionMode))
	} else {
		hasModeSurface := (in.SessionRes != nil && in.SessionRes.Modes != nil &&
			(len(in.SessionRes.Modes.AvailableModes) > 0 || strings.TrimSpace(in.SessionRes.Modes.CurrentModeID) != "")) ||
			findConfigOptionID(cfgOpts, "mode") != ""
		if hasModeSurface {
			modeRes = acpkit.ResolveDesiredACPMode(in.SessionRes, acpkit.ResolveModeOptions{
				Dialect:                in.Preset.Dialect,
				PreferredDefaultModeID: in.PreferredDefMode,
				PermissionMode:         in.PermissionMode,
				ReadOnly:               in.ReadOnly,
			})
		}
		permLower := strings.ToLower(strings.TrimSpace(in.PermissionMode))
		forceDefaultOnAsk := in.Preset.ForceExplicitDefaultOnAsk && !in.ReadOnly && (permLower == "" || permLower == "ask")
		if forceDefaultOnAsk && modeRes.ModeID == "" {
			modeRes.ModeID = "default"
			modeRes.Changed = true
		}
		if modeRes.ModeID != "" && (modeRes.Changed || forceDefaultOnAsk) {
			if modeRes.ConfigID != "" {
				if forceDefaultOnAsk {
					// Qwen ask/空权限模式须跳过 PlanOrderedConfigUpdates 去重，显式直发一次 default 防止 CLI 沿用本地默认放行态。
					next, err := in.Conn.SessionSetConfigOption(ctx, in.SessionRes.SessionID, acpkit.NewSelectConfigValue(modeRes.ConfigID, modeRes.ModeID), 15*time.Second)
					if err != nil {
						return applyOptionsOutcome{ModeResult: modeRes}, err
					}
					if len(next) > 0 {
						cfgOpts = acpkit.MergeConfigOptions(cfgOpts, next)
					}
				} else {
					preUpdates = append(preUpdates, acpkit.NewSelectConfigValue(modeRes.ConfigID, modeRes.ModeID))
				}
			} else if err := in.Conn.SessionSetMode(ctx, in.SessionRes.SessionID, modeRes.ModeID, 10*time.Second); err != nil {
				if !(modeRes.PlanActive && hasModeConfigOption(cfgOpts, modeRes.ModeID)) {
					return applyOptionsOutcome{ModeResult: modeRes}, err
				}
				if modeOptID := findConfigOptionID(cfgOpts, "mode"); modeOptID != "" {
					preUpdates = append(preUpdates, acpkit.NewSelectConfigValue(modeOptID, modeRes.ModeID))
				}
			}
		}
	}

	latest := cfgOpts
	if len(preUpdates) > 0 {
		next, err := in.Conn.ApplyConfigOptionsOrdered(ctx, in.SessionRes.SessionID, preUpdates, latest, 15*time.Second)
		if err != nil {
			return applyOptionsOutcome{ModeResult: modeRes}, err
		}
		if len(next) > 0 {
			latest = next
		}
	}

	wantModel := strings.TrimSpace(in.ModelID)
	// gemini / qwen 等 keepsEverySession 槽位使用合成 "default" 占位模型时，归一为 "" 走 CLI 默认模型，绝不发 set_model/set_config_option。
	if strings.EqualFold(wantModel, "default") && in.Preset.KeepsEverySession {
		wantModel = ""
	}
	effectiveModel := wantModel
	if wantModel != "" {
		modelOptID, curModel, hasModelOpt := findModelConfigOption(latest)
		needModelSet := !hasModelOpt || curModel != wantModel
		if needModelSet {
			if hasModelOpt {
				next, err := in.Conn.SessionSetConfigOption(ctx, in.SessionRes.SessionID, acpkit.NewSelectConfigValue(modelOptID, wantModel), 15*time.Second)
				if err != nil {
					if !in.Preset.DisableLegacySetModel && in.Preset.Dialect.SupportsLegacySetModel(in.Conn.InitResult()) {
						if lerr := in.Conn.SessionSetModel(ctx, in.SessionRes.SessionID, wantModel, 10*time.Second); lerr != nil {
							return applyOptionsOutcome{ModeResult: modeRes}, &ModelRejectedError{ModelID: wantModel, Err: err}
						}
					} else {
						return applyOptionsOutcome{ModeResult: modeRes}, &ModelRejectedError{ModelID: wantModel, Err: err}
					}
				} else if len(next) > 0 {
					latest = next
				}
			} else {
				// 远端尚未下发 model configOption（例如部分 CLI 默认用 "model" ID 或延迟推送）。
				next, err := in.Conn.SessionSetConfigOption(ctx, in.SessionRes.SessionID, acpkit.NewSelectConfigValue("model", wantModel), 15*time.Second)
				if err != nil {
					if !in.Preset.DisableLegacySetModel && in.Preset.Dialect.SupportsLegacySetModel(in.Conn.InitResult()) {
						if lerr := in.Conn.SessionSetModel(ctx, in.SessionRes.SessionID, wantModel, 10*time.Second); lerr != nil {
							return applyOptionsOutcome{ModeResult: modeRes}, &ModelRejectedError{ModelID: wantModel, Err: err}
						}
					} else {
						return applyOptionsOutcome{ModeResult: modeRes}, &ModelRejectedError{ModelID: wantModel, Err: err}
					}
				} else if len(next) > 0 {
					latest = next
				}
			}
		}
	}

	// 切模型后与连接侧最新异步 config_option_update 合并，再经 ReconcileThinkingUpdateAfterModelChange 重算思考档位（off 绝不误升 low）。
	if in.Conn != nil {
		latest = in.Conn.MergeSessionConfigSnapshot(in.SessionRes.SessionID, latest)
	}
	wantThink := strings.TrimSpace(in.ThinkingEffort)
	if wantThink != "" && len(latest) > 0 {
		if thinkOpt := findThinkingConfigOption(latest); thinkOpt != nil {
			reconciled, ok := acpkit.ReconcileThinkingUpdateAfterModelChange(latest, acpkit.NewSelectConfigValue(thinkOpt.ConfigID, wantThink))
			if ok && !thinkingOptionMatchesCurrent(*thinkOpt, reconciled) {
				if _, err := in.Conn.SessionSetConfigOption(ctx, in.SessionRes.SessionID, reconciled, 15*time.Second); err != nil {
					return applyOptionsOutcome{ModeResult: modeRes, EffectiveModelID: effectiveModel}, err
				}
			}
		}
	}

	return applyOptionsOutcome{
		ModeResult:       modeRes,
		EffectiveModelID: effectiveModel,
	}, nil
}

func findModelConfigOption(opts []acpkit.ConfigOption) (configID, currentValue string, found bool) {
	for _, opt := range opts {
		idLower := strings.ToLower(strings.TrimSpace(opt.ConfigID))
		catLower := strings.ToLower(strings.TrimSpace(opt.Category))
		if idLower == "model" || catLower == "model" {
			return opt.ConfigID, strings.TrimSpace(opt.CurrentValue), true
		}
	}
	return "", "", false
}

func findConfigOptionID(opts []acpkit.ConfigOption, target string) string {
	for _, opt := range opts {
		idLower := strings.ToLower(strings.TrimSpace(opt.ConfigID))
		catLower := strings.ToLower(strings.TrimSpace(opt.Category))
		if idLower == target || catLower == target {
			return opt.ConfigID
		}
	}
	return ""
}

func hasModeConfigOption(opts []acpkit.ConfigOption, value string) bool {
	for _, opt := range opts {
		idLower := strings.ToLower(strings.TrimSpace(opt.ConfigID))
		catLower := strings.ToLower(strings.TrimSpace(opt.Category))
		if idLower == "mode" || catLower == "mode" {
			return hasConfigOptionValue(opt.Options, value)
		}
	}
	return false
}

func findThinkingConfigOption(opts []acpkit.ConfigOption) *acpkit.ConfigOption {
	for i := range opts {
		idLower := strings.ToLower(strings.TrimSpace(opts[i].ConfigID))
		catLower := strings.ToLower(strings.TrimSpace(opts[i].Category))
		switch {
		case idLower == "thought_level", catLower == "thought_level",
			idLower == "thinking", catLower == "thinking",
			idLower == "effort", catLower == "effort",
			idLower == "effortlevel", idLower == "effort_level", catLower == "effort_level",
			idLower == "reasoning_effort", catLower == "reasoning_effort":
			return &opts[i]
		}
	}
	return nil
}

func thinkingOptionMatchesCurrent(opt acpkit.ConfigOption, upd acpkit.ConfigOptionSetValue) bool {
	if opt.IsBoolean() && upd.BoolValue != nil {
		if opt.CurrentBool != nil {
			return *opt.CurrentBool == *upd.BoolValue
		}
		cur := strings.ToLower(strings.TrimSpace(opt.CurrentValue))
		return (cur == "true" || cur == "1") == *upd.BoolValue
	}
	return strings.TrimSpace(opt.CurrentValue) == strings.TrimSpace(upd.Value)
}

func hasConfigOptionValue(opts []acpkit.ConfigOptionValue, val string) bool {
	if len(opts) == 0 {
		return true
	}
	for _, o := range opts {
		if o.Value == val {
			return true
		}
	}
	return false
}

func (p *Plugin) loadSessionState(ctx context.Context, engineID, sessionID string, ss *pluginsdk.SessionKVClient) *acpkit.PersistedSessionState {
	if ss == nil {
		return nil
	}
	store := p.sessionStoreFor(engineID)
	st, ok, err := store.Load(ctx, sessionID, ss)
	if err != nil || !ok || st.NativeSessionID == "" {
		return nil
	}
	// 防止跨引擎复用旧会话：旧版空 EngineID 仅归属 antigravity。
	eid := strings.ToLower(strings.TrimSpace(engineID))
	if eid == "" {
		eid = presets.EngineAntigravity
	}
	savedEngine := strings.ToLower(strings.TrimSpace(st.EngineID))
	if savedEngine == "" {
		savedEngine = presets.EngineAntigravity
	}
	if savedEngine != eid {
		return nil
	}
	return &st
}

func (p *Plugin) saveSessionState(engineID, sessionID string, ss *pluginsdk.SessionKVClient, st acpkit.PersistedSessionState) {
	if ss == nil || st.NativeSessionID == "" {
		return
	}
	if st.EngineID == "" {
		st.EngineID = engineID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 回合收尾持久化会话绑定，失败不影响已完成的回合输出。
	_ = p.sessionStoreFor(engineID).Save(ctx, sessionID, ss, st)
}

func (p *Plugin) rememberSessionProfile(engineID, sessionID, profileKey string) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(profileKey) == "" {
		return
	}
	p.mu.Lock()
	es := p.engineState(engineID)
	es.sessionProfile[sessionID] = profileKey
	p.mu.Unlock()
}

func (p *Plugin) registerActiveTurn(rec *activeTurnRecord) {
	p.mu.Lock()
	p.activeTurns[rec.turnID] = rec
	p.mu.Unlock()
}

func (p *Plugin) unregisterActiveTurn(turnID string) {
	p.mu.Lock()
	delete(p.activeTurns, turnID)
	p.mu.Unlock()
}

func (r *activeTurnRecord) wasCancelled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cancelRequested
}

func leadingSlashCommandName(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return ""
	}
	rest := trimmed[1:]
	if end := strings.IndexAny(rest, " \t\r\n"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

func persistedPeak(st *acpkit.PersistedSessionState, isFirstTurn bool) int {
	if st == nil || isFirstTurn {
		return 0
	}
	return st.PeakContextTokens
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
