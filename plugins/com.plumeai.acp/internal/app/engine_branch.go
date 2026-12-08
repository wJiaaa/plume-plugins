// engine_branch.go 实现基于标准 ACP session/fork 的会话分叉编排：
// 严格校验末轮无损分叉边界（拒绝中间轮次截断以防未来上下文泄漏），将新原生会话绑定至目标会话存储。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const forkSessionRPCTimeout = 10 * time.Second

// ForkSessionInput 描述一次原生 ACP 会话分叉所需的全部参数。
type ForkSessionInput struct {
	SourceSessionID string
	TargetSessionID string
	CWD             string
	KeepTurns       int
	MCPServers      []pluginapi.EngineMCPServer
}

// ForkSession 经标准 ACP `session/fork` 从源会话分叉出独立新原生会话并写入目标会话存储。
// 标准 ACP session/fork 仅支持克隆完整会话；若 keepTurns 小于源会话已完成轮数则显式拒绝，交由宿主回落 Briefing。
func (p *Plugin) ForkSession(ctx context.Context, host *pluginsdk.Host, in ForkSessionInput) (acp.PersistedSessionState, error) {
	if host == nil {
		return acp.PersistedSessionState{}, errors.New("host unavailable for fork")
	}
	srcID := strings.TrimSpace(in.SourceSessionID)
	dstID := strings.TrimSpace(in.TargetSessionID)
	if srcID == "" || dstID == "" || srcID == dstID {
		return acp.PersistedSessionState{}, errors.New("sourceSessionId 与 targetSessionId 必填且不得相同。")
	}

	srcStore := host.SessionStore(srcID)
	dstStore := host.SessionStore(dstID)
	srcState := loadPersistedSession(ctx, srcStore)
	if srcState == nil || srcState.Poisoned || strings.TrimSpace(srcState.NativeSessionID) == "" {
		return acp.PersistedSessionState{}, errors.New("源会话尚未建立可分叉的有效 Antigravity 原生会话。")
	}
	if in.KeepTurns > 0 && srcState.CompletedTurns > 0 && in.KeepTurns < srcState.CompletedTurns {
		return acp.PersistedSessionState{}, fmt.Errorf(
			"agy 原生 session/fork 不支持从中间轮次截断（have=%d keep=%d），请交由宿主首轮 Briefing 交接。",
			srcState.CompletedTurns, in.KeepTurns,
		)
	}

	settings := p.getSettings(ctx, host)
	cli, err := p.checkCLIVersion(ctx, host, settings.OverridePath, false)
	if err != nil {
		return acp.PersistedSessionState{}, err
	}
	if !cli.Found || !cli.Supported {
		return acp.PersistedSessionState{}, errors.New(cli.Error)
	}
	pool, err := p.ensurePool(host)
	if err != nil {
		return acp.PersistedSessionState{}, err
	}

	canonicalCWD := CanonicalizeWorkspaceCWD(in.CWD)
	if canonicalCWD == "" {
		canonicalCWD = srcState.CanonicalCWD
	}
	blockedRoots := MergeBlockedRoots(settings.ExtraBlockedRoots, cli.ProtectedDirs)
	sandboxMode, allowWrite, profileKey := computeTurnSandbox(settings, canonicalCWD, blockedRoots, false)

	entry, err := pool.Acquire(ctx, acp.AcquireOptions{
		ProfileKey: profileKey,
		Dialect:    antigravity.DefaultDialect,
		LaunchSpec: antigravity.BuildLaunchSpec(antigravity.LaunchOptions{
			OverridePath:   settings.OverridePath,
			CWDMode:        "isolated-empty",
			SandboxMode:    sandboxMode,
			AllowWriteDirs: allowWrite,
		}),
		ClientName:    PluginID,
		ClientVersion: PluginVersion,
	})
	if err != nil {
		return acp.PersistedSessionState{}, err
	}
	if !entry.Connection.SupportsSessionFork() {
		return acp.PersistedSessionState{}, errors.New("当前 agy ACP 服务端未宣告 sessionCapabilities.fork 能力。")
	}

	sessCWD := canonicalCWD
	if sessCWD == "" {
		sessCWD = entry.ResolvedCWD
	}
	endSetup := pool.BeginSessionSetup(profileKey)
	defer endSetup()

	forkRes, err := entry.Connection.SessionFork(ctx, acp.SessionForkRequest{
		SessionID:  strings.TrimSpace(srcState.NativeSessionID),
		CWD:        sessCWD,
		MCPServers: ToACPHTTPMCPServers(in.MCPServers),
	}, forkSessionRPCTimeout)
	endSetup()
	if err != nil {
		return acp.PersistedSessionState{}, err
	}
	newNativeID := strings.TrimSpace(forkRes.SessionID)
	if newNativeID == "" {
		return acp.PersistedSessionState{}, errors.New("agy session/fork 未返回新会话 ID。")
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
		mcpFP = ComputeMCPServersFingerprint(in.MCPServers)
		mcpKeys = CollectMCPServerKeys(in.MCPServers)
	}

	nextState := acp.PersistedSessionState{
		NativeSessionID:   newNativeID,
		CanonicalCWD:      canonicalCWD,
		ModelID:           effModel,
		SupportsPlanMode:  srcState.SupportsPlanMode || acp.ResolveDesiredACPMode(&forkRes, true) == "plan",
		BriefingDelivered: true,
		PeakContextTokens: srcState.PeakContextTokens,
		MCPFingerprint:    mcpFP,
		MCPServerKeys:     mcpKeys,
		CompletedTurns:    completed,
		UpdatedAt:         time.Now().UnixMilli(),
	}
	savePersistedSession(dstStore, nextState)
	return nextState, nil
}

func (p *Plugin) handleForkSessionRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		SourceSessionID string `json:"sourceSessionId"`
		TargetSessionID string `json:"targetSessionId"`
		CWD             string `json:"cwd"`
		KeepTurns       int    `json:"keepTurns"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return marshalRPCResult(map[string]any{"ok": false, "error": "分叉参数 JSON 格式无效。"})
		}
	}
	if strings.TrimSpace(args.TargetSessionID) == "" {
		args.TargetSessionID = strings.TrimSpace(req.SessionID)
	}
	st, err := p.ForkSession(ctx, host, ForkSessionInput{
		SourceSessionID: args.SourceSessionID,
		TargetSessionID: args.TargetSessionID,
		CWD:             args.CWD,
		KeepTurns:       args.KeepTurns,
	})
	if err != nil {
		return marshalRPCResult(map[string]any{"ok": false, "error": err.Error()})
	}
	return marshalRPCResult(map[string]any{
		"ok":              true,
		"sourceSessionId": strings.TrimSpace(args.SourceSessionID),
		"targetSessionId": strings.TrimSpace(args.TargetSessionID),
		"nativeSessionId": st.NativeSessionID,
		"completedTurns":  st.CompletedTurns,
	})
}
