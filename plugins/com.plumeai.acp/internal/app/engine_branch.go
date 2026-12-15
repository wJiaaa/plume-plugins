// engine_branch.go 实现基于标准 ACP session/fork 的多引擎会话分叉编排：
// 校验预设与服务端 fork 能力、严格校验末轮无损分叉边界并透传 ExtraRoots 与三档 MCP 装配。
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const forkSessionRPCTimeout = 10 * time.Second

// ForkSessionInput 描述一次原生 ACP 会话分叉所需的全部参数。
type ForkSessionInput struct {
	EngineID        string
	SourceSessionID string
	TargetSessionID string
	CWD             string
	ExtraRoots      []string
	KeepTurns       int
	MCPServers      []pluginapi.EngineMCPServer
}

// ForkSession 经标准 ACP `session/fork` 从源会话分叉出独立新原生会话并写入对应引擎的目标会话存储。
// 标准 ACP session/fork 仅支持克隆完整会话；若 keepTurns 小于源会话已完成轮数则显式拒绝，交由宿主回落 Briefing。
func (p *Plugin) ForkSession(ctx context.Context, host *pluginsdk.Host, in ForkSessionInput) (acpkit.PersistedSessionState, error) {
	if host == nil {
		return acpkit.PersistedSessionState{}, errors.New("host unavailable for fork")
	}
	p.bindHost(host)
	preset, err := resolvePresetForRequest(in.EngineID)
	if err != nil {
		return acpkit.PersistedSessionState{}, err
	}
	if !preset.SupportsFork {
		return acpkit.PersistedSessionState{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			fmt.Sprintf("%s does not support session/fork", preset.DisplayName),
		)
	}

	srcID := strings.TrimSpace(in.SourceSessionID)
	dstID := strings.TrimSpace(in.TargetSessionID)
	if srcID == "" || dstID == "" || srcID == dstID {
		return acpkit.PersistedSessionState{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "sourceSessionId and targetSessionId are required and must differ")
	}

	srcStore := host.SessionStore(srcID)
	dstStore := host.SessionStore(dstID)
	srcState := p.loadSessionState(ctx, preset.ID, srcID, srcStore)
	if srcState == nil || srcState.Poisoned || strings.TrimSpace(srcState.NativeSessionID) == "" {
		return acpkit.PersistedSessionState{}, errors.New(msgForkMissingSession(preset.DisplayName))
	}
	if in.KeepTurns > 0 && srcState.CompletedTurns > 0 && in.KeepTurns < srcState.CompletedTurns {
		return acpkit.PersistedSessionState{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			msgForkMidTurnUnsupported(preset.DisplayName, srcState.CompletedTurns, in.KeepTurns),
		)
	}

	settings := p.getSettings(ctx, host)
	overridePath := settings.OverridePathFor(preset.ID)
	cli, err := p.checkCLIVersionFor(ctx, host, preset, overridePath, false)
	if err != nil {
		return acpkit.PersistedSessionState{}, err
	}
	if !cli.Found || !cli.Supported {
		return acpkit.PersistedSessionState{}, errors.New(cli.Error)
	}
	pool, err := p.ensurePoolFor(preset)
	if err != nil {
		return acpkit.PersistedSessionState{}, err
	}

	canonicalCWD := CanonicalizeWorkspaceCWD(in.CWD)
	if canonicalCWD == "" {
		canonicalCWD = srcState.CanonicalCWD
	}
	extraRoots := NormalizeExtraRoots(canonicalCWD, in.ExtraRoots)
	if len(extraRoots) == 0 {
		extraRoots = srcState.AdditionalDirectories
	}
	launchFP := preset.LaunchConfigFingerprint(cli.Fingerprint, overridePath)
	profileKey := BuildProfileKey(preset.ID, launchFP, canonicalCWD, extraRoots)

	entry, err := pool.Acquire(ctx, profileKey, preset.BuildProcessSpec(overridePath, canonicalCWD))
	if err != nil {
		return acpkit.PersistedSessionState{}, err
	}
	if !entry.Conn.SupportsSessionFork() {
		return acpkit.PersistedSessionState{}, pluginapi.NewError(pluginapi.CodeUnsupported, msgForkNotAdvertised(preset.DisplayName))
	}

	sessCWD := canonicalCWD
	if sessCWD == "" {
		sessCWD = entry.TempDir
	}
	assembledMCP, mcpRes, mcpErr := acpkit.BuildSessionMCPServers(entry.Conn, in.MCPServers, p.selfExecutable())
	if mcpErr != nil {
		return acpkit.PersistedSessionState{}, mcpErr
	}

	endSetup, err := pool.BeginSessionSetup(profileKey)
	if err != nil {
		if entry.Conn.MCPBridge() != nil && len(mcpRes.ServerIDs) > 0 {
			entry.Conn.MCPBridge().UnregisterServers(mcpRes.ServerIDs)
		}
		return acpkit.PersistedSessionState{}, err
	}
	defer endSetup()

	forkRes, err := entry.Conn.SessionFork(ctx, acpkit.SessionForkRequest{
		SessionID:             strings.TrimSpace(srcState.NativeSessionID),
		CWD:                   sessCWD,
		AdditionalDirectories: extraRoots,
		MCPServers:            assembledMCP,
	}, forkSessionRPCTimeout)
	endSetup()
	if err != nil {
		if entry.Conn.MCPBridge() != nil && len(mcpRes.ServerIDs) > 0 {
			entry.Conn.MCPBridge().UnregisterServers(mcpRes.ServerIDs)
		}
		return acpkit.PersistedSessionState{}, err
	}
	newNativeID := strings.TrimSpace(forkRes.SessionID)
	if newNativeID == "" {
		return acpkit.PersistedSessionState{}, fmt.Errorf("%s session/fork returned empty sessionId", preset.DisplayName)
	}

	effModel := strings.TrimSpace(srcState.ModelID)
	if forkRes.Models != nil && strings.TrimSpace(forkRes.Models.CurrentModelID) != "" && effModel == "" {
		effModel = strings.TrimSpace(forkRes.Models.CurrentModelID)
	}
	completed := srcState.CompletedTurns
	if in.KeepTurns > 0 && completed == 0 {
		completed = in.KeepTurns
	}
	mcpFP := srcState.MCPFingerprint
	mcpKeys := append([]string(nil), srcState.MCPServerKeys...)
	if len(in.MCPServers) > 0 {
		mcpFP = acpkit.ComputeMCPFingerprint(in.MCPServers)
		mcpKeys = acpkit.CollectMCPServerKeys(in.MCPServers)
	}

	nextState := acpkit.PersistedSessionState{
		EngineID:                preset.ID,
		LaunchConfigFingerprint: launchFP,
		NativeSessionID:         newNativeID,
		CanonicalCWD:            canonicalCWD,
		AdditionalDirectories:   extraRoots,
		ModelID:                 effModel,
		SupportsPlanMode:        srcState.SupportsPlanMode || (preset.SupportsPlanMode && acpkit.ResolveDesiredACPMode(&forkRes, acpkit.ResolveModeOptions{Dialect: preset.Dialect, ReadOnly: true}).PlanActive),
		BriefingDelivered:       true,
		SystemPromptHash:        srcState.SystemPromptHash,
		PeakContextTokens:       srcState.PeakContextTokens,
		MCPFingerprint:          mcpFP,
		MCPServerKeys:           mcpKeys,
		CompletedTurns:          completed,
		UpdatedAt:               p.now().UnixMilli(),
	}
	p.saveSessionState(preset.ID, dstID, dstStore, nextState)
	p.rememberSessionProfile(preset.ID, dstID, profileKey)
	p.rememberSystemPrompt(preset.ID, dstID, p.lastSystemPromptFor(preset.ID, srcID))
	return nextState, nil
}

func (p *Plugin) runForkTurn(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	req := run.Request
	_, err := p.ForkSession(ctx, run.Host, ForkSessionInput{
		EngineID:        req.EngineID,
		SourceSessionID: req.SourceSessionID,
		TargetSessionID: req.SessionID,
		CWD:             req.CWD,
		ExtraRoots:      req.ExtraRoots,
		KeepTurns:       req.KeepTurns,
		MCPServers:      req.MCPServers,
	})
	if err != nil {
		var perr *pluginapi.Error
		if errors.As(err, &perr) {
			return pluginapi.EngineTurnResult{}, perr
		}
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: err.Error()}, nil
	}
	return pluginapi.EngineTurnResult{StopReason: "done"}, nil
}
