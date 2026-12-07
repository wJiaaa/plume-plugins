// session_thread.go 实现 Plume 会话到 Codex 线程的持久绑定、常驻复用与多错误分支恢复（archived/closing/active writer）。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/policy"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

// SessionThreadStateKey 是会话级 sessionStore 保存 Codex 线程绑定的键名。
const SessionThreadStateKey = "codex.threadState"

const (
	threadRPCTimeout        = 20 * time.Second
	threadClosedWaitTimeout = 3 * time.Second
	activeWriterErrMessage  = "该 Codex 对话线程正被其他 Codex 客户端占用（already has an active writer），请先关闭其他窗口中的该会话后再重试。"
)

var (
	reArchivedError      = regexp.MustCompile(`(?i)\barchived\b|thread[_ -]?archived|is archived`)
	reNoArchivedRollout  = regexp.MustCompile(`(?i)no archived rollout found`)
	reThreadNotFound     = regexp.MustCompile(`(?i)no rollout found|thread not found|unknown thread|invalid_encrypted_content`)
	reActiveWriter       = regexp.MustCompile(`(?i)already has an active writer`)
	reThreadClosing      = regexp.MustCompile(`(?i)is closing`)
	reInvalidParamsError = regexp.MustCompile(`(?i)-32602|invalid\s+params`)
	reThreadSourceError  = regexp.MustCompile(`(?i)threadSource|thread_source`)
	reTimeoutError       = regexp.MustCompile(`(?i)timed?\s*out`)
)

// StoredThreadState 表示持久化在 sessionStore 中的 Plume 会话与 Codex 线程绑定记录。
type StoredThreadState struct {
	ThreadID          string   `json:"threadId"`
	CWD               string   `json:"cwd"`
	Model             string   `json:"model,omitempty"`
	MCPFingerprint    string   `json:"mcpFingerprint,omitempty"`
	MCPServerNames    []string `json:"mcpServerNames,omitempty"`
	DevInstrHash      string   `json:"devInstrHash,omitempty"`
	BriefingDelivered bool     `json:"briefingDelivered,omitempty"`
	Poisoned          bool     `json:"poisoned,omitempty"`
	UpdatedAtMs       int64    `json:"updatedAtMs"`
}

type ensuredThreadResult struct {
	threadID          string
	model             string
	serviceTier       string
	hasTier           bool
	isNewThread       bool
	briefingDelivered bool
}

type ensureThreadParams struct {
	run                   TurnRun
	cwd                   string
	model                 string
	settings              protocol.PluginSettings
	requestedSupportsFast *bool
	turnPolicy            policy.TurnPolicy
	supportsExcludeTurns  bool
	codexVersion          string
	resetSession          bool
	developerInstructions string
	devInstrHash          string
	mcpConfig             map[string]any
	mcpFingerprint        string
	mcpServerNames        []string
}

func (c *SessionCoordinator) ensureThread(ctx context.Context, p ensureThreadParams) (ensuredThreadResult, error) {
	store := p.run.SessionStore()
	var stored *StoredThreadState
	if store != nil {
		if raw, found, err := store.Get(ctx, SessionThreadStateKey); err == nil && found && len(raw) > 0 {
			var st StoredThreadState
			if json.Unmarshal(raw, &st) == nil {
				stored = &st
			}
		}
	}

	normCWD := normalizeCWDForCompare(p.cwd)
	if !p.resetSession && stored != nil && !stored.Poisoned && strings.TrimSpace(stored.ThreadID) != "" && normalizeCWDForCompare(stored.CWD) == normCWD {
		storedTID := strings.TrimSpace(stored.ThreadID)
		storedModel := strings.TrimSpace(stored.Model)
		contextUnchanged := stored.MCPFingerprint == p.mcpFingerprint && stored.DevInstrHash == p.devInstrHash

		// 线程已加载且上下文（MCP/指令）未变更时直接热复用，跳过冗余 thread/resume。
		if c.host.IsThreadLoaded(storedTID) && contextUnchanged {
			nextModel := p.model
			if nextModel == "" {
				nextModel = storedModel
			}
			if p.model != "" && p.model != storedModel {
				c.persistThreadState(ctx, store, storedTID, p.cwd, nextModel, p.mcpFingerprint, p.mcpServerNames, p.devInstrHash, stored.BriefingDelivered)
			}
			return ensuredThreadResult{threadID: storedTID, model: nextModel, briefingDelivered: stored.BriefingDelivered}, nil
		}

		effectiveMCPCfg, hadRemovedMCP := mergeDisabledMCPConfig(p.mcpConfig, p.mcpServerNames, stored.MCPServerNames)
		if stored.MCPFingerprint != "" && p.mcpFingerprint == "" && !hadRemovedMCP && c.host.IsThreadLoaded(storedTID) {
			_, _ = c.host.Request(ctx, protocol.MethodThreadUnsubscribe, map[string]any{"threadId": storedTID}, threadRPCTimeout, p.codexVersion)
		}

		resumeParams := map[string]any{
			"threadId":       storedTID,
			"cwd":            p.cwd,
			"approvalPolicy": p.turnPolicy.ThreadApprovalPolicy,
			"sandbox":        p.turnPolicy.ThreadSandbox,
		}
		if p.model != "" {
			resumeParams["model"] = p.model
		}
		if p.developerInstructions != "" {
			resumeParams["developerInstructions"] = p.developerInstructions
		}
		if len(effectiveMCPCfg) > 0 {
			resumeParams["config"] = effectiveMCPCfg
		}
		if tier, set, isNull := c.resolveThreadEnsureServiceTier(storedTID, p.settings, p.requestedSupportsFast); set {
			if isNull {
				resumeParams["serviceTier"] = nil
			} else {
				resumeParams["serviceTier"] = tier
			}
		}
		if p.supportsExcludeTurns {
			resumeParams["excludeTurns"] = true
		}

		resumed, ok, err := c.tryResumeThread(ctx, storedTID, resumeParams, p.codexVersion)
		if err != nil {
			return ensuredThreadResult{}, err
		}
		if ok {
			c.host.MarkThreadLoaded(resumed.threadID)
			nextModel := p.model
			if nextModel == "" {
				nextModel = resumed.model
			}
			if nextModel == "" {
				nextModel = storedModel
			}
			c.persistThreadState(ctx, store, resumed.threadID, p.cwd, nextModel, p.mcpFingerprint, p.mcpServerNames, p.devInstrHash, stored.BriefingDelivered)
			resumed.model = nextModel
			resumed.briefingDelivered = stored.BriefingDelivered
			return resumed, nil
		}
	}

	startParams := map[string]any{
		"cwd":            p.cwd,
		"approvalPolicy": p.turnPolicy.ThreadApprovalPolicy,
		"sandbox":        p.turnPolicy.ThreadSandbox,
		"threadSource":   "user",
	}
	if p.model != "" {
		startParams["model"] = p.model
	}
	if p.developerInstructions != "" {
		startParams["developerInstructions"] = p.developerInstructions
	}
	if len(p.mcpConfig) > 0 {
		startParams["config"] = p.mcpConfig
	}
	startFast := p.settings.FastMode && p.requestedSupportsFast != nil && *p.requestedSupportsFast
	if startFast {
		startParams["serviceTier"] = "fast"
	}

	raw, err := c.requestThreadWithConfigFallback(ctx, protocol.MethodThreadStart, startParams, p.codexVersion)
	if err != nil {
		return ensuredThreadResult{}, err
	}
	res := parseThreadResponse(raw, "")
	if res.threadID == "" {
		return ensuredThreadResult{}, errors.New("Codex thread/start 未返回有效的 thread.id")
	}
	c.host.MarkThreadLoaded(res.threadID)
	if startFast {
		c.setLastServiceTier(res.threadID, "fast")
	}
	nextModel := p.model
	if nextModel == "" {
		nextModel = res.model
	}
	c.persistThreadState(ctx, store, res.threadID, p.cwd, nextModel, p.mcpFingerprint, p.mcpServerNames, p.devInstrHash, false)
	res.model = nextModel
	res.isNewThread = true
	return res, nil
}

func (c *SessionCoordinator) requestThreadWithConfigFallback(ctx context.Context, method string, params map[string]any, codexVersion string) (json.RawMessage, error) {
	cur := params
	for {
		raw, err := c.host.Request(ctx, method, cur, threadRPCTimeout, codexVersion)
		if err == nil || isAbortErr(ctx, err) || IsAuthError(err) {
			return raw, err
		}
		corpus := collectErrorCorpus(err)
		if !reInvalidParamsError.MatchString(corpus) {
			return nil, err
		}
		if cur["threadSource"] != nil && (reThreadSourceError.MatchString(corpus) || cur["config"] == nil) {
			cur = stripParamKey(cur, "threadSource")
			continue
		}
		if cur["config"] != nil {
			cur = stripParamKey(cur, "config")
			continue
		}
		return nil, err
	}
}

func (c *SessionCoordinator) tryResumeThread(ctx context.Context, threadID string, resumeParams map[string]any, codexVersion string) (ensuredThreadResult, bool, error) {
	handleTerminalErr := func(err error) (ensuredThreadResult, bool, error) {
		if isAbortErr(ctx, err) || IsAuthError(err) {
			return ensuredThreadResult{}, false, err
		}
		corpus := collectErrorCorpus(err)
		if reActiveWriter.MatchString(corpus) {
			return ensuredThreadResult{}, false, errors.New(activeWriterErrMessage)
		}
		if reThreadNotFound.MatchString(corpus) {
			if c.logger != nil {
				c.logger.Warn("Codex thread/resume target not found; falling back to thread/start", "threadId", threadID, "error", corpus)
			}
			return ensuredThreadResult{}, false, nil
		}
		return ensuredThreadResult{}, false, err
	}

	unarchiveAndRetry := func() (ensuredThreadResult, bool, error) {
		if _, uerr := c.host.Request(ctx, protocol.MethodThreadUnarchive, map[string]any{"threadId": threadID}, threadRPCTimeout, codexVersion); uerr != nil {
			if isAbortErr(ctx, uerr) || IsAuthError(uerr) {
				return ensuredThreadResult{}, false, uerr
			}
			uCorpus := collectErrorCorpus(uerr)
			if reNoArchivedRollout.MatchString(uCorpus) {
				if c.logger != nil {
					c.logger.Warn("Codex thread already unarchived; retrying thread/resume", "threadId", threadID, "error", uCorpus)
				}
			} else {
				return handleTerminalErr(uerr)
			}
		}
		raw, rerr := c.requestThreadWithConfigFallback(ctx, protocol.MethodThreadResume, resumeParams, codexVersion)
		if rerr != nil {
			return handleTerminalErr(rerr)
		}
		return parseThreadResponse(raw, threadID), true, nil
	}

	raw, err := c.requestThreadWithConfigFallback(ctx, protocol.MethodThreadResume, resumeParams, codexVersion)
	if err == nil {
		return parseThreadResponse(raw, threadID), true, nil
	}
	if isAbortErr(ctx, err) || IsAuthError(err) {
		return ensuredThreadResult{}, false, err
	}
	corpus := collectErrorCorpus(err)
	if reActiveWriter.MatchString(corpus) {
		return ensuredThreadResult{}, false, errors.New(activeWriterErrMessage)
	}
	if reThreadClosing.MatchString(corpus) {
		if c.logger != nil {
			c.logger.Warn("Codex thread is closing during resume; waiting for thread/closed", "threadId", threadID, "error", corpus)
		}
		c.host.WaitForThreadClosed(ctx, threadID, threadClosedWaitTimeout)
		raw2, err2 := c.requestThreadWithConfigFallback(ctx, protocol.MethodThreadResume, resumeParams, codexVersion)
		if err2 == nil {
			return parseThreadResponse(raw2, threadID), true, nil
		}
		if reArchivedError.MatchString(collectErrorCorpus(err2)) {
			return unarchiveAndRetry()
		}
		return handleTerminalErr(err2)
	}
	if reArchivedError.MatchString(corpus) {
		return unarchiveAndRetry()
	}
	return handleTerminalErr(err)
}

func parseThreadResponse(raw json.RawMessage, fallbackID string) ensuredThreadResult {
	var rec map[string]any
	_ = json.Unmarshal(raw, &rec)
	tid := ""
	if thread, ok := rec["thread"].(map[string]any); ok {
		tid = strings.TrimSpace(strVal(thread["id"]))
	}
	if tid == "" {
		tid = strings.TrimSpace(strVal(rec["threadId"]))
	}
	if tid == "" {
		tid = fallbackID
	}
	model := strings.TrimSpace(strVal(rec["model"]))
	if model == "" {
		if thread, ok := rec["thread"].(map[string]any); ok {
			model = strings.TrimSpace(strVal(thread["model"]))
		}
	}
	tier, hasTier := normalizeServiceTier(rec["serviceTier"])
	return ensuredThreadResult{threadID: tid, model: model, serviceTier: tier, hasTier: hasTier}
}

func (c *SessionCoordinator) persistThreadState(ctx context.Context, store KVStore, threadID, cwd, model, mcpFP string, mcpNames []string, devInstrHash string, briefingDelivered bool) {
	if store == nil {
		return
	}
	err := store.Set(ctx, SessionThreadStateKey, StoredThreadState{
		ThreadID:          threadID,
		CWD:               cwd,
		Model:             model,
		MCPFingerprint:    mcpFP,
		MCPServerNames:    append([]string(nil), mcpNames...),
		DevInstrHash:      devInstrHash,
		BriefingDelivered: briefingDelivered,
		UpdatedAtMs:       time.Now().UnixMilli(),
	})
	if err != nil && c.logger != nil {
		c.logger.Warn("Failed to persist codex session thread state", "threadId", threadID, "error", err.Error())
	}
}
