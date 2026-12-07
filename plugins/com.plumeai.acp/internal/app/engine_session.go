// engine_session.go 封装宿主受控能力桥接（stdio/store）、原生会话恢复/新建、
// 模式与配置项串行下发及会话绑定持久化。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type hostStdioAdapter struct {
	host *pluginsdk.Host
}

func newHostStdioAdapter(host *pluginsdk.Host) acp.StdioBridge {
	return &hostStdioAdapter{host: host}
}

func (a *hostStdioAdapter) Resolve(ctx context.Context, req pluginsdk.ProcessResolveRequest) (acp.ResolveResult, error) {
	if a.host == nil {
		return acp.ResolveResult{}, errors.New("host is nil")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return acp.ResolveResult{}, err
	}
	res, err := a.host.Capability(ctx, pluginapi.CapProcessStdio, "resolve", "", "", payload)
	if err != nil {
		return acp.ResolveResult{}, err
	}
	var out acp.ResolveResult
	if err := json.Unmarshal(res.Data, &out); err != nil {
		return acp.ResolveResult{}, err
	}
	return out, nil
}

func (a *hostStdioAdapter) Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	return a.host.ProcessStdio().Spawn(ctx, req)
}

func (a *hostStdioAdapter) SpawnWithSeeds(ctx context.Context, req pluginsdk.ProcessSpawnRequest, seeds []acp.TempDirSeedFile) (pluginsdk.ProcessSpawnResult, error) {
	if len(seeds) == 0 {
		return a.Spawn(ctx, req)
	}
	if a.host == nil {
		return pluginsdk.ProcessSpawnResult{}, errors.New("host is nil")
	}
	wire := struct {
		Binary           string                `json:"binary"`
		OverridePath     string                `json:"overridePath,omitempty"`
		Args             []string              `json:"args,omitempty"`
		CWD              string                `json:"cwd,omitempty"`
		CWDMode          string                `json:"cwdMode,omitempty"`
		Env              map[string]string     `json:"env,omitempty"`
		StripEnv         []string              `json:"stripEnv,omitempty"`
		SandboxMode      string                `json:"sandboxMode,omitempty"`
		AllowWriteDirs   []string              `json:"allowWriteDirs,omitempty"`
		TempDir          bool                  `json:"tempDir,omitempty"`
		TempDirEnvKey    string                `json:"tempDirEnvKey,omitempty"`
		TempDirSeedFiles []acp.TempDirSeedFile `json:"tempDirSeedFiles,omitempty"`
	}{
		Binary:           req.Binary,
		OverridePath:     req.OverridePath,
		Args:             req.Args,
		CWD:              req.CWD,
		CWDMode:          req.CWDMode,
		Env:              req.Env,
		StripEnv:         req.StripEnv,
		SandboxMode:      req.SandboxMode,
		AllowWriteDirs:   req.AllowWriteDirs,
		TempDir:          req.TempDir,
		TempDirEnvKey:    req.TempDirEnvKey,
		TempDirSeedFiles: seeds,
	}
	payload, err := json.Marshal(wire)
	if err != nil {
		return pluginsdk.ProcessSpawnResult{}, err
	}
	res, err := a.host.Capability(ctx, pluginapi.CapProcessStdio, "spawn", "", "", payload)
	if err != nil {
		return pluginsdk.ProcessSpawnResult{}, err
	}
	var out pluginsdk.ProcessSpawnResult
	if err := json.Unmarshal(res.Data, &out); err != nil {
		return pluginsdk.ProcessSpawnResult{}, err
	}
	return out, nil
}

func (a *hostStdioAdapter) Write(ctx context.Context, procID string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	return a.host.ProcessStdio().Write(ctx, procID, data)
}

func (a *hostStdioAdapter) CloseStdin(ctx context.Context, procID string) error {
	return a.host.ProcessStdio().CloseStdin(ctx, procID)
}

func (a *hostStdioAdapter) Kill(ctx context.Context, procID string, force bool) (pluginsdk.ProcessKillResult, error) {
	return a.host.ProcessStdio().Kill(ctx, procID, force)
}

func (a *hostStdioAdapter) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	return a.host.ProcessStdio().OnEvent(procID, fn)
}

type hostStoreAdapter struct {
	host *pluginsdk.Host
}

func newHostStoreAdapter(host *pluginsdk.Host) *hostStoreAdapter {
	return &hostStoreAdapter{host: host}
}

func (s *hostStoreAdapter) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	return s.host.Store().Get(ctx, key)
}

func (s *hostStoreAdapter) Set(ctx context.Context, key string, val any) error {
	return s.host.Store().Set(ctx, key, val)
}

func canReuseMCPServers(persisted *acp.PersistedSessionState, currentKeys []string, currentFP string) bool {
	if persisted == nil {
		return false
	}
	// agy 会在会话库持久化已接入的 MCP，仅当已记录 MCP 被移除或改 URL 时才强制换新会话，纯新增 MCP 允许继续复用上下文。
	if len(persisted.MCPServerKeys) > 0 {
		curSet := make(map[string]struct{}, len(currentKeys))
		for _, k := range currentKeys {
			curSet[k] = struct{}{}
		}
		for _, prev := range persisted.MCPServerKeys {
			if _, ok := curSet[prev]; !ok {
				return false
			}
		}
		return true
	}
	return persisted.MCPFingerprint == "" || persisted.MCPFingerprint == currentFP
}

func establishSession(
	ctx context.Context,
	conn *acp.Connection,
	persisted *acp.PersistedSessionState,
	sessCWD string,
	canonicalCWD string,
	mcpServers []acp.HTTPMCPServer,
	mcpKeys []string,
	mcpFP string,
	sysDelivery SystemPromptDelivery,
	resetSession bool,
) (acp.SessionNewResult, bool, error) {
	mcpOK := canReuseMCPServers(persisted, mcpKeys, mcpFP)
	canReuse := !resetSession && persisted != nil && !persisted.Poisoned &&
		persisted.NativeSessionID != "" && persisted.CanonicalCWD == canonicalCWD && mcpOK
	if canReuse {
		resumeParams := acp.SessionResumeParams{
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
			return acp.SessionNewResult{}, false, err
		}
		res, err = conn.SessionLoad(ctx, resumeParams, 20*time.Second)
		if err == nil {
			if res.SessionID == "" {
				res.SessionID = persisted.NativeSessionID
			}
			return res, false, nil
		}
		if ctx.Err() != nil || antigravity.IsUnauthorizedError(err) {
			return acp.SessionNewResult{}, false, err
		}
	}
	res, err := conn.SessionNew(ctx, acp.SessionNewParams{
		CWD:          sessCWD,
		MCPServers:   mcpServers,
		SystemPrompt: sysDelivery.V2Param,
		Meta:         sysDelivery.SessionMeta,
	}, 20*time.Second)
	return res, true, err
}

func applySessionOptions(
	ctx context.Context,
	conn *acp.Connection,
	sessRes *acp.SessionNewResult,
	readOnly bool,
	modelID string,
	thinkingEffort string,
) error {
	desiredMode := acp.ResolveDesiredACPMode(sessRes, readOnly)
	if desiredMode == "plan" || (sessRes.Modes != nil && sessRes.Modes.CurrentModeID != "" && sessRes.Modes.CurrentModeID != desiredMode) {
		if err := conn.SessionSetMode(ctx, sessRes.SessionID, desiredMode, 10*time.Second); err != nil {
			// 仅当目标为 plan 且 configOptions 中的 mode 项包含 plan 兜底时容忍 set_mode 不支持；default 模式失败不得吞错。
			if !(desiredMode == "plan" && hasModeConfigOption(sessRes.ConfigOptions, "plan")) {
				return err
			}
		}
	}
	updates := buildOrderedConfigUpdates(sessRes.ConfigOptions, desiredMode, modelID, thinkingEffort)
	if len(updates) > 0 {
		return conn.ApplyConfigOptionsOrdered(ctx, sessRes.SessionID, updates, 15*time.Second)
	}
	if len(sessRes.ConfigOptions) == 0 {
		var fallback []acp.ConfigOptionUpdate
		if m := strings.TrimSpace(modelID); m != "" {
			fallback = append(fallback, acp.ConfigOptionUpdate{ConfigID: "model", Value: m, Category: "model"})
		}
		if t := strings.TrimSpace(thinkingEffort); t != "" {
			fallback = append(fallback, acp.ConfigOptionUpdate{ConfigID: "thought_level", Value: t, Category: "thought_level"})
		}
		if len(fallback) > 0 {
			return conn.ApplyConfigOptionsOrdered(ctx, sessRes.SessionID, fallback, 15*time.Second)
		}
	}
	return nil
}

func hasModeConfigOption(opts []acp.ConfigOption, value string) bool {
	for _, opt := range opts {
		idLower := strings.ToLower(strings.TrimSpace(opt.ID))
		catLower := strings.ToLower(strings.TrimSpace(opt.Category))
		if idLower == "mode" || catLower == "mode" {
			return hasConfigOptionValue(opt.Options, value)
		}
	}
	return false
}

func buildOrderedConfigUpdates(opts []acp.ConfigOption, desiredMode, modelID, thinkingEffort string) []acp.ConfigOptionUpdate {
	if len(opts) == 0 {
		return nil
	}
	var out []acp.ConfigOptionUpdate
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
				out = append(out, acp.ConfigOptionUpdate{ConfigID: opt.ID, Value: desiredMode, Category: "mode"})
			}
		case idLower == "model" || catLower == "model":
			if wantModel != "" && opt.CurrentValue != wantModel {
				modelChanging = true
				out = append(out, acp.ConfigOptionUpdate{ConfigID: opt.ID, Value: wantModel, Category: "model"})
			}
		case idLower == "thought_level" || catLower == "thought_level" || idLower == "thinking" || catLower == "thinking":
			thinkConfigID = opt.ID
			if wantThink != "" && opt.CurrentValue != wantThink {
				thinkAdded = true
				out = append(out, acp.ConfigOptionUpdate{ConfigID: opt.ID, Value: wantThink, Category: "thought_level"})
			}
		}
	}
	// 切换模型时即使旧模型的 thought_level 恰好相等或尚未暴露，也追加 thought_level 交由 ApplyConfigOptionsOrdered 按新模型返回项校验下发。
	if modelChanging && wantThink != "" && !thinkAdded {
		out = append(out, acp.ConfigOptionUpdate{ConfigID: thinkConfigID, Value: wantThink, Category: "thought_level"})
	}
	return out
}

func hasConfigOptionValue(opts []acp.ConfigOptionValue, val string) bool {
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

func loadPersistedSession(ctx context.Context, ss *pluginsdk.SessionKVClient) *acp.PersistedSessionState {
	if ss == nil {
		return nil
	}
	raw, found, err := ss.Get(ctx, SessionKeyACPSession)
	if err != nil || !found || len(raw) == 0 {
		return nil
	}
	var st acp.PersistedSessionState
	if json.Unmarshal(raw, &st) != nil || st.NativeSessionID == "" {
		return nil
	}
	return &st
}

func savePersistedSession(ss *pluginsdk.SessionKVClient, st acp.PersistedSessionState) {
	if ss == nil || st.NativeSessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// 回合收尾持久化会话绑定，失败不影响已完成的回合输出。
	_ = ss.Set(ctx, SessionKeyACPSession, st)
}

func extractSecurityWarningText(req acp.PermissionRequest) string {
	for _, opt := range req.Options {
		if msg := extractSecurityWarningFromMeta(opt.Meta, 0); msg != "" {
			return msg
		}
	}
	if req.ToolCall != nil {
		if msg := extractSecurityWarningFromMeta(req.ToolCall.Meta, 0); msg != "" {
			return msg
		}
	}
	return extractSecurityWarningFromMeta(req.Meta, 0)
}

func extractSecurityWarningFromMeta(meta map[string]any, depth int) string {
	if depth > 4 || len(meta) == 0 {
		return ""
	}
	for k, v := range meta {
		lk := strings.ToLower(k)
		if lk == "agy.security.warning" || strings.Contains(lk, "security.warning") {
			if txt := formatWarningValue(v); txt != "" {
				return truncateRunes(antigravity.RedactVerificationTokens(txt), maxSecurityWarningRunes)
			}
		}
		if sub, ok := v.(map[string]any); ok {
			if txt := extractSecurityWarningFromMeta(sub, depth+1); txt != "" {
				return txt
			}
		}
	}
	return ""
}

func formatWarningValue(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if msg := strings.TrimSpace(strField(x, "message")); msg != "" {
			return msg
		}
		return strings.TrimSpace(strField(x, "title"))
	default:
		return ""
	}
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max-1]) + "…"
}

func findOptionByKind(opts []acp.PermissionOption, kinds ...string) (acp.PermissionOption, bool) {
	for _, want := range kinds {
		for _, opt := range opts {
			if strings.EqualFold(opt.Kind, want) || (want == "allow" && strings.HasPrefix(strings.ToLower(opt.Kind), "allow")) ||
				(want == "reject" && strings.HasPrefix(strings.ToLower(opt.Kind), "reject")) {
				return opt, true
			}
		}
	}
	return acp.PermissionOption{}, false
}

func riskLevelForReason(reason string) string {
	switch reason {
	case "security_warning", "sensitive_path", "path_outside_workspace", "execute_requires_approval":
		return "high"
	default:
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

func collectMCPServerNames(servers []pluginapi.EngineMCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	out := make([]string, 0, len(servers))
	for _, s := range servers {
		if name := strings.TrimSpace(s.Name); name != "" {
			out = append(out, name)
		}
	}
	return out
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

func persistedPeak(st *acp.PersistedSessionState, isFirstTurn bool) int {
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
