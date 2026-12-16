// engine_session.go 封装宿主 KV 适配、基于 acpkit 的会话建联（含 PreRegisterSession 回放防污染）、
// 模式/配置项/模型/思考档位有序下发与会话绑定持久化读写。
package acpruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type pluginKVStore struct {
	plugin *Plugin
}

func (s *pluginKVStore) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	h := s.plugin.Host()
	if h == nil {
		return nil, false, errors.New("host is not bound")
	}
	return h.Store().Get(ctx, key)
}

func (s *pluginKVStore) Set(ctx context.Context, key string, val any) error {
	h := s.plugin.Host()
	if h == nil {
		return errors.New("host is not bound")
	}
	return h.Store().Set(ctx, key, val)
}

func (s *pluginKVStore) Delete(ctx context.Context, key string) error {
	h := s.plugin.Host()
	if h == nil {
		return errors.New("host is not bound")
	}
	return h.Store().Delete(ctx, key)
}

// HostStoreAdapter 将 pluginsdk.Host.Store() 适配为 StoreBridge，供外部配额等扩展模块复用。
type HostStoreAdapter struct {
	host *pluginsdk.Host
}

// NewHostStoreAdapter 构造绑定到指定宿主的 KV 存储适配器。
func NewHostStoreAdapter(host *pluginsdk.Host) *HostStoreAdapter {
	return &HostStoreAdapter{host: host}
}

func (s *HostStoreAdapter) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if s.host == nil {
		return nil, false, errors.New("host is nil")
	}
	return s.host.Store().Get(ctx, key)
}

func (s *HostStoreAdapter) Set(ctx context.Context, key string, val any) error {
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

// IsModelRejectedErr 判断错误是否属于远端拒绝目标模型 ID。
func IsModelRejectedErr(err error) bool {
	if err == nil {
		return false
	}
	var mr *ModelRejectedError
	if errors.As(err, &mr) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return IsUnknownModelError(err.Error()) ||
		(strings.Contains(lower, "model") && (strings.Contains(lower, "not found") || strings.Contains(lower, "invalid") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "unavailable")))
}

type establishSessionParams struct {
	Engine       EngineSpec
	Hooks        EngineHooks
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

func establishSession(ctx context.Context, in establishSessionParams) (establishSessionOutcome, error) {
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
		EngineID:                in.Engine.ID,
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
		Dialect:                 in.Engine.Dialect,
		Timeout:                 20 * time.Second,
		IsFatalAuthErr: func(e error) bool {
			if acpkit.IsDirectoryNotTrustedError(e) {
				return true
			}
			if acpkit.ClassifyErrorWithDialect(e, 0, in.Engine.Dialect) == acpkit.ErrCatAuthRequired {
				return true
			}
			if in.Hooks.IsFatalAuthError != nil && in.Hooks.IsFatalAuthError(e) {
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
	Engine           EngineSpec
	Hooks            EngineHooks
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

func applySessionOptions(ctx context.Context, in applyOptionsInput) (applyOptionsOutcome, error) {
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

	mp, hasModePolicy := in.Engine.Dialect.(acpkit.ModePolicyDialect)
	if hasModePolicy && mp != nil && mp.ForbidsSetMode() {
		if in.Hooks.BuildPreModeConfigOptions != nil {
			preUpdates = append(preUpdates, in.Hooks.BuildPreModeConfigOptions(in.PermissionMode)...)
		}
	} else {
		hasModeSurface := (in.SessionRes != nil && in.SessionRes.Modes != nil &&
			(len(in.SessionRes.Modes.AvailableModes) > 0 || strings.TrimSpace(in.SessionRes.Modes.CurrentModeID) != "")) ||
			findConfigOptionID(cfgOpts, "mode") != ""
		if hasModeSurface {
			modeRes = acpkit.ResolveDesiredACPMode(in.SessionRes, acpkit.ResolveModeOptions{
				Dialect:                in.Engine.Dialect,
				PreferredDefaultModeID: in.PreferredDefMode,
				PermissionMode:         in.PermissionMode,
				ReadOnly:               in.ReadOnly,
			})
		}
		permLower := strings.ToLower(strings.TrimSpace(in.PermissionMode))
		forceDefaultOnAsk := in.Engine.ForceExplicitDefaultOnAsk && !in.ReadOnly && (permLower == "" || permLower == "ask")
		if forceDefaultOnAsk && modeRes.ModeID == "" {
			modeRes.ModeID = "default"
			modeRes.Changed = true
		}
		if modeRes.ModeID != "" && (modeRes.Changed || forceDefaultOnAsk) {
			if modeRes.ConfigID != "" {
				if forceDefaultOnAsk {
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
	if strings.EqualFold(wantModel, "default") && in.Engine.KeepsEverySession {
		wantModel = ""
	}
	effectiveModel := wantModel
	if wantModel != "" {
		modelOptID, curModel, hasModelOpt := findModelConfigOption(latest)
		needModelSet := !hasModelOpt || curModel != wantModel
		if needModelSet {
			targetOptID := modelOptID
			if !hasModelOpt {
				targetOptID = "model"
			}
			next, err := in.Conn.SessionSetConfigOption(ctx, in.SessionRes.SessionID, acpkit.NewSelectConfigValue(targetOptID, wantModel), 15*time.Second)
			if err != nil {
				mp, hasModelPolicy := in.Engine.Dialect.(acpkit.ModelPolicyDialect)
				forbidsLegacy := hasModelPolicy && mp != nil && mp.ForbidsSetModel()
				if !forbidsLegacy && in.Engine.Dialect.SupportsLegacySetModel(in.Conn.InitResult()) {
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

func (p *Plugin) loadSessionState(ctx context.Context, sessionID string, ss *pluginsdk.SessionKVClient) *acpkit.PersistedSessionState {
	if ss == nil {
		return nil
	}
	st, ok, err := p.sessionStore.Load(ctx, sessionID, ss)
	if err != nil || !ok || st.NativeSessionID == "" {
		return nil
	}
	if st.EngineID != "" && !strings.EqualFold(strings.TrimSpace(st.EngineID), p.cfg.Engine.ID) {
		return nil
	}
	return &st
}

func (p *Plugin) saveSessionState(sessionID string, ss *pluginsdk.SessionKVClient, st acpkit.PersistedSessionState) {
	if ss == nil || st.NativeSessionID == "" {
		return
	}
	if st.EngineID == "" {
		st.EngineID = p.cfg.Engine.ID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = p.sessionStore.Save(ctx, sessionID, ss, st)
}

func (p *Plugin) rememberSessionProfile(sessionID, profileKey string) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(profileKey) == "" {
		return
	}
	p.mu.Lock()
	p.sessionProfile[sessionID] = profileKey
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
