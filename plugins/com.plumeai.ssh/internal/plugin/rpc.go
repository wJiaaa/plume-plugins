// rpc.go 实现主机库、连接/断连、TOFU、设置、界面偏好、可见性控制与 state 快照 UI RPC。
package sshplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.ssh/internal/sshcore"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

func (s *Service) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	target := s.resolveHost(host)
	switch strings.TrimSpace(req.Method) {
	case "ssh.state":
		return s.rpcState(ctx, req.Args, target)
	case "ssh.assistant.ensure":
		return s.rpcAssistantEnsure(ctx, target)
	case "ssh.connect":
		return s.rpcConnect(ctx, req.Args, target)
	case "ssh.connect.cancel":
		return s.rpcConnectCancel(ctx, req.Args)
	case "ssh.disconnect":
		return s.rpcDisconnect(req.Args, target)
	case "ssh.focus":
		return s.rpcFocus(ctx, req.Args)
	case "ssh.host.save":
		return s.rpcHostSave(ctx, req.Args)
	case "ssh.host.remove":
		return s.rpcHostRemove(ctx, req.Args, target)
	case "ssh.host.test":
		return s.rpcHostTest(ctx, req.Args)
	case "ssh.tofu.trust":
		return s.rpcTrustHostKey(req.Args, target)
	case "ssh.ui_prefs":
		return s.rpcUIPrefs(ctx, req.Args, target)
	case "ssh.settings.get":
		return marshalRPC(s.currentSettings())
	case "ssh.settings.save":
		return s.rpcSettingsSave(ctx, req.Args, target)
	case "ssh.settings.reset":
		return s.rpcSettingsReset(ctx, target)
	case "ssh.visibility":
		return s.rpcVisibility(req.Args)
	case "ssh.import.local_list":
		return s.rpcImportLocalList()
	case "ssh.import.local_commit":
		return s.rpcImportLocalCommit(ctx, req.Args)
	case "ssh.import.xlsx_template":
		return s.rpcImportXLSXTemplate(req.Args)
	case "ssh.import.xlsx_preview":
		return s.rpcImportXLSXPreview(req.Args)
	case "ssh.import.xlsx_commit":
		return s.rpcImportXLSXCommit(ctx, req.Args)
	case "ssh.sftp.list":
		return s.rpcSFTPList(ctx, req.Args)
	case "ssh.sftp.upload":
		return s.rpcSFTPUpload(ctx, req.Args)
	case "ssh.sftp.download":
		return s.rpcSFTPDownload(ctx, req.Args)
	case "ssh.sftp.mkdir":
		return s.rpcSFTPMkdir(ctx, req.Args)
	case "ssh.sftp.rename":
		return s.rpcSFTPRename(ctx, req.Args)
	case "ssh.sftp.delete":
		return s.rpcSFTPDelete(ctx, req.Args)
	case "ssh.sftp.cancel":
		return s.rpcSFTPCancel(req.Args, target)
	case "ssh.batch.prepare":
		return s.rpcBatchPrepare(req.Args)
	case "ssh.batch.execute":
		return s.rpcBatchExecute(ctx, req.Args)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown ssh rpc method: "+req.Method)
	}
}

func decodeStrictArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "trailing data in rpc args")
	}
	return nil
}

func marshalRPC(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

func (s *Service) stateSnapshot(preferredConn, group, query string, host *pluginsdk.Host) map[string]any {
	hosts := s.core.Store().ListPublic(group, query)
	groups := s.core.Store().Groups()
	sessions := s.core.ListSessions()
	transfers := s.core.ListTransfers(preferredConn)

	s.mu.Lock()
	activeConn := selectActiveConn(preferredConn, s.activeConnID, sessions)
	s.activeConnID = activeConn
	metricsPaused := !s.metricsActive
	cfg := s.settings
	s.mu.Unlock()

	s.prefsMu.Lock()
	prefs := cloneUIPrefs(s.prefs)
	s.prefsMu.Unlock()

	return map[string]any{
		"locale":             s.currentLocale(host),
		"hosts":              hosts,
		"groups":             groups,
		"sessions":           sessions,
		"pendingConnections": s.listPendingConnects(),
		"transfers":          transfers,
		"activeConnectionId": activeConn,
		"metricsPaused":      metricsPaused,
		"pendingApprovals":   s.pendingApprovals.Load(),
		"recoveredNotice":    s.core.Store().RecoveredNotice(),
		"settings":           cfg,
		"pinnedHostIds":      prefs.PinnedHostIDs,
		"collapsedGroups":    prefs.CollapsedGroups,
		"assistantOpen":      prefs.AssistantOpen,
		"assistantWidth":     prefs.AssistantWidth,
		"assistantSessionId": prefs.AssistantSessionID,
		"sftpHeight":         prefs.SFTPHeight,
	}
}

func (s *Service) rpcState(ctx context.Context, raw json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		Group        string `json:"group,omitempty"`
		Query        string `json:"query,omitempty"`
		ConnectionID string `json:"connectionId,omitempty"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	_, _ = s.ensureAssistantSession(ctx, host)
	return marshalRPC(s.stateSnapshot(in.ConnectionID, in.Group, in.Query, host))
}

func (s *Service) rpcAssistantEnsure(ctx context.Context, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	sid, err := s.ensureAssistantSession(ctx, host)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return marshalRPC(map[string]any{"assistantSessionId": sid})
}

func (s *Service) ensureAssistantSession(ctx context.Context, host *pluginsdk.Host) (string, error) {
	if host == nil {
		return "", pluginapi.NewError(pluginapi.CodeProcessExited, "host transport unavailable")
	}
	s.assistantMu.Lock()
	defer s.assistantMu.Unlock()

	s.prefsMu.Lock()
	cur, _ := s.ensurePrefsLoadedLocked(ctx, host)
	s.prefsMu.Unlock()

	if existing := sanitizeAssistantSessionID(cur.AssistantSessionID); existing != "" {
		if s.isLiveOwnedAssistantSession(ctx, host, existing) {
			return existing, nil
		}
	}

	resolved := s.findExistingOwnedAssistantSession(ctx, host)
	if resolved == "" {
		launched, err := host.Subsessions().Launch(ctx, pluginapi.SubsessionLaunchRequest{
			Owner:     PluginID,
			Title:     copyForLocale(s.currentLocale(host)).assistantTitle,
			StartTurn: false,
		})
		if err != nil {
			return "", err
		}
		resolved = sanitizeAssistantSessionID(launched.SessionID)
		if resolved == "" {
			return "", pluginapi.NewError(pluginapi.CodeInvalidResult, "host returned empty assistant session id")
		}
	}

	snap, ver, changed, err := s.mutatePrefs(ctx, host, func(p *uiPrefs) bool {
		if p.AssistantSessionID == resolved {
			return false
		}
		p.AssistantSessionID = resolved
		return true
	})
	if err == nil && changed {
		s.publishEvent(ctx, "ssh.ui_prefs_updated", uiPrefsPayload(ver, snap))
	}
	return resolved, nil
}

func (s *Service) isLiveOwnedAssistantSession(ctx context.Context, host *pluginsdk.Host, sessionID string) bool {
	sid := sanitizeAssistantSessionID(sessionID)
	if sid == "" || host == nil {
		return false
	}
	payload, err := json.Marshal(map[string]string{"sessionId": sid})
	if err != nil {
		return false
	}
	res, err := host.Capability(ctx, pluginapi.CapSessionsRead, "get", "", sid, payload)
	if err != nil || len(bytes.TrimSpace(res.Data)) == 0 {
		return false
	}
	var env struct {
		Owner    string `json:"owner"`
		Archived bool   `json:"archived"`
		Session  *struct {
			Owner    string `json:"owner"`
			Archived bool   `json:"archived"`
		} `json:"session"`
	}
	if json.Unmarshal(res.Data, &env) != nil {
		return false
	}
	owner := strings.TrimSpace(env.Owner)
	archived := env.Archived
	if env.Session != nil {
		if o := strings.TrimSpace(env.Session.Owner); o != "" {
			owner = o
		}
		archived = env.Session.Archived
	}
	return !archived && strings.EqualFold(owner, PluginID)
}

func (s *Service) findExistingOwnedAssistantSession(ctx context.Context, host *pluginsdk.Host) string {
	if host == nil {
		return ""
	}
	includeArchived := false
	payload, err := json.Marshal(map[string]any{
		"limit":           200,
		"includeArchived": includeArchived,
	})
	if err != nil {
		return ""
	}
	res, err := host.Capability(ctx, pluginapi.CapSessionsRead, "list", "", "", payload)
	if err != nil || len(bytes.TrimSpace(res.Data)) == 0 {
		return ""
	}
	var env struct {
		Sessions []struct {
			ID       string `json:"id"`
			Owner    string `json:"owner"`
			Archived bool   `json:"archived"`
		} `json:"sessions"`
	}
	if json.Unmarshal(res.Data, &env) != nil {
		return ""
	}
	for _, item := range env.Sessions {
		if item.Archived || !strings.EqualFold(strings.TrimSpace(item.Owner), PluginID) {
			continue
		}
		if sid := sanitizeAssistantSessionID(item.ID); sid != "" {
			return sid
		}
	}
	return ""
}

func (s *Service) rpcDisconnect(raw json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		ConnectionID string `json:"connectionId"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	cid := strings.TrimSpace(in.ConnectionID)
	s.stopPTYBridge(cid)
	if err := s.core.Disconnect(cid); err != nil && !errors.Is(err, sshcore.ErrSessionNotFound) {
		return pluginapi.UIRPCResponse{}, err
	}
	s.mu.Lock()
	if s.activeConnID == cid {
		s.activeConnID = ""
	}
	s.mu.Unlock()
	s.publishEvent(context.Background(), "ssh.disconnected", map[string]any{
		"connectionId": cid,
		"manual":       true,
	})
	return marshalRPC(map[string]any{"ok": true, "message": copyForLocale(s.currentLocale(host)).msgDisconnected})
}

func (s *Service) rpcFocus(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		ConnectionID string `json:"connectionId"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	cid := strings.TrimSpace(in.ConnectionID)
	if cid == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "connectionId is required")
	}
	ls, ok := s.core.Pool().Get(cid)
	if !ok {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "session not found")
	}
	snap := ls.Snapshot()
	s.mu.Lock()
	s.activeConnID = snap.ConnectionID
	vis, foc := s.pageVisible, s.pageFocused
	s.mu.Unlock()
	s.applyMetricsVisibility(vis, foc, snap.ConnectionID)
	s.publishEvent(ctx, "ssh.focus_session", map[string]any{
		"activeConnectionId": snap.ConnectionID,
		"hostId":             snap.HostID,
	})
	return marshalRPC(map[string]any{"ok": true, "activeConnectionId": snap.ConnectionID})
}

func (s *Service) rpcHostSave(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in sshcore.HostInput
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	saved, err := s.core.Store().Upsert(ctx, in)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	s.publishEvent(ctx, "ssh.hosts_changed", map[string]any{"host": saved})
	return marshalRPC(saved)
}

func (s *Service) rpcHostRemove(ctx context.Context, raw json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		HostID string `json:"hostId"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	hid := strings.TrimSpace(in.HostID)
	if cancelled, remaining := s.cancelPendingConnect("", hid); len(cancelled) > 0 {
		for _, item := range cancelled {
			s.publishEvent(ctx, "ssh.connect_cancelled", map[string]any{
				"attemptId":          item.AttemptID,
				"hostId":             item.HostID,
				"pendingConnections": remaining,
			})
		}
	}
	s.core.DisconnectByHostID(hid)
	if err := s.core.Store().Delete(hid); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, err.Error())
	}
	s.prunePinnedHost(ctx, host, hid)
	s.publishEvent(ctx, "ssh.hosts_changed", map[string]any{"removedHostId": hid})
	return marshalRPC(map[string]any{"ok": true, "message": copyForLocale(s.currentLocale(host)).msgHostRemoved})
}

func (s *Service) rpcHostTest(ctx context.Context, raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in sshcore.TestHostInput
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	res, err := s.core.TestHost(ctx, in)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	return marshalRPC(res)
}

func (s *Service) rpcTrustHostKey(raw json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		Addr        string `json:"addr"`
		KeyType     string `json:"keyType"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.core.Store().TrustHostKey(in.Addr, in.KeyType, in.Fingerprint); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	s.publishEvent(context.Background(), "ssh.hosts_changed", map[string]any{"trustedAddr": in.Addr})
	return marshalRPC(map[string]any{"ok": true, "message": copyForLocale(s.currentLocale(host)).msgHostKeyTrusted})
}

func (s *Service) rpcVisibility(raw json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var in struct {
		Visible      bool   `json:"visible"`
		Focused      bool   `json:"focused"`
		ConnectionID string `json:"connectionId,omitempty"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	s.applyMetricsVisibility(in.Visible, in.Focused, in.ConnectionID)
	s.mu.Lock()
	active := s.metricsActive
	cid := s.activeConnID
	s.mu.Unlock()
	return marshalRPC(map[string]any{"ok": true, "metricsActive": active, "activeConnectionId": cid})
}

func (s *Service) rpcSettingsSave(ctx context.Context, raw json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		DefaultTimeoutSec      int    `json:"defaultTimeoutSec"`
		AutoPauseMetricsOnBlur bool   `json:"autoPauseMetricsOnBlur"`
		TerminalFontSize       int    `json:"terminalFontSize"`
		TerminalTheme          string `json:"terminalTheme,omitempty"`
		TerminalHighlight      *bool  `json:"terminalHighlight,omitempty"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	cb := copyForLocale(s.currentLocale(host))
	if in.DefaultTimeoutSec < MinCommandTimeoutSec || in.DefaultTimeoutSec > MaxCommandTimeoutSec {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, cb.errInvalidTimeout)
	}
	cur := s.currentSettings()
	themeID := cur.TerminalTheme
	if strings.TrimSpace(in.TerminalTheme) != "" {
		themeID = in.TerminalTheme
	}
	highlight := cur.TerminalHighlight
	if in.TerminalHighlight != nil {
		highlight = *in.TerminalHighlight
	}
	next := Settings{
		DefaultTimeoutSec:      in.DefaultTimeoutSec,
		AutoPauseMetricsOnBlur: in.AutoPauseMetricsOnBlur,
		TerminalFontSize:       in.TerminalFontSize,
		TerminalTheme:          themeID,
		TerminalHighlight:      highlight,
	}.Normalize()
	if err := saveSettings(ctx, host, next); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	s.mu.Lock()
	s.settings = next
	vis, foc, cid := s.pageVisible, s.pageFocused, s.activeConnID
	s.mu.Unlock()
	s.applyMetricsVisibility(vis, foc, cid)
	s.publishEvent(ctx, "ssh.settings_updated", next)
	return marshalRPC(map[string]any{"ok": true, "settings": next, "message": cb.msgSettingsSaved})
}

func (s *Service) rpcSettingsReset(ctx context.Context, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	next := DefaultSettings()
	if err := saveSettings(ctx, host, next); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	s.mu.Lock()
	s.settings = next
	vis, foc, cid := s.pageVisible, s.pageFocused, s.activeConnID
	s.mu.Unlock()
	s.applyMetricsVisibility(vis, foc, cid)
	s.publishEvent(ctx, "ssh.settings_updated", next)
	return marshalRPC(map[string]any{"ok": true, "settings": next, "message": copyForLocale(s.currentLocale(host)).msgSettingsReset})
}

func (s *Service) preloadPrefs(ctx context.Context, host *pluginsdk.Host) {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	_, _ = s.ensurePrefsLoadedLocked(ctx, host)
}

func (s *Service) ensurePrefsLoadedLocked(ctx context.Context, host *pluginsdk.Host) (uiPrefs, error) {
	if s.prefsLoaded {
		return cloneUIPrefs(s.prefs), nil
	}
	if host == nil {
		return cloneUIPrefs(uiPrefs{}), nil
	}
	raw, found, err := host.Store().Get(ctx, UIPrefsKVKey)
	if err != nil {
		return uiPrefs{}, err
	}
	loaded := cloneUIPrefs(uiPrefs{})
	if found && len(bytes.TrimSpace(raw)) > 0 {
		var stored uiPrefs
		if json.Unmarshal(raw, &stored) == nil {
			loaded = cloneUIPrefs(stored)
		}
	}
	s.prefs = loaded
	s.prefsLoaded = true
	return cloneUIPrefs(loaded), nil
}

func (s *Service) mutatePrefs(ctx context.Context, host *pluginsdk.Host, fn func(*uiPrefs) bool) (uiPrefs, uint64, bool, error) {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	prev, err := s.ensurePrefsLoadedLocked(ctx, host)
	if err != nil {
		return uiPrefs{}, 0, false, err
	}
	next := cloneUIPrefs(prev)
	if !fn(&next) {
		return prev, s.prefsVer, false, nil
	}
	next = cloneUIPrefs(next)
	if host != nil {
		if err := host.Store().Set(ctx, UIPrefsKVKey, next); err != nil {
			return prev, s.prefsVer, false, err
		}
	}
	s.prefs = next
	s.prefsVer++
	return cloneUIPrefs(next), s.prefsVer, true, nil
}

func (s *Service) prunePinnedHost(ctx context.Context, host *pluginsdk.Host, hostID string) {
	snap, ver, changed, err := s.mutatePrefs(ctx, host, func(cur *uiPrefs) bool {
		return setPrefKey(&cur.PinnedHostIDs, hostID, false)
	})
	if err == nil && changed {
		s.publishEvent(ctx, "ssh.ui_prefs_updated", uiPrefsPayload(ver, snap))
	}
}

func uiPrefsPayload(ver uint64, snap uiPrefs) map[string]any {
	return map[string]any{
		"version":            ver,
		"pinnedHostIds":      snap.PinnedHostIDs,
		"collapsedGroups":    snap.CollapsedGroups,
		"assistantOpen":      snap.AssistantOpen,
		"assistantWidth":     snap.AssistantWidth,
		"assistantSessionId": snap.AssistantSessionID,
		"sftpHeight":         snap.SFTPHeight,
	}
}

func (s *Service) rpcUIPrefs(ctx context.Context, raw json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var in struct {
		Op             string `json:"op"`
		HostID         string `json:"hostId,omitempty"`
		Pinned         *bool  `json:"pinned,omitempty"`
		GroupKey       string `json:"groupKey,omitempty"`
		Collapsed      *bool  `json:"collapsed,omitempty"`
		AssistantOpen  *bool  `json:"assistantOpen,omitempty"`
		AssistantWidth *int   `json:"assistantWidth,omitempty"`
		SFTPHeight     *int   `json:"sftpHeight,omitempty"`
	}
	if err := decodeStrictArgs(raw, &in); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	op := firstNonEmpty(in.Op, "get")
	var (
		snap    uiPrefs
		ver     uint64
		changed bool
		err     error
	)
	switch op {
	case "get":
		s.prefsMu.Lock()
		snap, err = s.ensurePrefsLoadedLocked(ctx, host)
		ver = s.prefsVer
		s.prefsMu.Unlock()
	case "toggle_pin":
		hid := strings.TrimSpace(in.HostID)
		if !isValidPrefKey(hid) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid hostId")
		}
		snap, ver, changed, err = s.mutatePrefs(ctx, host, func(cur *uiPrefs) bool {
			idx := slices.Index(cur.PinnedHostIDs, hid)
			return setPrefKey(&cur.PinnedHostIDs, hid, idx < 0)
		})
	case "set_group_collapsed":
		gk := strings.TrimSpace(in.GroupKey)
		if !isValidPrefKey(gk) || in.Collapsed == nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "groupKey and collapsed are required")
		}
		want := *in.Collapsed
		snap, ver, changed, err = s.mutatePrefs(ctx, host, func(cur *uiPrefs) bool {
			return setPrefKey(&cur.CollapsedGroups, gk, want)
		})
	case "set_assistant_open":
		if in.AssistantOpen == nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "assistantOpen is required")
		}
		want := *in.AssistantOpen
		snap, ver, changed, err = s.mutatePrefs(ctx, host, func(cur *uiPrefs) bool {
			if cur.AssistantOpen == want {
				return false
			}
			cur.AssistantOpen = want
			return true
		})
	case "set_assistant_width":
		if in.AssistantWidth == nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "assistantWidth is required")
		}
		want := normalizeAssistantWidth(*in.AssistantWidth)
		snap, ver, changed, err = s.mutatePrefs(ctx, host, func(cur *uiPrefs) bool {
			if cur.AssistantWidth == want {
				return false
			}
			cur.AssistantWidth = want
			return true
		})
	case "set_sftp_height":
		if in.SFTPHeight == nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "sftpHeight is required")
		}
		want := normalizeSFTPHeight(*in.SFTPHeight)
		snap, ver, changed, err = s.mutatePrefs(ctx, host, func(cur *uiPrefs) bool {
			if cur.SFTPHeight == want {
				return false
			}
			cur.SFTPHeight = want
			return true
		})
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported ssh.ui_prefs op")
	}
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	out := uiPrefsPayload(ver, snap)
	if changed {
		s.publishEvent(ctx, "ssh.ui_prefs_updated", out)
	}
	return marshalRPC(out)
}

func selectActiveConn(preferred, current string, sessions []sshcore.SessionSnapshot) string {
	has := func(id string) bool {
		if id == "" {
			return false
		}
		for _, ss := range sessions {
			if ss.ConnectionID == id {
				return true
			}
		}
		return false
	}
	if id := strings.TrimSpace(preferred); has(id) {
		return id
	}
	if id := strings.TrimSpace(current); has(id) {
		return id
	}
	for _, ss := range sessions {
		if ss.Connected {
			return ss.ConnectionID
		}
	}
	if len(sessions) > 0 {
		return sessions[0].ConnectionID
	}
	return ""
}
