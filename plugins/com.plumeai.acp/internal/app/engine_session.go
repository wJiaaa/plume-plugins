// engine_session.go 封装宿主 KV 适配、基于 acpkit 的会话建联（resume -> load -> new）、
// 模式与有序配置项下发以及基于 enginekit.SessionBindingStore 的会话绑定读写。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// bridgeKVStore 将动态绑定的 HostStdioBridge 适配为 enginekit.KVStore，供 ModelCatalogCache 持久化模型目录。
type bridgeKVStore struct {
	bridge *enginekit.HostStdioBridge
}

func (s *bridgeKVStore) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	h := s.bridge.Host()
	if h == nil {
		return nil, false, errors.New("host is not bound")
	}
	return h.Store().Get(ctx, key)
}

func (s *bridgeKVStore) Set(ctx context.Context, key string, val any) error {
	h := s.bridge.Host()
	if h == nil {
		return errors.New("host is not bound")
	}
	return h.Store().Set(ctx, key, val)
}

func (s *bridgeKVStore) Delete(ctx context.Context, key string) error {
	h := s.bridge.Host()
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

func canReuseMCPServers(persisted *acpkit.PersistedSessionState, currentKeys []string, currentFP string) bool {
	if persisted == nil {
		return false
	}
	return acpkit.CanReuseMCPServers(persisted.MCPServerKeys, persisted.MCPFingerprint, currentKeys, currentFP)
}

func establishSession(
	ctx context.Context,
	conn *acpkit.Connection,
	persisted *acpkit.PersistedSessionState,
	sessCWD string,
	canonicalCWD string,
	mcpServers []acpkit.HTTPMCPServer,
	mcpKeys []string,
	mcpFP string,
	sysDelivery acpkit.SystemPromptDelivery,
	resetSession bool,
) (acpkit.SessionNewResult, bool, error) {
	// 当服务端宣告标准 sessionCapabilities.resume / load 时直接委托 acpkit.EstablishSession 状态机；
	// 对旧版 v1 服务端（initialize 省略 sessionCapabilities）保留平滑 resume -> load -> new 兼容。
	if conn.SupportsSessionResume() || conn.SupportsSessionLoad() || conn.ProtocolVersion() >= 2 {
		est, err := acpkit.EstablishSession(ctx, conn, acpkit.EstablishSessionInput{
			CWD:            sessCWD,
			MCPServers:     mcpServers,
			MCPServerKeys:  mcpKeys,
			MCPFingerprint: mcpFP,
			SystemPrompt:   sysDelivery.V2Param,
			Meta:           sysDelivery.SessionMeta,
			PrevState:      persisted,
			ResetSession:   resetSession,
			Timeout:        20 * time.Second,
			IsFatalAuthErr: func(e error) bool { return antigravity.IsUnauthorizedError(e) },
		})
		if err != nil {
			return acpkit.SessionNewResult{}, false, err
		}
		return est.Session, est.Action == "created", nil
	}

	mcpOK := canReuseMCPServers(persisted, mcpKeys, mcpFP)
	canReuse := !resetSession && persisted != nil && !persisted.Poisoned &&
		persisted.NativeSessionID != "" && persisted.CanonicalCWD == canonicalCWD && mcpOK
	if canReuse {
		resumeParams := acpkit.SessionResumeParams{
			SessionID:    persisted.NativeSessionID,
			CWD:          sessCWD,
			MCPServers:   mcpServers,
			SystemPrompt: sysDelivery.V2Param,
			Meta:         sysDelivery.SessionMeta,
		}
		res, err := conn.SessionResume(ctx, resumeParams, 20*time.Second)
		if err == nil {
			if res.SessionID == "" {
				res.SessionID = persisted.NativeSessionID
			}
			return res, false, nil
		}
		if ctx.Err() != nil || antigravity.IsUnauthorizedError(err) {
			return acpkit.SessionNewResult{}, false, err
		}
		res, err = conn.SessionLoad(ctx, resumeParams, 20*time.Second)
		if err == nil {
			if res.SessionID == "" {
				res.SessionID = persisted.NativeSessionID
			}
			return res, false, nil
		}
		if ctx.Err() != nil || antigravity.IsUnauthorizedError(err) {
			return acpkit.SessionNewResult{}, false, err
		}
	}
	res, err := conn.SessionNew(ctx, acpkit.SessionNewParams{
		CWD:          sessCWD,
		MCPServers:   mcpServers,
		SystemPrompt: sysDelivery.V2Param,
		Meta:         sysDelivery.SessionMeta,
	}, 20*time.Second)
	return res, true, err
}

type orderedConfigUpdate struct {
	ConfigID string
	Value    string
	Category string
}

func applySessionOptions(
	ctx context.Context,
	conn *acpkit.Connection,
	sessRes *acpkit.SessionNewResult,
	readOnly bool,
	modelID string,
	thinkingEffort string,
) error {
	desiredMode := acpkit.ResolveDesiredACPMode(sessRes, readOnly)
	if desiredMode == "plan" || (sessRes.Modes != nil && sessRes.Modes.CurrentModeID != "" && sessRes.Modes.CurrentModeID != desiredMode) {
		if err := conn.SessionSetMode(ctx, sessRes.SessionID, desiredMode, 10*time.Second); err != nil {
			// 仅当目标为 plan 且 configOptions 中的 mode 项包含 plan 兜底时容忍 set_mode 不支持；default 模式失败不得吞错。
			if !(desiredMode == "plan" && hasModeConfigOption(sessRes.ConfigOptions, "plan")) {
				return err
			}
		}
	}
	updates := buildOrderedConfigUpdates(sessRes.ConfigOptions, desiredMode, modelID, thinkingEffort)
	if len(updates) == 0 && len(sessRes.ConfigOptions) == 0 {
		if m := strings.TrimSpace(modelID); m != "" {
			updates = append(updates, orderedConfigUpdate{ConfigID: "model", Value: m, Category: "model"})
		}
		if t := strings.TrimSpace(thinkingEffort); t != "" {
			updates = append(updates, orderedConfigUpdate{ConfigID: "thought_level", Value: t, Category: "thought_level"})
		}
	}
	if len(updates) == 0 {
		return nil
	}

	var preUpdates, thinkUpdates []acpkit.ConfigOptionUpdate
	for _, u := range updates {
		cu := acpkit.ConfigOptionUpdate{ConfigID: u.ConfigID, Value: u.Value}
		if u.Category == "thought_level" {
			thinkUpdates = append(thinkUpdates, cu)
		} else {
			preUpdates = append(preUpdates, cu)
		}
	}
	latest := sessRes.ConfigOptions
	if len(preUpdates) > 0 {
		next, err := conn.ApplyConfigOptionsOrdered(ctx, sessRes.SessionID, preUpdates, latest, 15*time.Second)
		if err != nil {
			return err
		}
		latest = next
	}
	if len(thinkUpdates) > 0 {
		filtered := filterApplicableThinkingUpdates(thinkUpdates, latest)
		if len(filtered) > 0 {
			if _, err := conn.ApplyConfigOptionsOrdered(ctx, sessRes.SessionID, filtered, latest, 15*time.Second); err != nil {
				return err
			}
		}
	}
	return nil
}

func filterApplicableThinkingUpdates(updates []acpkit.ConfigOptionUpdate, latest []acpkit.ConfigOption) []acpkit.ConfigOptionUpdate {
	if len(latest) == 0 {
		return updates
	}
	var thinkOpt *acpkit.ConfigOption
	for i := range latest {
		idLower := strings.ToLower(strings.TrimSpace(latest[i].ID))
		catLower := strings.ToLower(strings.TrimSpace(latest[i].Category))
		if idLower == "thought_level" || catLower == "thought_level" || idLower == "thinking" || catLower == "thinking" {
			thinkOpt = &latest[i]
			break
		}
	}
	if thinkOpt == nil {
		return updates
	}
	out := make([]acpkit.ConfigOptionUpdate, 0, len(updates))
	for _, u := range updates {
		if hasConfigOptionValue(thinkOpt.Options, u.Value) {
			u.ConfigID = thinkOpt.ID
			out = append(out, u)
		}
	}
	return out
}

func hasModeConfigOption(opts []acpkit.ConfigOption, value string) bool {
	for _, opt := range opts {
		idLower := strings.ToLower(strings.TrimSpace(opt.ID))
		catLower := strings.ToLower(strings.TrimSpace(opt.Category))
		if idLower == "mode" || catLower == "mode" {
			return hasConfigOptionValue(opt.Options, value)
		}
	}
	return false
}

func buildOrderedConfigUpdates(opts []acpkit.ConfigOption, desiredMode, modelID, thinkingEffort string) []orderedConfigUpdate {
	if len(opts) == 0 {
		return nil
	}
	var out []orderedConfigUpdate
	wantModel := strings.TrimSpace(modelID)
	wantThink := strings.TrimSpace(thinkingEffort)
	modelChanging := false
	thinkAdded := false
	thinkConfigID := "thought_level"
	for _, opt := range opts {
		idLower := strings.ToLower(strings.TrimSpace(opt.ID))
		catLower := strings.ToLower(strings.TrimSpace(opt.Category))
		switch {
		case idLower == "mode" || catLower == "mode":
			if desiredMode != "" && opt.CurrentValue != desiredMode && hasConfigOptionValue(opt.Options, desiredMode) {
				out = append(out, orderedConfigUpdate{ConfigID: opt.ID, Value: desiredMode, Category: "mode"})
			}
		case idLower == "model" || catLower == "model":
			if wantModel != "" && opt.CurrentValue != wantModel {
				modelChanging = true
				out = append(out, orderedConfigUpdate{ConfigID: opt.ID, Value: wantModel, Category: "model"})
			}
		case idLower == "thought_level" || catLower == "thought_level" || idLower == "thinking" || catLower == "thinking":
			thinkConfigID = opt.ID
			if wantThink != "" && opt.CurrentValue != wantThink {
				thinkAdded = true
				out = append(out, orderedConfigUpdate{ConfigID: opt.ID, Value: wantThink, Category: "thought_level"})
			}
		}
	}
	if modelChanging && wantThink != "" && !thinkAdded {
		out = append(out, orderedConfigUpdate{ConfigID: thinkConfigID, Value: wantThink, Category: "thought_level"})
	}
	return out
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
	return &st
}

func (p *Plugin) saveSessionState(sessionID string, ss *pluginsdk.SessionKVClient, st acpkit.PersistedSessionState) {
	if ss == nil || st.NativeSessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 回合收尾持久化会话绑定，失败不影响已完成的回合输出。
	_ = p.sessionStore.Save(ctx, sessionID, ss, st)
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max-1]) + "…"
}

func findOptionByKind(opts []acpkit.PermissionOption, kinds ...string) (acpkit.PermissionOption, bool) {
	for _, want := range kinds {
		for _, opt := range opts {
			if strings.EqualFold(opt.Kind, want) || (want == "allow" && strings.HasPrefix(strings.ToLower(opt.Kind), "allow")) ||
				(want == "reject" && strings.HasPrefix(strings.ToLower(opt.Kind), "reject")) {
				return opt, true
			}
		}
	}
	return acpkit.PermissionOption{}, false
}

func riskLevelForReason(reason string) string {
	switch reason {
	case "security_warning", "sensitive_path", "path_outside_workspace", "execute_requires_approval":
		return "high"
	default:
		if strings.Contains(strings.ToLower(reason), "sensitive") ||
			strings.Contains(strings.ToLower(reason), "outside workspace") ||
			strings.Contains(strings.ToLower(reason), "command execution") {
			return "high"
		}
		return "medium"
	}
}

func containsExact(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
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
