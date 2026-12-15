// session_branch.go 实现 Pi 会话树原地回退（action="revert"，经桥接扩展 ctx.navigateTree）
// 与原生会话分叉（action="fork"，经原生 clone / fork RPC 创建独立分叉会话文件）。
package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/bridge"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/host"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const branchActionTimeout = 15 * time.Second

// RunRevertTurn 执行 action="revert" 原地会话树回退至前 keepTurns 轮。
// 若会话未绑定、桥接扩展未启用或树节点不匹配，返回显式错误供宿主安全回落至 ResetSession + Briefing。
func (c *SessionCoordinator) RunRevertTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	if _, early := c.probeReadyCLI(ctx); early != nil {
		return *early
	}
	if err := c.revertSession(ctx, run); err != nil {
		return abortOrErrorResult(ctx, err)
	}
	return pluginapi.EngineTurnResult{StopReason: "done"}
}

func (c *SessionCoordinator) revertSession(ctx context.Context, run TurnRun) error {
	req := run.Request()
	if req.KeepTurns <= 0 {
		return errors.New("invalid revert request: keepTurns must be > 0")
	}
	binding, found, err := c.bindings.Load(ctx, req.SessionID, run.SessionStore())
	if err != nil || !found || strings.TrimSpace(binding.SessionFile) == "" {
		return errors.New("no persisted pi session binding available for revert")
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
		return err
	}
	defer release()

	if !sp.BridgeLoaded {
		return errors.New("pi bridge extension is disabled; native in-place revert unavailable")
	}

	forkMsgs, err := sp.Client.GetForkMessages(ctx, branchActionTimeout)
	if err != nil {
		return err
	}
	if len(forkMsgs) <= req.KeepTurns {
		return fmt.Errorf("pi session turn count mismatch (have=%d keep=%d)", len(forkMsgs), req.KeepTurns)
	}
	cutUserEntryID := strings.TrimSpace(forkMsgs[req.KeepTurns].EntryID)
	if cutUserEntryID == "" {
		return errors.New("pi fork entry id missing")
	}

	entries, _, err := sp.Client.GetEntries(ctx, "", branchActionTimeout)
	if err != nil {
		return err
	}
	targetParentID := ""
	for _, e := range entries {
		if strings.TrimSpace(e.ID) == cutUserEntryID {
			targetParentID = strings.TrimSpace(e.ParentID)
			break
		}
	}
	if targetParentID == "" {
		return errors.New("failed to locate parent tree entry before cut turn")
	}

	reqID := fmt.Sprintf("revert-%d", c.bridgeSeq.Add(1))
	ackCh := make(chan bridge.Ack, 1)
	var ackOnce sync.Once
	sp.Client.SetHandlers(nil, func(uiReq protocol.ExtensionUIRequest) {
		if uiReq.Method == protocol.UIMethodSetStatus {
			if ack, ok := bridge.ParseAck(uiReq.StatusKey, uiReq.StatusText); ok && ack.ReqID == reqID {
				ackOnce.Do(func() { ackCh <- ack })
			}
		}
	})
	defer sp.Client.SetHandlers(nil, nil)

	cmdText, err := bridge.EncodeRevertCommand(bridge.RevertPayload{
		ReqID:    reqID,
		TargetID: targetParentID,
	})
	if err != nil {
		return err
	}
	if _, err := sp.Client.Prompt(ctx, cmdText, nil, "", branchActionTimeout); err != nil {
		return err
	}

	timer := time.NewTimer(branchActionTimeout)
	defer timer.Stop()
	select {
	case ack := <-ackCh:
		if !ack.OK {
			msg := strings.TrimSpace(ack.Error)
			if msg == "" {
				msg = "pi tree revert rejected"
			}
			return errors.New(msg)
		}
	case <-timer.C:
		return errors.New("timed out waiting for pi bridge revert confirmation")
	case <-ctx.Done():
		return ctx.Err()
	}

	keptIDs := make([]string, 0, req.KeepTurns)
	for _, m := range forkMsgs[:req.KeepTurns] {
		if id := strings.TrimSpace(m.EntryID); id != "" {
			keptIDs = append(keptIDs, id)
		}
	}
	binding.TurnEntryIDs = keptIDs
	binding.UpdatedAtMs = time.Now().UnixMilli()
	return c.bindings.Save(ctx, req.SessionID, run.SessionStore(), binding)
}

// RunForkTurn 执行 action="fork" 原生会话分叉动作：基于源会话文件通过 clone 或 fork 生成新会话文件并绑定目标会话。
func (c *SessionCoordinator) RunForkTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	if _, early := c.probeReadyCLI(ctx); early != nil {
		return *early
	}
	if err := c.forkSession(ctx, run); err != nil {
		return abortOrErrorResult(ctx, err)
	}
	return pluginapi.EngineTurnResult{StopReason: "done"}
}

func (c *SessionCoordinator) forkSession(ctx context.Context, run TurnRun) error {
	req := run.Request()
	srcID := strings.TrimSpace(req.SourceSessionID)
	dstID := strings.TrimSpace(req.SessionID)
	if srcID == "" || dstID == "" || srcID == dstID {
		return errors.New("valid distinct sourceSessionId and sessionId are required for fork")
	}
	if req.KeepTurns <= 0 {
		return errors.New("invalid fork request: keepTurns must be > 0")
	}

	srcStore := run.SessionStoreFor(srcID)
	if srcStore == nil {
		return errors.New("source session store is unavailable for fork")
	}
	srcBinding, found, err := c.bindings.Load(ctx, srcID, srcStore)
	if err != nil || !found || strings.TrimSpace(srcBinding.SessionFile) == "" {
		return errors.New("no active source pi session file available for fork")
	}

	settings := c.readSettings(ctx)
	cwd := strings.TrimSpace(req.CWD)
	if cwd == "" {
		cwd = strings.TrimSpace(srcBinding.CWD)
	}
	args := host.BuildSessionLaunchArgs(host.SessionLaunchArgsOptions{
		SessionFile:           srcBinding.SessionFile,
		ProjectTrust:          settings.ProjectTrust,
		DisableUserExtensions: !settings.LoadUserExtensions,
		ExtraArgs:             settings.ExtraArgs,
	})
	cwdMode := "workspace"
	if cwd == "" {
		cwdMode = "isolated-empty"
	}
	eph, err := c.pool.SpawnEphemeral(ctx, cwd, cwdMode, args, true)
	if err != nil {
		return err
	}
	defer eph.Close()

	forkMsgs, err := eph.Client.GetForkMessages(ctx, branchActionTimeout)
	if err != nil {
		return err
	}
	if len(forkMsgs) < req.KeepTurns {
		return fmt.Errorf("pi source session turn count mismatch (have=%d keep=%d)", len(forkMsgs), req.KeepTurns)
	}

	if len(forkMsgs) == req.KeepTurns {
		cancelled, cerr := eph.Client.Clone(ctx, branchActionTimeout)
		if cerr != nil {
			return cerr
		}
		if cancelled {
			return errors.New("pi clone was cancelled by extension")
		}
	} else {
		cutEntryID := strings.TrimSpace(forkMsgs[req.KeepTurns].EntryID)
		if cutEntryID == "" {
			return errors.New("pi fork target entry id missing")
		}
		cancelled, _, ferr := eph.Client.Fork(ctx, cutEntryID, branchActionTimeout)
		if ferr != nil {
			return ferr
		}
		if cancelled {
			return errors.New("pi fork was cancelled by extension")
		}
	}

	newState, err := eph.Client.GetState(ctx, branchActionTimeout)
	if err != nil {
		return err
	}
	newFile := strings.TrimSpace(newState.SessionFile)
	if newFile == "" || newFile == strings.TrimSpace(srcBinding.SessionFile) {
		return errors.New("pi fork did not produce a distinct session file")
	}

	keptIDs := make([]string, 0, req.KeepTurns)
	for _, m := range forkMsgs[:req.KeepTurns] {
		if id := strings.TrimSpace(m.EntryID); id != "" {
			keptIDs = append(keptIDs, id)
		}
	}
	nextBinding := SessionBinding{
		PiSessionID:       strings.TrimSpace(newState.SessionID),
		SessionFile:       newFile,
		CWD:               cwd,
		ModelID:           srcBinding.ModelID,
		ThinkingLevel:     srcBinding.ThinkingLevel,
		BriefingDelivered: true,
		TurnEntryIDs:      keptIDs,
		UpdatedAtMs:       time.Now().UnixMilli(),
	}
	return c.bindings.Save(ctx, dstID, run.SessionStore(), nextBinding)
}
