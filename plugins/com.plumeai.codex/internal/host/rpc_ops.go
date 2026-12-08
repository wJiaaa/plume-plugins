// rpc_ops.go 封装 config/read、后台终端管理、thread/settings/update 与 thread/name/set 等扩展 RPC（含旧版 -32601 降级）。
package host

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

const (
	configReadTimeout         = 5 * time.Second
	backgroundTerminalTimeout = 5 * time.Second
	threadMetaRPCTimeout      = 5 * time.Second
)

func isMethodNotFoundErr(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.CodeMethodNotFound
}

// ReadEffectiveConfig 调用 config/read 读取当前生效配置；cwd 为空时优先命中进程级缓存。
func (h *AppServerHost) ReadEffectiveConfig(ctx context.Context, cwd, codexVersion string) (protocol.EffectiveConfigSummary, error) {
	normCWD := strings.TrimSpace(cwd)
	if normCWD == "" {
		if cached, ok := h.GetCachedConfig(); ok {
			return cached, nil
		}
	}
	params := map[string]any{"includeLayers": false}
	if normCWD != "" {
		params["cwd"] = normCWD
	}
	rctx := ctx
	if rctx == nil {
		rctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(rctx, configReadTimeout)
	defer cancel()
	raw, err := h.Request(tctx, protocol.MethodConfigRead, params, configReadTimeout, codexVersion)
	if err != nil {
		if isMethodNotFoundErr(err) {
			return protocol.EffectiveConfigSummary{}, nil
		}
		return protocol.EffectiveConfigSummary{}, err
	}
	summary := parseEffectiveConfigSummary(raw)
	if normCWD == "" {
		h.mu.Lock()
		cp := summary
		h.cachedConfig = &cp
		h.mu.Unlock()
	}
	return summary, nil
}

// GetCachedConfig 无阻塞返回最近一次 config/read 的生效配置摘要。
func (h *AppServerHost) GetCachedConfig() (protocol.EffectiveConfigSummary, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cachedConfig == nil {
		return protocol.EffectiveConfigSummary{}, false
	}
	return *h.cachedConfig, true
}

func parseEffectiveConfigSummary(raw json.RawMessage) protocol.EffectiveConfigSummary {
	var parsed struct {
		Config map[string]any `json:"config"`
	}
	if json.Unmarshal(raw, &parsed) != nil || parsed.Config == nil {
		return protocol.EffectiveConfigSummary{}
	}
	cfg := parsed.Config
	return protocol.EffectiveConfigSummary{
		ModelProvider:     strings.TrimSpace(nonEmptyString(cfg["model_provider"])),
		ReasoningSummary:  strings.TrimSpace(nonEmptyString(cfg["model_reasoning_summary"])),
		ServiceTier:       strings.TrimSpace(nonEmptyString(cfg["service_tier"])),
		ApprovalsReviewer: strings.TrimSpace(nonEmptyString(cfg["approvals_reviewer"])),
		OpenAIBaseURL:     strings.TrimSpace(nonEmptyString(cfg["openai_base_url"])),
	}
}

// ListBackgroundTerminals 列出指定线程内仍活跃的统一执行后台终端（对齐 0.174.0 data + nextCursor 分页）；旧版 CLI 不支持时返回 nil, nil。
func (h *AppServerHost) ListBackgroundTerminals(ctx context.Context, threadID, codexVersion string) ([]protocol.BackgroundTerminal, error) {
	tid := strings.TrimSpace(threadID)
	if tid == "" || h.GetStatus().State != "running" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	const maxPages = 10
	var all []protocol.BackgroundTerminal
	cursor := ""
	for page := 0; page < maxPages; page++ {
		params := map[string]any{"threadId": tid}
		if cursor != "" {
			params["cursor"] = cursor
		}
		tctx, cancel := context.WithTimeout(ctx, backgroundTerminalTimeout)
		raw, err := h.Request(tctx, protocol.MethodThreadBackgroundTerminalsList, params, backgroundTerminalTimeout, codexVersion)
		cancel()
		if err != nil {
			if isMethodNotFoundErr(err) {
				return nil, nil
			}
			return all, err
		}
		var resp struct {
			Data       []protocol.BackgroundTerminal `json:"data"`
			Terminals  []protocol.BackgroundTerminal `json:"terminals"`
			NextCursor string                        `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return all, nil
		}
		items := resp.Data
		if len(items) == 0 && len(resp.Terminals) > 0 {
			items = resp.Terminals
		}
		all = append(all, items...)
		next := strings.TrimSpace(resp.NextCursor)
		if next == "" || next == cursor {
			break
		}
		cursor = next
	}
	return all, nil
}

// TerminateBackgroundTerminals 枚举并逐个终止指定线程下的活跃后台终端，防止 turn/interrupt 后子进程泄漏。
func (h *AppServerHost) TerminateBackgroundTerminals(ctx context.Context, threadID, codexVersion string) int {
	tid := strings.TrimSpace(threadID)
	terms, err := h.ListBackgroundTerminals(ctx, tid, codexVersion)
	if err != nil || len(terms) == 0 {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	terminated := 0
	for _, term := range terms {
		pid := strings.TrimSpace(term.ProcessID)
		if pid == "" {
			continue
		}
		tctx, cancel := context.WithTimeout(ctx, backgroundTerminalTimeout)
		_, terr := h.Request(tctx, protocol.MethodThreadBackgroundTerminalsTerminate, map[string]any{
			"threadId":  tid,
			"processId": pid,
		}, backgroundTerminalTimeout, codexVersion)
		cancel()
		if terr == nil {
			terminated++
		} else if !isMethodNotFoundErr(terr) && h.logger != nil {
			h.logger.Warn("Failed to terminate codex background terminal", "threadId", tid, "processId", pid, "error", terr.Error())
		}
	}
	return terminated
}

// CleanBackgroundTerminals 尽力清理指定线程的全部后台终端。
func (h *AppServerHost) CleanBackgroundTerminals(ctx context.Context, threadID, codexVersion string) {
	tid := strings.TrimSpace(threadID)
	if tid == "" || h.GetStatus().State != "running" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, backgroundTerminalTimeout)
	defer cancel()
	if _, err := h.Request(tctx, protocol.MethodThreadBackgroundTerminalsClean, map[string]any{"threadId": tid}, backgroundTerminalTimeout, codexVersion); err != nil && !isMethodNotFoundErr(err) && h.logger != nil {
		h.logger.Warn("Failed to clean codex background terminals", "threadId", tid, "error", err.Error())
	}
}

// UpdateThreadSettings 向已加载线程热推送 effort / serviceTier 等设置变更。
func (h *AppServerHost) UpdateThreadSettings(ctx context.Context, threadID string, patch map[string]any, codexVersion string) error {
	tid := strings.TrimSpace(threadID)
	if tid == "" || len(patch) == 0 {
		return nil
	}
	params := make(map[string]any, len(patch)+1)
	for k, v := range patch {
		params[k] = v
	}
	params["threadId"] = tid
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, threadMetaRPCTimeout)
	defer cancel()
	_, err := h.Request(tctx, protocol.MethodThreadSettingsUpdate, params, threadMetaRPCTimeout, codexVersion)
	return err
}

// SetThreadName 同步 Plume 生成的会话标题到 Codex 原生线程名称。
func (h *AppServerHost) SetThreadName(ctx context.Context, threadID, name, codexVersion string) error {
	tid := strings.TrimSpace(threadID)
	trimmedName := strings.TrimSpace(name)
	if tid == "" || trimmedName == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, threadMetaRPCTimeout)
	defer cancel()
	_, err := h.Request(tctx, protocol.MethodThreadNameSet, map[string]any{
		"threadId": tid,
		"name":     trimmedName,
	}, threadMetaRPCTimeout, codexVersion)
	if isMethodNotFoundErr(err) {
		return nil
	}
	return err
}

// ListLoadedThreads 返回当前活跃 app-server 中已加载的线程 ID 列表副本。
func (h *AppServerHost) ListLoadedThreads() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.session == nil || h.session.client.IsClosed() || len(h.loadedThreads) == 0 {
		return nil
	}
	out := make([]string, 0, len(h.loadedThreads))
	for tid := range h.loadedThreads {
		out = append(out, tid)
	}
	return out
}

// GetMCPStartupStatuses 返回当前进程观测到的 MCP 启动状态快照。
func (h *AppServerHost) GetMCPStartupStatuses() map[string]protocol.MCPStartupStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.mcpStartupStatuses) == 0 {
		return nil
	}
	out := make(map[string]protocol.MCPStartupStatus, len(h.mcpStartupStatuses))
	for k, v := range h.mcpStartupStatuses {
		out[k] = v
	}
	return out
}

// ListThreadTurns 经 thread/turns/list（升序摘要视图 + nextCursor 分页）返回线程已落盘的有序回合列表。
func (h *AppServerHost) ListThreadTurns(ctx context.Context, threadID, codexVersion string) ([]protocol.ThreadTurnSummary, error) {
	tid := strings.TrimSpace(threadID)
	if tid == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	const maxPages = 20
	var all []protocol.ThreadTurnSummary
	cursor := ""
	for page := 0; page < maxPages; page++ {
		params := map[string]any{
			"threadId":      tid,
			"sortDirection": "asc",
			"itemsView":     "summary",
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		tctx, cancel := context.WithTimeout(ctx, threadMetaRPCTimeout)
		raw, err := h.Request(tctx, protocol.MethodThreadTurnsList, params, threadMetaRPCTimeout, codexVersion)
		cancel()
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

// RevertThread 经 thread/revert 将指定线程的持久历史原地截断至 beforeTurnId 之前（不含 beforeTurnId 及后续回合）。
func (h *AppServerHost) RevertThread(ctx context.Context, threadID, beforeTurnID, codexVersion string) error {
	tid, btid := strings.TrimSpace(threadID), strings.TrimSpace(beforeTurnID)
	if tid == "" || btid == "" {
		return &protocol.RPCError{Code: -32602, Message: "threadId and beforeTurnId are required"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tctx, cancel := context.WithTimeout(ctx, threadMetaRPCTimeout)
	defer cancel()
	_, err := h.Request(tctx, protocol.MethodThreadRevert, map[string]any{
		"threadId":     tid,
		"beforeTurnId": btid,
	}, threadMetaRPCTimeout, codexVersion)
	return err
}

// ForkThread 经 thread/fork 从源线程分叉出独立新线程（可选按 lastTurnId 含截止回合截断），返回新线程 ID 与模型名。
func (h *AppServerHost) ForkThread(ctx context.Context, threadID, lastTurnID, cwd, codexVersion string) (string, string, error) {
	tid := strings.TrimSpace(threadID)
	if tid == "" {
		return "", "", &protocol.RPCError{Code: -32602, Message: "threadId is required"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	params := map[string]any{
		"threadId":          tid,
		"approvalsReviewer": "user",
		"excludeTurns":      true,
		"threadSource":      "user",
	}
	if lt := strings.TrimSpace(lastTurnID); lt != "" {
		params["lastTurnId"] = lt
	}
	if c := strings.TrimSpace(cwd); c != "" {
		params["cwd"] = c
	}
	var raw json.RawMessage
	var err error
	for _, stripKey := range []string{"", "threadSource", "approvalsReviewer", "excludeTurns"} {
		if stripKey != "" {
			if _, exists := params[stripKey]; !exists {
				continue
			}
			delete(params, stripKey)
		}
		tctx, cancel := context.WithTimeout(ctx, threadMetaRPCTimeout)
		raw, err = h.Request(tctx, protocol.MethodThreadFork, params, threadMetaRPCTimeout, codexVersion)
		cancel()
		if err == nil {
			break
		}
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || (rpcErr.Code != -32602 && rpcErr.Code != -32600) {
			return "", "", err
		}
	}
	if err != nil {
		return "", "", err
	}
	var resp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		Model string `json:"model"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", "", err
	}
	newID := strings.TrimSpace(resp.Thread.ID)
	if newID != "" {
		h.MarkThreadLoaded(newID)
	}
	return newID, strings.TrimSpace(resp.Model), nil
}
