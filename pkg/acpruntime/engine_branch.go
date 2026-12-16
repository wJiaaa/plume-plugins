// engine_branch.go 实现基于标准 ACP session/fork 的会话分叉编排。
package acpruntime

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

// ForkSession 经标准 ACP `session/fork` 从源会话分叉出独立新原生会话并写入目标会话存储。
func (p *Plugin) ForkSession(ctx context.Context, host *pluginsdk.Host, in ForkSessionInput) (acpkit.PersistedSessionState, error) {
	if host == nil {
		return acpkit.PersistedSessionState{}, errors.New("host unavailable for fork")
	}
	p.bindHost(host)
	if err := p.validateRequestEngineID(in.EngineID); err != nil {
		return acpkit.PersistedSessionState{}, err
	}
	engine := p.cfg.Engine
	if !engine.SupportsFork {
		return acpkit.PersistedSessionState{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			fmt.Sprintf("%s does not support session/fork", engine.DisplayName),
		)
	}

	srcID := strings.TrimSpace(in.SourceSessionID)
	dstID := strings.TrimSpace(in.TargetSessionID)
	if srcID == "" || dstID == "" || srcID == dstID {
		return acpkit.PersistedSessionState{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "sourceSessionId and targetSessionId are required and must differ")
	}

	srcStore := host.SessionStore(srcID)
	dstStore := host.SessionStore(dstID)
	srcState := p.loadSessionState(ctx, srcID, srcStore)
	if srcState == nil || srcState.Poisoned || strings.TrimSpace(srcState.NativeSessionID) == "" {
		return acpkit.PersistedSessionState{}, errors.New(msgForkMissingSession(engine.DisplayName))
	}
	if in.KeepTurns > 0 && srcState.CompletedTurns > 0 && in.KeepTurns < srcState.CompletedTurns {
		return acpkit.PersistedSessionState{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			msgForkMidTurnUnsupported(engine.DisplayName, srcState.CompletedTurns, in.KeepTurns),
		)
	}

	settings := p.getSettings(ctx, host)
	cli, err := p.checkCLIVersion(ctx, host, settings.OverridePath, false)
	if err != nil {
		return acpkit.PersistedSessionState{}, err
	}
	if !cli.Found || !cli.Supported {
		return acpkit.PersistedSessionState{}, errors.New(cli.Error)
	}
	pool, err := p.ensurePool()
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
	launchFP := engine.LaunchConfigFingerprint(cli.Fingerprint, settings.OverridePath)
	profileKey := BuildProfileKey(engine.ID, launchFP, canonicalCWD, extraRoots)

	entry, err := pool.Acquire(ctx, profileKey, engine.ProcessSpec(settings.OverridePath, canonicalCWD))
	if err != nil {
		return acpkit.PersistedSessionState{}, err
	}
	if !entry.Conn.SupportsSessionFork() {
		return acpkit.PersistedSessionState{}, pluginapi.NewError(pluginapi.CodeUnsupported, msgForkNotAdvertised(engine.DisplayName))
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
		return acpkit.PersistedSessionState{}, fmt.Errorf("%s session/fork returned empty sessionId", engine.DisplayName)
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
		EngineID:                engine.ID,
		LaunchConfigFingerprint: launchFP,
		NativeSessionID:         newNativeID,
		CanonicalCWD:            canonicalCWD,
		AdditionalDirectories:   extraRoots,
		ModelID:                 effModel,
		SupportsPlanMode:        srcState.SupportsPlanMode || (engine.SupportsPlanMode && acpkit.ResolveDesiredACPMode(&forkRes, acpkit.ResolveModeOptions{Dialect: engine.Dialect, ReadOnly: true}).PlanActive),
		BriefingDelivered:       true,
		SystemPromptHash:        srcState.SystemPromptHash,
		PeakContextTokens:       srcState.PeakContextTokens,
		MCPFingerprint:          mcpFP,
		MCPServerKeys:           mcpKeys,
		CompletedTurns:          completed,
		UpdatedAt:               p.Now().UnixMilli(),
	}
	p.saveSessionState(dstID, dstStore, nextState)
	p.rememberSessionProfile(dstID, profileKey)
	p.rememberSystemPrompt(dstID, p.lastSystemPromptFor(srcID))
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
