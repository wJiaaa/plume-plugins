// tools.go 实现专属会话隔离的 ssh_sessions、ssh_connect、ssh_run 工具（经 human.request 触发可编辑命令审批卡）
// 以及 InterceptModelContext 运维助手提示段注入。
package sshplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.ssh/internal/sshcore"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	defaultSessionsHostLimit = 50
	maxToolJSONBytes         = 220 * 1024
	promptSectionRoleID      = "ops-assistant-role"
	promptSectionSessionsID  = "live-sessions"
	unknownNoRetryWarning    = "Outcome is UNKNOWN (remote command may still be running or partially applied). NEVER automatically retry; confirm with the operator and inspect remote state first."
)

type sshRunOutput struct {
	ConnectionID    string `json:"connectionId"`
	SessionID       string `json:"sessionId"`
	HostName        string `json:"hostName,omitempty"`
	User            string `json:"user,omitempty"`
	Addr            string `json:"addr,omitempty"`
	ProposedCommand string `json:"proposedCommand"`
	ExecutedCommand string `json:"executedCommand"`
	Edited          bool   `json:"edited,omitempty"`
	ExitCode        int    `json:"exitCode"`
	Output          string `json:"output"`
	Unknown         bool   `json:"unknown"`
	UnknownWhy      string `json:"unknownWhy,omitempty"`
	Warning         string `json:"warning,omitempty"`
	Denied          bool   `json:"denied"`
	DenyReason      string `json:"denyReason,omitempty"`
	Truncated       bool   `json:"truncated"`
	DurationMs      int64  `json:"durationMs"`
}

func (s *Service) isOwnedAssistantSession(ctx context.Context, host *pluginsdk.Host, callID, sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || host == nil {
		return false
	}
	payload, err := json.Marshal(map[string]string{"sessionId": sid})
	if err != nil {
		return false
	}
	res, err := host.Capability(ctx, pluginapi.CapSessionsRead, "get", callID, sid, payload)
	if err != nil || len(bytes.TrimSpace(res.Data)) == 0 {
		return false
	}
	var env struct {
		Owner   string `json:"owner"`
		Session *struct {
			Owner string `json:"owner"`
		} `json:"session"`
	}
	if json.Unmarshal(res.Data, &env) != nil {
		return false
	}
	owner := strings.TrimSpace(env.Owner)
	if env.Session != nil && strings.TrimSpace(env.Session.Owner) != "" {
		owner = strings.TrimSpace(env.Session.Owner)
	}
	return owner == PluginID
}

func (s *Service) handleSessionsTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.ToolResult{}, err
	}
	target := s.resolveHost(run.Host)
	if !s.isOwnedAssistantSession(ctx, target, run.Call.CallID, run.Call.SessionID) {
		return pluginapi.ToolResult{
			Content:    "ssh_sessions is restricted to the dedicated SSH Ops Assistant session (owner=" + PluginID + ")",
			IsError:    true,
			Uneventful: true,
		}, nil
	}
	var in struct {
		Group  string `json:"group,omitempty"`
		Query  string `json:"query,omitempty"`
		Offset int    `json:"offset,omitempty"`
		Limit  int    `json:"limit,omitempty"`
	}
	if len(bytes.TrimSpace(run.Call.Input)) > 0 {
		if err := json.Unmarshal(run.Call.Input, &in); err != nil {
			return pluginapi.ToolResult{Content: "invalid ssh_sessions arguments: " + err.Error(), IsError: true, Uneventful: true}, nil
		}
	}
	limit := in.Limit
	if limit <= 0 {
		limit = defaultSessionsHostLimit
	}
	if limit > 200 {
		limit = 200
	}
	offset := max(0, in.Offset)
	allHosts := s.core.Store().ListPublic(in.Group, in.Query)
	total := len(allHosts)
	if offset > total {
		offset = total
	}
	end := min(total, offset+limit)
	pageHosts := allHosts[offset:end]

	var localHosts []sshcore.LocalConfigHost
	if items, err := sshcore.ParseLocalSSHConfig(); err == nil {
		q := strings.ToLower(strings.TrimSpace(in.Query))
		for _, item := range items {
			item.Duplicate = s.core.Store().HasDuplicateEndpoint(item.User, item.HostName, item.Port)
			if q == "" || strings.Contains(strings.ToLower(item.Alias), q) || strings.Contains(strings.ToLower(item.HostName), q) || strings.Contains(strings.ToLower(item.User), q) {
				localHosts = append(localHosts, item)
			}
		}
	}

	sessions := s.core.ListSessions()
	out := map[string]any{
		"activeSessions":   sessions,
		"savedHosts":       pageHosts,
		"localConfigHosts": localHosts,
		"groups":           s.core.Store().Groups(),
		"totalHosts":       total,
		"offset":           offset,
		"limit":            limit,
		"hasMoreHosts":     end < total,
	}
	raw, _ := json.MarshalIndent(out, "", "  ")
	if len(raw) > maxToolJSONBytes {
		raw, _ = json.Marshal(out)
	}
	return pluginapi.ToolResult{
		Content: string(raw),
		Summary: fmt.Sprintf("%d active SSH sessions, %d/%d saved hosts, %d ~/.ssh/config hosts", len(sessions), len(pageHosts), total, len(localHosts)),
		Details: raw,
	}, nil
}

func (s *Service) handleConnectTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.ToolResult{}, err
	}
	target := s.resolveHost(run.Host)
	if !s.isOwnedAssistantSession(ctx, target, run.Call.CallID, run.Call.SessionID) {
		return pluginapi.ToolResult{
			Content:    "ssh_connect is restricted to the dedicated SSH Ops Assistant session (owner=" + PluginID + ")",
			IsError:    true,
			Uneventful: true,
		}, nil
	}
	var in struct {
		HostID      string `json:"host_id"`
		Name        string `json:"name"`
		ConfigAlias string `json:"config_alias"`
	}
	if len(bytes.TrimSpace(run.Call.Input)) > 0 {
		if err := json.Unmarshal(run.Call.Input, &in); err != nil {
			return pluginapi.ToolResult{Content: "invalid ssh_connect arguments: " + err.Error(), IsError: true, Uneventful: true}, nil
		}
	}
	hostID := strings.TrimSpace(in.HostID)
	query := firstNonEmpty(in.ConfigAlias, in.Name)
	if hostID == "" && query == "" {
		return pluginapi.ToolResult{Content: "host_id, name, or config_alias is required", IsError: true, Uneventful: true}, nil
	}
	if hostID == "" {
		resolved, errMsg := s.resolveOrImportHost(ctx, query)
		if errMsg != "" {
			return pluginapi.ToolResult{Content: errMsg, IsError: true}, nil
		}
		hostID = resolved
	}
	if existing, ok := s.core.Pool().FindByHostID(hostID); ok {
		snap := existing.Snapshot()
		s.mu.Lock()
		s.activeConnID = snap.ConnectionID
		s.mu.Unlock()
		s.publishEvent(ctx, "ssh.focus_session", map[string]any{"activeConnectionId": snap.ConnectionID})
		raw, _ := json.MarshalIndent(map[string]any{
			"status":           "connected",
			"alreadyConnected": true,
			"sessionId":        snap.ConnectionID,
			"connectionId":     snap.ConnectionID,
			"hostId":           snap.HostID,
			"hostName":         snap.HostName,
			"user":             snap.User,
			"addr":             snap.Addr,
		}, "", "  ")
		return pluginapi.ToolResult{Content: string(raw), Summary: fmt.Sprintf("reused active SSH session %s", snap.HostName), Details: raw}, nil
	}
	ls, err := s.core.Connect(ctx, hostID, sshcore.ConnectOptions{Cols: 100, Rows: 30})
	if err != nil {
		var unk *sshcore.HostKeyUnknownError
		if errors.As(err, &unk) {
			tofu := map[string]any{"hostId": hostID, "addr": unk.Addr, "keyType": unk.KeyType, "fingerprint": unk.Fingerprint}
			s.publishEvent(ctx, "ssh.tofu_required", tofu)
			raw, _ := json.MarshalIndent(map[string]any{
				"status":      "host_key_unknown",
				"hostId":      hostID,
				"addr":        unk.Addr,
				"keyType":     unk.KeyType,
				"fingerprint": unk.Fingerprint,
				"message":     "First-time connection requires operator TOFU fingerprint approval in the SSH UI dialog.",
			}, "", "  ")
			return pluginapi.ToolResult{Content: string(raw), Summary: fmt.Sprintf("awaiting TOFU approval for %s", unk.Addr), Details: raw}, nil
		}
		return pluginapi.ToolResult{Content: "ssh_connect failed: " + err.Error(), IsError: true}, nil
	}
	if err := s.attachPTYBridge(ctx, target, ls, 100, 30); err != nil {
		_ = s.core.Disconnect(ls.ID)
		return pluginapi.ToolResult{Content: "ssh_connect terminal stream failed: " + err.Error(), IsError: true}, nil
	}
	snap := ls.Snapshot()
	s.publishEvent(ctx, "ssh.connected", map[string]any{"session": snap, "activeConnectionId": snap.ConnectionID})
	raw, _ := json.MarshalIndent(map[string]any{
		"status":       "connected",
		"sessionId":    snap.ConnectionID,
		"connectionId": snap.ConnectionID,
		"hostId":       snap.HostID,
		"hostName":     snap.HostName,
		"user":         snap.User,
		"addr":         snap.Addr,
	}, "", "  ")
	return pluginapi.ToolResult{Content: string(raw), Summary: fmt.Sprintf("connected SSH %s", snap.HostName), Details: raw}, nil
}

func (s *Service) resolveOrImportHost(ctx context.Context, query string) (string, string) {
	q := strings.ToLower(strings.TrimSpace(query))
	all := s.core.Store().ListPublic("", "")
	for _, h := range all {
		if strings.EqualFold(h.Name, q) || strings.EqualFold(h.Address, q) {
			return h.ID, ""
		}
	}
	for _, h := range all {
		if strings.Contains(strings.ToLower(h.Name), q) || strings.Contains(strings.ToLower(h.Address), q) {
			return h.ID, ""
		}
	}
	locals, err := sshcore.ParseLocalSSHConfig()
	if err != nil {
		return "", "failed to inspect local ~/.ssh/config: " + err.Error()
	}
	var match *sshcore.LocalConfigHost
	for i := range locals {
		if strings.EqualFold(locals[i].Alias, q) || strings.EqualFold(locals[i].HostName, q) {
			match = &locals[i]
			break
		}
	}
	if match == nil {
		return "", fmt.Sprintf("no saved host or ~/.ssh/config entry matched %q", query)
	}
	saved, err := s.core.Store().Upsert(ctx, sshcore.HostInput{
		Name: match.Alias, Group: "SSH Config", Address: match.HostName, Port: match.Port,
		User: match.User, AuthType: sshcore.AuthTypeAuto, KeyPath: match.IdentityFile, ProxyJump: match.ProxyJump,
	})
	if err != nil {
		return "", "failed to import ~/.ssh/config host: " + err.Error()
	}
	s.publishEvent(ctx, "ssh.hosts_changed", map[string]any{"host": saved})
	return saved.ID, ""
}

func (s *Service) handleRunTool(ctx context.Context, run pluginsdk.ToolRun) (pluginapi.ToolResult, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.ToolResult{}, err
	}
	target := s.resolveHost(run.Host)
	if !s.isOwnedAssistantSession(ctx, target, run.Call.CallID, run.Call.SessionID) {
		return pluginapi.ToolResult{
			Content:    "ssh_run is restricted to the dedicated SSH Ops Assistant session (owner=" + PluginID + ")",
			IsError:    true,
			Uneventful: true,
		}, nil
	}
	var in struct {
		SessionID    string `json:"session_id"`
		ConnectionID string `json:"connection_id"`
		Command      string `json:"command"`
		TimeoutSec   int    `json:"timeout_sec"`
	}
	if err := json.Unmarshal(run.Call.Input, &in); err != nil {
		return pluginapi.ToolResult{Content: "invalid ssh_run arguments: " + err.Error(), IsError: true, Uneventful: true}, nil
	}
	connID := firstNonEmpty(in.SessionID, in.ConnectionID)
	proposedCmd := strings.TrimSpace(in.Command)
	if connID == "" || proposedCmd == "" {
		return pluginapi.ToolResult{Content: "session_id and command are required", IsError: true, Uneventful: true}, nil
	}
	ls, ok := s.core.Pool().Get(connID)
	if !ok || !ls.Snapshot().Connected {
		return pluginapi.ToolResult{Content: "SSH session not found or disconnected: " + connID, IsError: true}, nil
	}
	snap := ls.Snapshot()
	timeoutSec := in.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = s.currentSettings().DefaultTimeoutSec
	}
	timeoutSec = min(MaxCommandTimeoutSec, max(1, timeoutSec))

	// 通过宿主 human.request 拉起精准匹配的 request_card（com.plumeai.ssh/ssh_run），强制人工审阅并支持执行前编辑。
	notifID := "ssh-appr-" + firstNonEmpty(run.Call.CallID, snap.ConnectionID)
	s.trackPendingApproval(ctx, target, notifID, snap.HostName, run.Call.SessionID, 1)
	defer s.trackPendingApproval(context.Background(), target, notifID, snap.HostName, run.Call.SessionID, -1)

	cb := copyForLocale(s.currentLocale(target))
	metaRaw, err := json.Marshal(map[string]any{
		"kind":            "ssh_command_approval",
		"connectionId":    snap.ConnectionID,
		"hostId":          snap.HostID,
		"hostName":        snap.HostName,
		"user":            snap.User,
		"addr":            snap.Addr,
		"fingerprint":     snap.Fingerprint,
		"proposedCommand": proposedCmd,
		"timeoutSec":      timeoutSec,
	})
	if err != nil {
		return pluginapi.ToolResult{Content: err.Error(), IsError: true}, nil
	}
	reqPayload, err := json.Marshal(pluginapi.AskHumanRequest{
		Kind:  "question",
		Title: cb.approvalTitle,
		Questions: []pluginapi.AskHumanQuestion{{
			ID:               "q1",
			Question:         fmt.Sprintf("%s (%s@%s): %s", snap.HostName, snap.User, snap.Addr, proposedCmd),
			Kind:             pluginapi.AskHumanKindText,
			AllowCustomInput: true,
		}},
		Meta: metaRaw,
	})
	if err != nil {
		return pluginapi.ToolResult{Content: err.Error(), IsError: true}, nil
	}
	res, err := target.Capability(ctx, pluginapi.CapHumanRequest, "ask", run.Call.CallID, run.Call.SessionID, reqPayload)
	if err != nil {
		return pluginapi.ToolResult{Content: "ssh_run approval failed: " + err.Error(), IsError: true}, nil
	}
	var hResp pluginapi.AskHumanResult
	if err := json.Unmarshal(res.Data, &hResp); err != nil {
		return pluginapi.ToolResult{Content: "invalid approval response", IsError: true}, nil
	}
	if hResp.Outcome != pluginapi.AskHumanOutcomeAnswered {
		reason := "denied by operator"
		if hResp.Outcome == pluginapi.AskHumanOutcomeExpired {
			reason = "approval expired"
		}
		return formatRunToolResult(sshRunOutput{
			ConnectionID: snap.ConnectionID, SessionID: snap.ConnectionID, HostName: snap.HostName,
			User: snap.User, Addr: snap.Addr, ProposedCommand: proposedCmd, Denied: true, DenyReason: reason,
		}), nil
	}
	executedCmd := ""
	if len(hResp.Answers) > 0 {
		executedCmd = strings.TrimSpace(hResp.Answers[0].CustomText)
	}
	if executedCmd == "" {
		executedCmd = proposedCmd
	}
	// 发前二次核验目标身份与指纹，防止审批等待期间连接已重连或变更。
	curLS, alive := s.core.Pool().Get(connID)
	if !alive || !curLS.Snapshot().Connected {
		return formatRunToolResult(sshRunOutput{
			ConnectionID: connID, SessionID: connID, HostName: snap.HostName, User: snap.User, Addr: snap.Addr,
			ProposedCommand: proposedCmd, ExecutedCommand: executedCmd, Denied: true, DenyReason: "session disconnected before execution",
		}), nil
	}
	curSnap := curLS.Snapshot()
	if curSnap.User != snap.User || curSnap.Addr != snap.Addr || curSnap.Fingerprint != snap.Fingerprint {
		return formatRunToolResult(sshRunOutput{
			ConnectionID: connID, SessionID: connID, HostName: snap.HostName, User: snap.User, Addr: snap.Addr,
			ProposedCommand: proposedCmd, ExecutedCommand: executedCmd, Denied: true, DenyReason: "target identity changed after approval",
		}), nil
	}

	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()
	outcome := curLS.Exec(execCtx, executedCmd, sshcore.DefaultExecOutputLimit)
	out := sshRunOutput{
		ConnectionID:    curSnap.ConnectionID,
		SessionID:       curSnap.ConnectionID,
		HostName:        curSnap.HostName,
		User:            curSnap.User,
		Addr:            curSnap.Addr,
		ProposedCommand: proposedCmd,
		ExecutedCommand: executedCmd,
		Edited:          executedCmd != proposedCmd,
		ExitCode:        outcome.ExitCode,
		Output:          outcome.Output,
		Unknown:         outcome.Unknown,
		UnknownWhy:      outcome.UnknownWhy,
		Truncated:       outcome.Truncated,
		DurationMs:      outcome.DurationMS,
	}
	if out.Unknown {
		out.Warning = unknownNoRetryWarning
	}
	return formatRunToolResult(out), nil
}

func formatRunToolResult(out sshRunOutput) pluginapi.ToolResult {
	raw, _ := json.MarshalIndent(out, "", "  ")
	if len(raw) > maxToolJSONBytes {
		excess := len(raw) - maxToolJSONBytes + 128
		if excess < len(out.Output) {
			out.Output = truncateUTF8Bytes(out.Output, len(out.Output)-excess)
		} else {
			out.Output = ""
		}
		out.Truncated = true
		raw, _ = json.Marshal(out)
	}
	target := firstNonEmpty(out.HostName, out.ConnectionID)
	summary := fmt.Sprintf("%s: exit %d", target, out.ExitCode)
	if out.Denied {
		summary = fmt.Sprintf("%s: ssh_run denied", target)
	} else if out.Unknown {
		summary = fmt.Sprintf("%s: ssh_run unknown (%s) - do not retry", target, firstNonEmpty(out.UnknownWhy, "unknown"))
	}
	return pluginapi.ToolResult{
		Content: string(raw),
		Summary: summary,
		Details: raw,
		IsError: out.Denied || out.Unknown || out.ExitCode != 0,
	}
}

func (s *Service) handleModelContextIntercept(ctx context.Context, req pluginapi.HookInterceptRequest, host *pluginsdk.Host) (pluginapi.HookInterceptResponse, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.HookInterceptResponse{}, err
	}
	target := s.resolveHost(host)
	if !s.isOwnedAssistantSession(ctx, target, "", req.SessionID) {
		return pluginapi.HookInterceptResponse{}, nil
	}
	sessions := s.core.ListSessions()
	patch := pluginapi.ModelContextPatch{Upsert: []pluginapi.ContextContribution{
		{
			Key:      promptSectionRoleID,
			Lifetime: pluginapi.ContextLifetimeEpoch,
			Text: "You are Plume's SSH Operations Assistant focused strictly on remote SSH hosts. " +
				"Never try local shell commands; ALWAYS call `ssh_sessions` first to inspect active sessions, saved hosts, and sanitized ~/.ssh/config entries. " +
				"Use `ssh_connect` to connect by host_id, name, or config_alias. " +
				"Never ask for, store, or echo passwords or private keys. " +
				"Every `ssh_run` invocation requires explicit human approval and the operator may edit the command before execution. " +
				"If `ssh_run` returns `unknown: true`, NEVER automatically retry.",
		},
	}}
	if len(sessions) > 0 {
		var b strings.Builder
		b.WriteString("Active SSH sessions (sanitized, no passwords):\n")
		for _, ss := range sessions {
			fmt.Fprintf(&b, "- session_id=%s host_id=%s host=%s (%s@%s) connected=%v\n",
				ss.ConnectionID, ss.HostID, ss.HostName, ss.User, ss.Addr, ss.Connected)
		}
		patch.Upsert = append(patch.Upsert, pluginapi.ContextContribution{
			Key:      promptSectionSessionsID,
			Lifetime: pluginapi.ContextLifetimeEpoch,
			Text:     truncateUTF8Bytes(strings.TrimSpace(b.String()), pluginapi.MaxContextContributionBytes),
		})
	} else {
		patch.Remove = []string{promptSectionSessionsID}
	}
	raw, err := json.Marshal(patch)
	if err != nil {
		return pluginapi.HookInterceptResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return pluginapi.HookInterceptResponse{Patch: raw}, nil
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) == 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
