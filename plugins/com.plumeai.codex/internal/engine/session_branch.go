// session_branch.go 实现 PR-5 Codex 原生线程回合记录、原地回退（thread/revert）与历史分叉（thread/fork）。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/policy"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/translator"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// SessionStoreForProvider 为支持跨会话只读寻址的 TurnRun 提供源会话 KV 访问能力（action="fork"）。
type SessionStoreForProvider interface {
	SessionStoreFor(sessionID string) KVStore
}

func abortOrErrorTurnResult(ctx context.Context, err error) pluginapi.EngineTurnResult {
	if isAbortErr(ctx, err) {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}
	}
	return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: translator.FormatErrorMessage(err)}
}

// RunRevertTurn 执行 action="revert" 原生会话回合回退动作。
func (c *SessionCoordinator) RunRevertTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	if _, early := c.probeReadyCLI(ctx); early != nil {
		return *early
	}
	return c.runRevertTurn(ctx, run)
}

func (c *SessionCoordinator) runRevertTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	if err := c.RevertSession(ctx, run.SessionStore(), run.Request().KeepTurns); err != nil {
		return abortOrErrorTurnResult(ctx, err)
	}
	return pluginapi.EngineTurnResult{StopReason: "done"}
}

// RunForkTurn 执行 action="fork" 原生会话分叉动作。
func (c *SessionCoordinator) RunForkTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	if _, early := c.probeReadyCLI(ctx); early != nil {
		return *early
	}
	return c.runForkTurn(ctx, run)
}

func (c *SessionCoordinator) runForkTurn(ctx context.Context, run TurnRun) pluginapi.EngineTurnResult {
	req := run.Request()
	srcID := strings.TrimSpace(req.SourceSessionID)
	if srcID == "" || srcID == strings.TrimSpace(req.SessionID) {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: "valid sourceSessionId is required for fork"}
	}
	provider, ok := run.(SessionStoreForProvider)
	if !ok {
		return pluginapi.EngineTurnResult{StopReason: "error", ErrorMessage: "session store lookup is unavailable for fork"}
	}
	if err := c.ForkSession(ctx, provider.SessionStoreFor(srcID), run.SessionStore(), req.KeepTurns); err != nil {
		return abortOrErrorTurnResult(ctx, err)
	}
	return pluginapi.EngineTurnResult{StopReason: "done"}
}

const (
	branchActionTimeout = 10 * time.Second
	maxPersistedTurnIDs = 256
)

type hostBranchOps interface {
	ListThreadTurns(ctx context.Context, threadID, codexVersion string) ([]protocol.ThreadTurnSummary, error)
	RevertThread(ctx context.Context, threadID, beforeTurnID, codexVersion string) error
	ForkThread(ctx context.Context, threadID, lastTurnID, cwd, codexVersion string) (string, string, error)
}

func (c *SessionCoordinator) appendPersistedTurnID(ctx context.Context, sessionID string, store KVStore, threadID, turnID string) {
	tid, cid := strings.TrimSpace(threadID), strings.TrimSpace(turnID)
	if store == nil || tid == "" || cid == "" {
		return
	}
	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	pctx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
	defer cancel()
	st, found, err := c.loadSessionBinding(pctx, sessionID, store)
	if err != nil || !found || strings.TrimSpace(st.ThreadID) != tid {
		return
	}
	for _, existing := range st.TurnIDs {
		if existing == cid {
			return
		}
	}
	st.TurnIDs = append(st.TurnIDs, cid)
	if len(st.TurnIDs) > maxPersistedTurnIDs {
		st.TurnIDs = st.TurnIDs[len(st.TurnIDs)-maxPersistedTurnIDs:]
	}
	st.UpdatedAtMs = time.Now().UnixMilli()
	if err := c.saveSessionBinding(pctx, sessionID, store, st); err != nil && c.logger != nil {
		c.logger.Warn("Failed to append persisted codex turnId", "threadId", tid, "turnId", cid, "error", err.Error())
	}
}

// RevertSession 将绑定会话的 Codex 线程原地截断至前 keepTurns 轮（借助 thread/turns/list + thread/revert）。
// 任何版本不支持、回合数不对齐或未绑定线程均返回显式错误，供宿主安全回落到 ResetSession + Briefing。
func (c *SessionCoordinator) RevertSession(ctx context.Context, store KVStore, keepTurns int) error {
	if store == nil || keepTurns <= 0 {
		return errors.New("invalid revert request: keepTurns must be > 0")
	}
	stored, ok := loadStoredThreadState(ctx, store)
	if !ok || stored.Poisoned || strings.TrimSpace(stored.ThreadID) == "" {
		return errors.New("no active codex thread state for revert")
	}
	ver, err := c.ensureHostReadyForBranch(ctx)
	if err != nil {
		return err
	}
	tid := strings.TrimSpace(stored.ThreadID)
	turnIDs, err := c.resolveOrderedTurnIDs(ctx, tid, stored.TurnIDs, ver)
	if err != nil {
		return err
	}
	if len(turnIDs) <= keepTurns {
		return fmt.Errorf("codex thread turn count mismatch (have=%d keep=%d)", len(turnIDs), keepTurns)
	}
	beforeTurnID := turnIDs[keepTurns]
	if err := c.callRevertThread(ctx, tid, beforeTurnID, ver); err != nil {
		return err
	}

	kept := append([]string(nil), turnIDs[:keepTurns]...)
	stored.TurnIDs = kept
	stored.UpdatedAtMs = time.Now().UnixMilli()
	c.mu.Lock()
	c.completedTurnsByThr[tid] = append([]string(nil), kept...)
	c.mu.Unlock()
	return store.Set(ctx, SessionThreadStateKey, stored)
}

// ForkSession 从源会话绑定的 Codex 线程分叉出新线程（截断至前 keepTurns 轮含末轮）并绑定至目标会话存储。
func (c *SessionCoordinator) ForkSession(ctx context.Context, srcStore, dstStore KVStore, keepTurns int) error {
	if srcStore == nil || dstStore == nil || keepTurns <= 0 {
		return errors.New("invalid fork request: source/target store and keepTurns > 0 are required")
	}
	srcState, ok := loadStoredThreadState(ctx, srcStore)
	if !ok || srcState.Poisoned || strings.TrimSpace(srcState.ThreadID) == "" {
		return errors.New("no active source codex thread state for fork")
	}
	ver, err := c.ensureHostReadyForBranch(ctx)
	if err != nil {
		return err
	}
	srcTID := strings.TrimSpace(srcState.ThreadID)
	turnIDs, err := c.resolveOrderedTurnIDs(ctx, srcTID, srcState.TurnIDs, ver)
	if err != nil {
		return err
	}
	if len(turnIDs) < keepTurns {
		return fmt.Errorf("codex source thread turn count mismatch (have=%d keep=%d)", len(turnIDs), keepTurns)
	}
	lastTurnID := turnIDs[keepTurns-1]
	newTID, forkedModel, err := c.callForkThread(ctx, srcTID, lastTurnID, srcState.CWD, ver)
	if err != nil {
		return err
	}
	if newTID == "" {
		return errors.New("codex thread/fork did not return a thread id")
	}
	c.host.MarkThreadLoaded(newTID)
	effModel := strings.TrimSpace(forkedModel)
	if effModel == "" {
		effModel = srcState.Model
	}
	c.recordThreadModel(newTID, effModel)
	kept := append([]string(nil), turnIDs[:keepTurns]...)
	c.mu.Lock()
	c.completedTurnsByThr[newTID] = append([]string(nil), kept...)
	c.mu.Unlock()
	return dstStore.Set(ctx, SessionThreadStateKey, StoredThreadState{
		ThreadID:          newTID,
		CWD:               srcState.CWD,
		Model:             effModel,
		Effort:            srcState.Effort,
		MCPFingerprint:    srcState.MCPFingerprint,
		MCPServerNames:    append([]string(nil), srcState.MCPServerNames...),
		DevInstrHash:      srcState.DevInstrHash,
		BriefingDelivered: true,
		TurnIDs:           kept,
		UpdatedAtMs:       time.Now().UnixMilli(),
	})
}

func loadStoredThreadState(ctx context.Context, store KVStore) (StoredThreadState, bool) {
	if store == nil {
		return StoredThreadState{}, false
	}
	raw, found, err := store.Get(ctx, SessionThreadStateKey)
	if err != nil || !found || len(raw) == 0 {
		return StoredThreadState{}, false
	}
	var st StoredThreadState
	if json.Unmarshal(raw, &st) != nil {
		return StoredThreadState{}, false
	}
	return st, true
}

func (c *SessionCoordinator) ensureHostReadyForBranch(ctx context.Context) (string, error) {
	if c == nil || c.host == nil {
		return "", errors.New("codex host unavailable")
	}
	ver := ""
	if c.discovery != nil {
		cli, err := c.discovery.ProbeCLI(ctx, false)
		if err != nil {
			return "", err
		}
		if !cli.Found {
			return "", errors.New(cliNotFoundError)
		}
		ver = derefStr(cli.Version)
	}
	if _, err := c.host.EnsureStarted(ctx, ver); err != nil {
		return "", err
	}
	return ver, nil
}

func (c *SessionCoordinator) resolveOrderedTurnIDs(ctx context.Context, threadID string, cached []string, ver string) ([]string, error) {
	var turns []protocol.ThreadTurnSummary
	var err error
	if ext, ok := c.host.(hostBranchOps); ok {
		turns, err = ext.ListThreadTurns(ctx, threadID, ver)
	} else {
		turns, err = listThreadTurnsViaRequest(ctx, c.host, threadID, ver)
	}
	if err != nil {
		if isMethodNotFoundError(err) && len(cached) > 0 {
			return append([]string(nil), cached...), nil
		}
		return nil, err
	}
	out := make([]string, 0, len(turns))
	for _, t := range turns {
		if id := strings.TrimSpace(t.ID); id != "" {
			out = append(out, id)
		}
	}
	return out, nil
}

func listThreadTurnsViaRequest(ctx context.Context, h SessionHost, threadID, ver string) ([]protocol.ThreadTurnSummary, error) {
	const maxPages = 20
	var all []protocol.ThreadTurnSummary
	cursor := ""
	for page := 0; page < maxPages; page++ {
		params := map[string]any{"threadId": threadID, "sortDirection": "asc", "itemsView": "summary"}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := h.Request(ctx, protocol.MethodThreadTurnsList, params, branchActionTimeout, ver)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Data       []protocol.ThreadTurnSummary `json:"data"`
			NextCursor string                       `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Data...)
		next := strings.TrimSpace(resp.NextCursor)
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	return all, nil
}

func (c *SessionCoordinator) callRevertThread(ctx context.Context, threadID, beforeTurnID, ver string) error {
	if ext, ok := c.host.(hostBranchOps); ok {
		return ext.RevertThread(ctx, threadID, beforeTurnID, ver)
	}
	_, err := c.host.Request(ctx, protocol.MethodThreadRevert, map[string]any{
		"threadId":     threadID,
		"beforeTurnId": beforeTurnID,
	}, branchActionTimeout, ver)
	return err
}

func (c *SessionCoordinator) callForkThread(ctx context.Context, threadID, lastTurnID, cwd, ver string) (string, string, error) {
	if ext, ok := c.host.(hostBranchOps); ok {
		return ext.ForkThread(ctx, threadID, lastTurnID, cwd, ver)
	}
	params := map[string]any{
		"threadId":          threadID,
		"approvalsReviewer": policy.DefaultApprovalsReviewer,
		"excludeTurns":      true,
		"threadSource":      "user",
	}
	if lastTurnID != "" {
		params["lastTurnId"] = lastTurnID
	}
	if cwd != "" {
		params["cwd"] = cwd
	}
	raw, err := c.host.Request(ctx, protocol.MethodThreadFork, params, branchActionTimeout, ver)
	if err != nil {
		return "", "", err
	}
	res := parseThreadResponse(raw, "")
	return res.threadID, res.model, nil
}

func isMethodNotFoundError(err error) bool {
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == protocol.CodeMethodNotFound {
		return true
	}
	return strings.Contains(strings.ToLower(collectErrorCorpus(err)), "method not found")
}

func mergeThreadConfig(mcpCfg map[string]any, effort string) map[string]any {
	if len(mcpCfg) == 0 && effort == "" {
		return nil
	}
	out := make(map[string]any, len(mcpCfg)+1)
	for k, v := range mcpCfg {
		out[k] = v
	}
	if effort != "" {
		out["model_reasoning_effort"] = effort
	}
	return out
}
