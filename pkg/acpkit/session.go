// session.go 实现 ACP 会话生命周期 RPC（new/resume/load/fork/close/mode/config/prompt/cancel）、
// resume -> load -> new 建联状态机、有序配置项下发以及宿主 HTTP MCP 透传与零凭据指纹复用。
package acpkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// SessionNew 创建新的远端 ACP 会话。
func (c *Connection) SessionNew(ctx context.Context, params SessionNewParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/new", params, timeout)
}

// SessionResume 恢复已有远端 ACP 会话。
func (c *Connection) SessionResume(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/resume", params, timeout)
}

// SessionLoad 加载已有远端 ACP 会话历史。
func (c *Connection) SessionLoad(ctx context.Context, params SessionResumeParams, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/load", params, timeout)
}

// SessionFork 从指定远端会话分叉新会话。
func (c *Connection) SessionFork(ctx context.Context, params SessionForkRequest, timeout time.Duration) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []HTTPMCPServer{}
	}
	return c.callSessionResult(ctx, "session/fork", params, timeout)
}

func (c *Connection) callSessionResult(ctx context.Context, method string, params any, timeout time.Duration) (SessionNewResult, error) {
	raw, err := c.rpc.Request(ctx, method, params, timeout)
	if err != nil {
		return SessionNewResult{}, err
	}
	var res SessionNewResult
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &res); err != nil {
			return SessionNewResult{}, fmt.Errorf("failed to decode ACP %s result: %w", method, err)
		}
	}
	return res, nil
}

// SessionClose 显式关闭指定远端会话。
func (c *Connection) SessionClose(ctx context.Context, sessionID string, timeout time.Duration) error {
	_, err := c.rpc.Request(ctx, "session/close", map[string]any{"sessionId": sessionID}, timeout)
	return err
}

// SessionSetMode 设置远端会话权限模式。
func (c *Connection) SessionSetMode(ctx context.Context, sessionID, modeID string, timeout time.Duration) error {
	_, err := c.rpc.Request(ctx, "session/set_mode", map[string]any{"sessionId": sessionID, "modeId": modeID}, timeout)
	return err
}

// SessionSetConfigOption 设置单个会话配置项并返回远端回传的最新配置快照。
func (c *Connection) SessionSetConfigOption(ctx context.Context, sessionID, configID, value string, timeout time.Duration) ([]ConfigOption, error) {
	raw, err := c.rpc.Request(ctx, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  configID,
		"value":     value,
	}, timeout)
	if err != nil {
		return nil, err
	}
	var resp struct {
		ConfigOptions []ConfigOption `json:"configOptions,omitempty"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &resp) == nil {
		return resp.ConfigOptions, nil
	}
	return nil, nil
}

// SessionPrompt 向远端会话发起单回合推理请求。
func (c *Connection) SessionPrompt(ctx context.Context, sessionID string, prompt []ContentBlock, timeout time.Duration) (PromptResult, error) {
	raw, err := c.rpc.Request(ctx, "session/prompt", map[string]any{"sessionId": sessionID, "prompt": prompt}, timeout)
	if err != nil {
		return PromptResult{}, err
	}
	var res PromptResult
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &res); err != nil {
			return PromptResult{}, fmt.Errorf("failed to decode ACP session/prompt result: %w", err)
		}
	}
	return res, nil
}

// SessionCancel 向远端会话发送单向取消通知。
func (c *Connection) SessionCancel(ctx context.Context, sessionID string) error {
	return c.rpc.Notify(ctx, "session/cancel", map[string]any{"sessionId": sessionID})
}

// EstablishSessionInput 描述建立或恢复远端 ACP 会话的策略输入。
type EstablishSessionInput struct {
	CWD            string
	MCPServers     []HTTPMCPServer
	MCPServerKeys  []string
	MCPFingerprint string
	SystemPrompt   *SystemPromptParam
	Meta           map[string]any
	PrevState      *PersistedSessionState
	ResetSession   bool
	Timeout        time.Duration
	IsFatalAuthErr func(error) bool
}

// EstablishSessionResult 描述会话建立状态机最终结果及采用的动作（"resumed"/"loaded"/"created"）。
type EstablishSessionResult struct {
	Session SessionNewResult
	Action  string
}

// EstablishSession 按 ResetSession 与 MCP 复用规则驱动 resume -> load -> new 状态机；
// 对未宣告 sessionCapabilities 的旧版 v1 服务端同样按 resume -> load -> new 顺序平滑尝试。
func EstablishSession(ctx context.Context, conn *Connection, in EstablishSessionInput) (EstablishSessionResult, error) {
	if conn == nil {
		return EstablishSessionResult{}, errors.New("acpkit.EstablishSession requires non-nil Connection")
	}
	canonicalCWD := enginekit.CanonicalizeWorkspacePath(in.CWD)
	prevCWD := ""
	if in.PrevState != nil && strings.TrimSpace(in.PrevState.CanonicalCWD) != "" {
		prevCWD = enginekit.CanonicalizeWorkspacePath(in.PrevState.CanonicalCWD)
	}
	canReuse := !in.ResetSession &&
		in.PrevState != nil &&
		strings.TrimSpace(in.PrevState.NativeSessionID) != "" &&
		!in.PrevState.Poisoned &&
		(prevCWD == "" || prevCWD == canonicalCWD) &&
		CanReuseMCPServers(in.PrevState.MCPServerKeys, in.PrevState.MCPFingerprint, in.MCPServerKeys, in.MCPFingerprint)

	if canReuse {
		resumeParams := SessionResumeParams{
			SessionID:    in.PrevState.NativeSessionID,
			CWD:          in.CWD,
			MCPServers:   in.MCPServers,
			SystemPrompt: in.SystemPrompt,
			Meta:         in.Meta,
		}
		legacyV1 := conn.ProtocolVersion() < 2 && !conn.SupportsSessionResume() && !conn.SupportsSessionLoad()
		if conn.SupportsSessionResume() || legacyV1 {
			res, err := conn.SessionResume(ctx, resumeParams, in.Timeout)
			if err == nil {
				if res.SessionID == "" {
					res.SessionID = in.PrevState.NativeSessionID
				}
				return EstablishSessionResult{Session: res, Action: "resumed"}, nil
			}
			if ctx.Err() != nil || (in.IsFatalAuthErr != nil && in.IsFatalAuthErr(err)) {
				return EstablishSessionResult{}, err
			}
		}
		if conn.SupportsSessionLoad() || legacyV1 {
			res, err := conn.SessionLoad(ctx, resumeParams, in.Timeout)
			if err == nil {
				if res.SessionID == "" {
					res.SessionID = in.PrevState.NativeSessionID
				}
				return EstablishSessionResult{Session: res, Action: "loaded"}, nil
			}
			if ctx.Err() != nil || (in.IsFatalAuthErr != nil && in.IsFatalAuthErr(err)) {
				return EstablishSessionResult{}, err
			}
		}
	}

	res, err := conn.SessionNew(ctx, SessionNewParams{
		CWD:          in.CWD,
		MCPServers:   in.MCPServers,
		SystemPrompt: in.SystemPrompt,
		Meta:         in.Meta,
	}, in.Timeout)
	if err != nil {
		return EstablishSessionResult{}, err
	}
	return EstablishSessionResult{Session: res, Action: "created"}, nil
}

// ResolveDesiredACPMode 解析应下发给远端的模式：仅 readOnly 且远端显式支持 plan 时返回 "plan"，其余恒返 "default"。
func ResolveDesiredACPMode(sessionRes *SessionNewResult, readOnly bool) string {
	if !readOnly || sessionRes == nil {
		return LockedACPMode
	}
	if sessionRes.Modes != nil {
		for _, m := range sessionRes.Modes.AvailableModes {
			if m.ID == "plan" {
				return "plan"
			}
		}
	}
	for _, opt := range sessionRes.ConfigOptions {
		id := strings.ToLower(strings.TrimSpace(opt.ID))
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		if id != "mode" && cat != "mode" {
			continue
		}
		for _, item := range opt.Options {
			if item.Value == "plan" {
				return "plan"
			}
		}
	}
	return LockedACPMode
}

// ApplyConfigOptionsOrdered 按 mode -> model -> other 确定性顺序下发配置项，
// 若前序变更已级联使目标项等于目标值则自动跳过冗余请求。
func (c *Connection) ApplyConfigOptionsOrdered(
	ctx context.Context,
	sessionID string,
	updates []ConfigOptionUpdate,
	current []ConfigOption,
	timeout time.Duration,
) ([]ConfigOption, error) {
	if len(updates) == 0 {
		return current, nil
	}
	ordered := append([]ConfigOptionUpdate(nil), updates...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return configOptionPriority(ordered[i].ConfigID, current) < configOptionPriority(ordered[j].ConfigID, current)
	})
	latest := append([]ConfigOption(nil), current...)
	for _, upd := range ordered {
		if upd.ConfigID == "" || upd.Value == "" || currentConfigValue(latest, upd.ConfigID) == upd.Value {
			continue
		}
		next, err := c.SessionSetConfigOption(ctx, sessionID, upd.ConfigID, upd.Value, timeout)
		if err != nil {
			return latest, err
		}
		if len(next) > 0 {
			latest = next
		}
	}
	return latest, nil
}

func configOptionPriority(configID string, current []ConfigOption) int {
	id := strings.ToLower(strings.TrimSpace(configID))
	cat := ""
	for _, opt := range current {
		if opt.ID == configID {
			cat = strings.ToLower(strings.TrimSpace(opt.Category))
			break
		}
	}
	if id == "mode" || cat == "mode" {
		return 0
	}
	if id == "model" || cat == "model" {
		return 1
	}
	return 2
}

func currentConfigValue(opts []ConfigOption, configID string) string {
	for _, opt := range opts {
		if opt.ID == configID {
			return opt.CurrentValue
		}
	}
	return ""
}

// ToHTTPMCPServers 将宿主下发的 EngineMCPServer 切片转换为 ACP 标准 HTTPMCPServer 数组（请求头按键排序）。
func ToHTTPMCPServers(servers []pluginapi.EngineMCPServer) []HTTPMCPServer {
	if len(servers) == 0 {
		return []HTTPMCPServer{}
	}
	out := make([]HTTPMCPServer, 0, len(servers))
	for _, s := range servers {
		name, u := strings.TrimSpace(s.Name), strings.TrimSpace(s.URL)
		if name == "" || u == "" {
			continue
		}
		headers := make([]HTTPMCPHeader, 0, len(s.Headers))
		if len(s.Headers) > 0 {
			keys := make([]string, 0, len(s.Headers))
			for k := range s.Headers {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				headers = append(headers, HTTPMCPHeader{Name: k, Value: s.Headers[k]})
			}
		}
		out = append(out, HTTPMCPServer{Type: "http", Name: name, URL: u, Headers: headers})
	}
	return out
}

// CollectMCPServerNames 提取非空去重后的 MCP 服务器名列表（常用于 TrustedMCPServers 白名单）。
func CollectMCPServerNames(servers []pluginapi.EngineMCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(servers))
	out := make([]string, 0, len(servers))
	for _, s := range servers {
		name := strings.TrimSpace(s.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// CollectMCPServerKeys 返回排序去重后的 MCP 服务器标识列表（仅 name\x00url，绝不含任何请求头或认证令牌）。
func CollectMCPServerKeys(servers []pluginapi.EngineMCPServer) []string {
	if len(servers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(servers))
	entries := make([]string, 0, len(servers))
	for _, s := range servers {
		name, u := strings.TrimSpace(s.Name), strings.TrimSpace(s.URL)
		if name == "" || u == "" {
			continue
		}
		key := name + "\x00" + u
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		entries = append(entries, key)
	}
	if len(entries) == 0 {
		return nil
	}
	sort.Strings(entries)
	return entries
}

// ComputeMCPFingerprint 仅对排序后的 name + url 取 SHA-256 前 8 字节摘要，绝不持久化任何请求头或令牌。
func ComputeMCPFingerprint(servers []pluginapi.EngineMCPServer) string {
	entries := CollectMCPServerKeys(servers)
	if len(entries) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(entries, "\n")))
	return hex.EncodeToString(sum[:8])
}

// CanReuseMCPServers 判定既有持久化会话是否可复用当前 MCP 配置：
// 仅当先前绑定的 MCP 被移除或改 URL 时拒绝复用，纯新增 MCP 允许继续复用上下文。
func CanReuseMCPServers(prevKeys []string, prevFP string, curKeys []string, curFP string) bool {
	if len(prevKeys) > 0 {
		curSet := make(map[string]struct{}, len(curKeys))
		for _, k := range curKeys {
			curSet[k] = struct{}{}
		}
		for _, prev := range prevKeys {
			if _, ok := curSet[prev]; !ok {
				return false
			}
		}
		return true
	}
	return prevFP == "" || prevFP == curFP
}
