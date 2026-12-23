// service_rpc.go 实现 hooks.list / hooks.save / hooks.delete / hooks.toggle / hooks.trust /
// hooks.pending / hooks.runs / hooks.openSettings / hooks.copy 全部 ui.rpc 同步后端接口，并校验并发修改指纹。
package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	rpcHooksList         = "hooks.list"
	rpcHooksSave         = "hooks.save"
	rpcHooksDelete       = "hooks.delete"
	rpcHooksToggle       = "hooks.toggle"
	rpcHooksTrust        = "hooks.trust"
	rpcHooksPending      = "hooks.pending"
	rpcHooksRuns         = "hooks.runs"
	rpcHooksOpenSettings = "hooks.openSettings"
	rpcHooksCopy         = "hooks.copy"
)

func (s *Service) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	s.captureHost(host)
	switch req.Method {
	case rpcHooksList:
		return s.rpcList(ctx, req.Args, host)
	case rpcHooksSave:
		return s.rpcSave(ctx, req.Args, host)
	case rpcHooksDelete:
		return s.rpcDelete(ctx, req.Args, host)
	case rpcHooksToggle:
		return s.rpcToggle(ctx, req.Args, host)
	case rpcHooksTrust:
		return s.rpcTrust(ctx, req.Args, host)
	case rpcHooksPending:
		return s.rpcPending(ctx, req.Args, host)
	case rpcHooksRuns:
		return s.rpcRuns(ctx, req.Args, host)
	case rpcHooksOpenSettings:
		return s.rpcOpenSettings(ctx, req.Args, host)
	case rpcHooksCopy:
		return s.rpcCopy(ctx, req.Args, host)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown rpc method: "+req.Method)
	}
}

type listResponse struct {
	Scope        Scope                `json:"scope"`
	WorkspaceDir string               `json:"workspaceDir"`
	Projects     []ProjectChoice      `json:"projects"`
	Entries      []ResolvedHook       `json:"entries"`
	Inspection   *WorkspaceInspection `json:"inspection,omitempty"`
	LoadError    string               `json:"loadError,omitempty"`
}

func (s *Service) rpcList(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		Scope        string `json:"scope"`
		WorkspaceDir string `json:"workspaceDir"`
		ConsumeFocus bool   `json:"consumeFocus"`
	}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}

	projects, _ := fetchHostProjects(ctx, host)
	scope := Scope(strings.TrimSpace(args.Scope))
	if scope != ScopeProject {
		scope = ScopeUser
	}
	wsDir := strings.TrimSpace(args.WorkspaceDir)

	if args.ConsumeFocus {
		now := s.now()
		s.mu.Lock()
		focused := s.focusWorkspace
		focusedAt := s.focusWorkspaceAt
		s.focusWorkspace = ""
		s.focusWorkspaceAt = time.Time{}
		s.mu.Unlock()
		if focused != "" && !focusedAt.IsZero() && now.Sub(focusedAt) <= focusWorkspaceTTL {
			scope = ScopeProject
			wsDir = focused
		}
	}

	if scope == ScopeProject && wsDir == "" {
		if host != nil {
			if act, err := host.Sessions().Active(ctx); err == nil && strings.TrimSpace(act.CWD) != "" {
				wsDir = strings.TrimSpace(act.CWD)
			}
		}
		if wsDir == "" && len(projects) > 0 {
			wsDir = projects[0].RootPath
		}
	}
	if wsDir != "" && !projectListContains(projects, wsDir) {
		projects = append([]ProjectChoice{{
			ID:       "ws:" + filepath.Base(wsDir),
			Name:     filepath.Base(wsDir),
			RootPath: wsDir,
		}}, projects...)
	}

	resp := listResponse{
		Scope:        scope,
		WorkspaceDir: wsDir,
		Projects:     projects,
		Entries:      []ResolvedHook{},
	}

	if scope == ScopeUser {
		set, err := s.store.LoadUserHooks()
		if err != nil {
			resp.LoadError = err.Error()
			return marshalRPC(resp)
		}
		for _, ev := range AllEvents {
			for gIdx, grp := range set.Events[ev] {
				for hIdx, def := range grp.Hooks {
					resp.Entries = append(resp.Entries, ResolvedHook{
						Scope:       ScopeUser,
						Event:       ev,
						GroupIndex:  gIdx,
						HookIndex:   hIdx,
						Matcher:     grp.Matcher,
						Fingerprint: Fingerprint(ev, grp.Matcher, def),
						Trust:       TrustApproved,
						Definition:  def,
					})
				}
			}
		}
		return marshalRPC(resp)
	}

	if wsDir == "" {
		return marshalRPC(resp)
	}
	insp, snap := s.store.InspectWorkspace(wsDir)
	resp.Inspection = &insp
	if insp.LoadError != "" {
		resp.LoadError = insp.LoadError
		return marshalRPC(resp)
	}

	trustByFP := make(map[string]TrustStatus, len(insp.Trusted)+len(insp.Pending)+len(insp.Rejected))
	for _, item := range insp.Trusted {
		trustByFP[item.Fingerprint] = TrustApproved
	}
	for _, item := range insp.Pending {
		trustByFP[item.Fingerprint] = TrustPending
	}
	for _, item := range insp.Rejected {
		trustByFP[item.Fingerprint] = TrustRejected
	}
	for _, ev := range AllEvents {
		for gIdx, grp := range snap.Set.Events[ev] {
			for hIdx, def := range grp.Hooks {
				fp := Fingerprint(ev, grp.Matcher, def)
				st := TrustPending
				if saved, ok := trustByFP[fp]; ok {
					st = saved
				}
				resp.Entries = append(resp.Entries, ResolvedHook{
					Scope:       ScopeProject,
					Event:       ev,
					GroupIndex:  gIdx,
					HookIndex:   hIdx,
					Matcher:     grp.Matcher,
					Fingerprint: fp,
					Trust:       st,
					Definition:  def,
				})
			}
		}
	}
	return marshalRPC(resp)
}

func (s *Service) rpcSave(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		Scope           Scope          `json:"scope"`
		WorkspaceDir    string         `json:"workspaceDir"`
		Editing         bool           `json:"editing"`
		OrigEvent       Event          `json:"origEvent"`
		OrigGroupIndex  int            `json:"origGroupIndex"`
		OrigHookIndex   int            `json:"origHookIndex"`
		OrigFingerprint string         `json:"origFingerprint"`
		Event           Event          `json:"event"`
		Matcher         string         `json:"matcher"`
		Hook            HookDefinition `json:"hook"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid hooks.save payload")
	}
	if !IsValidEvent(args.Event) {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid hook event")
	}
	if err := ValidateMatcher(args.Matcher); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	if strings.TrimSpace(args.Hook.Command) == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "hook command is required")
	}
	if args.Hook.TimeoutSeconds < 0 || args.Hook.TimeoutSeconds > MaxConfigTimeoutSeconds {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("timeout must be between 1 and %d seconds", MaxConfigTimeoutSeconds))
	}
	for k := range args.Hook.Env {
		if strings.TrimSpace(k) == "" || strings.ContainsAny(k, "=\x00") {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("invalid env key %q", k))
		}
	}

	hookDef := args.Hook
	hookDef.Command = strings.TrimSpace(hookDef.Command)
	hookDef.Name = strings.TrimSpace(hookDef.Name)
	hookDef.Type = "command"
	if hookDef.Mode == ModeShell {
		hookDef.Args = nil
	}
	if hookDef.TimeoutSeconds <= 0 {
		hookDef.TimeoutSeconds = DefaultTimeoutSeconds
	}
	hookDef.Timeout = 0
	matcher := strings.TrimSpace(args.Matcher)

	scope := args.Scope
	if scope != ScopeProject {
		scope = ScopeUser
	}
	wsDir := strings.TrimSpace(args.WorkspaceDir)
	if scope == ScopeProject && wsDir == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "workspaceDir is required for project scope")
	}

	var set HookSet
	if scope == ScopeUser {
		loaded, err := s.store.LoadUserHooks()
		if err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		set = loaded
	} else {
		snap := LoadProjectSnapshot(wsDir)
		if snap.LoadError != "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, snap.LoadError)
		}
		set = snap.Set
	}

	if args.Editing {
		gIdx, hIdx, lerr := locateHookByIndexOrFingerprint(&set, args.OrigEvent, args.OrigGroupIndex, args.OrigHookIndex, args.OrigFingerprint)
		if lerr != nil {
			return pluginapi.UIRPCResponse{}, lerr
		}
		if !removeHookAt(&set, args.OrigEvent, gIdx, hIdx) {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "original hook entry not found")
		}
	}
	insertHookIntoSet(&set, args.Event, matcher, hookDef)

	savedFP := Fingerprint(args.Event, matcher, hookDef)
	if scope == ScopeUser {
		if err := s.store.SaveUserHooks(set); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
	} else {
		// 严格单条自动信任：仅批准本次明确新建/编辑的这一条指纹，绝不连带批准同文件中其他待审钩子。
		if err := s.store.SaveProjectHooks(wsDir, set, []string{savedFP}); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		s.refreshBannersForWorkspace(ctx, host, wsDir)
	}
	s.notifyTSXSurfaces(uiEventHooksUpdated, map[string]any{"scope": scope, "workspaceDir": wsDir})
	return marshalRPC(map[string]any{"ok": true, "fingerprint": savedFP})
}

func (s *Service) rpcDelete(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		Scope           Scope  `json:"scope"`
		WorkspaceDir    string `json:"workspaceDir"`
		Event           Event  `json:"event"`
		GroupIndex      int    `json:"groupIndex"`
		HookIndex       int    `json:"hookIndex"`
		OrigFingerprint string `json:"origFingerprint"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid hooks.delete payload")
	}
	scope := args.Scope
	if scope != ScopeProject {
		scope = ScopeUser
	}
	wsDir := strings.TrimSpace(args.WorkspaceDir)
	var set HookSet
	if scope == ScopeUser {
		loaded, err := s.store.LoadUserHooks()
		if err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		set = loaded
	} else {
		if wsDir == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "workspaceDir is required")
		}
		snap := LoadProjectSnapshot(wsDir)
		if snap.LoadError != "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, snap.LoadError)
		}
		set = snap.Set
	}

	gIdx, hIdx, lerr := locateHookByIndexOrFingerprint(&set, args.Event, args.GroupIndex, args.HookIndex, args.OrigFingerprint)
	if lerr != nil {
		return pluginapi.UIRPCResponse{}, lerr
	}
	if !removeHookAt(&set, args.Event, gIdx, hIdx) {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "hook entry not found")
	}
	if scope == ScopeUser {
		if err := s.store.SaveUserHooks(set); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
	} else {
		// 删除操作不连带批准任何其余项目钩子。
		if err := s.store.SaveProjectHooks(wsDir, set, nil); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		s.refreshBannersForWorkspace(ctx, host, wsDir)
	}
	s.notifyTSXSurfaces(uiEventHooksUpdated, map[string]any{"scope": scope, "workspaceDir": wsDir})
	return marshalRPC(map[string]any{"ok": true})
}

func (s *Service) rpcToggle(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		Scope           Scope  `json:"scope"`
		WorkspaceDir    string `json:"workspaceDir"`
		Event           Event  `json:"event"`
		GroupIndex      int    `json:"groupIndex"`
		HookIndex       int    `json:"hookIndex"`
		OrigFingerprint string `json:"origFingerprint"`
		Enabled         bool   `json:"enabled"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid hooks.toggle payload")
	}
	scope := args.Scope
	if scope != ScopeProject {
		scope = ScopeUser
	}
	wsDir := strings.TrimSpace(args.WorkspaceDir)
	var set HookSet
	if scope == ScopeUser {
		loaded, err := s.store.LoadUserHooks()
		if err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		set = loaded
	} else {
		snap := LoadProjectSnapshot(wsDir)
		if snap.LoadError != "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, snap.LoadError)
		}
		set = snap.Set
	}

	gIdx, hIdx, lerr := locateHookByIndexOrFingerprint(&set, args.Event, args.GroupIndex, args.HookIndex, args.OrigFingerprint)
	if lerr != nil {
		return pluginapi.UIRPCResponse{}, lerr
	}
	groups := set.Events[args.Event]
	en := args.Enabled
	groups[gIdx].Hooks[hIdx].Enabled = &en
	set.Events[args.Event] = groups

	if scope == ScopeUser {
		if err := s.store.SaveUserHooks(set); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
	} else {
		// 切换启停不影响指纹，也不连带批准其余条目。
		if err := s.store.SaveProjectHooks(wsDir, set, nil); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		s.refreshBannersForWorkspace(ctx, host, wsDir)
	}
	s.notifyTSXSurfaces(uiEventHooksUpdated, map[string]any{"scope": scope, "workspaceDir": wsDir})
	return marshalRPC(map[string]any{"ok": true})
}

func (s *Service) rpcTrust(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		WorkspaceDir string   `json:"workspaceDir"`
		Fingerprint  string   `json:"fingerprint"`
		Fingerprints []string `json:"fingerprints"`
		Action       string   `json:"action"` // "approve" | "reject" | "revoke"
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid hooks.trust payload")
	}
	wsDir := strings.TrimSpace(args.WorkspaceDir)
	if wsDir == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "workspaceDir is required")
	}
	fps := append([]string(nil), args.Fingerprints...)
	if fp := strings.TrimSpace(args.Fingerprint); fp != "" {
		fps = append(fps, fp)
	}
	if len(fps) == 0 {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "at least one fingerprint is required")
	}

	action := strings.ToLower(strings.TrimSpace(args.Action))
	for _, fp := range fps {
		var err error
		switch action {
		case "approve":
			err = s.store.Approve(wsDir, fp)
		case "reject":
			err = s.store.Reject(wsDir, fp)
		case "revoke":
			err = s.store.Revoke(wsDir, fp)
		default:
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid trust action: "+action)
		}
		if err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
	}

	s.refreshBannersForWorkspace(ctx, host, wsDir)
	s.notifyTSXSurfaces(uiEventHooksUpdated, map[string]any{"scope": ScopeProject, "workspaceDir": wsDir})
	insp, _ := s.store.InspectWorkspace(wsDir)
	return marshalRPC(map[string]any{
		"ok":           true,
		"pendingCount": len(insp.Pending),
		"pending":      insp.Pending,
	})
}

func (s *Service) rpcPending(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		SessionID    string `json:"sessionId"`
		WorkspaceDir string `json:"workspaceDir"`
	}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	sid := strings.TrimSpace(args.SessionID)
	// 防御宿主旧路径将 modal slot ID 当成 sessionId 透传的边界情况。
	if sid == "" || sid == slotIDPendingModal {
		sid = s.getLastModalSession(slotIDPendingModal)
		if sid == "" && host != nil {
			if act, err := host.Sessions().Active(ctx); err == nil {
				sid = strings.TrimSpace(act.SessionID)
			}
		}
	}
	wsDir := strings.TrimSpace(args.WorkspaceDir)
	if wsDir == "" {
		wsDir = s.resolveWorkspaceForSession(ctx, host, sid)
	}
	if wsDir == "" {
		return marshalRPC(map[string]any{
			"sessionId":    sid,
			"workspaceDir": "",
			"configPath":   "",
			"pending":      []ResolvedHook{},
		})
	}
	insp, _ := s.store.InspectWorkspace(wsDir)
	pending := insp.Pending
	if pending == nil {
		pending = []ResolvedHook{}
	}
	return marshalRPC(map[string]any{
		"sessionId":    sid,
		"workspaceDir": wsDir,
		"configPath":   insp.ConfigPath,
		"pending":      pending,
		"loadError":    insp.LoadError,
	})
}

func (s *Service) rpcRuns(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		SessionID string `json:"sessionId"`
		Query     string `json:"query"`
		Status    string `json:"status"`
		Event     string `json:"event"`
		Offset    int    `json:"offset"`
		Limit     int    `json:"limit"`
	}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	sid := strings.TrimSpace(args.SessionID)
	// 防御宿主旧路径将 modal slot ID 当成 sessionId 透传的边界情况。
	if sid == "" || sid == slotIDRunsModal {
		sid = s.getLastModalSession(slotIDRunsModal)
		if sid == "" && host != nil {
			if act, err := host.Sessions().Active(ctx); err == nil {
				sid = strings.TrimSpace(act.SessionID)
			}
		}
	}
	page := s.engine.Records().Query(RecordQuery{
		SessionID: sid,
		Query:     args.Query,
		Status:    RunStatus(strings.TrimSpace(args.Status)),
		Event:     Event(strings.TrimSpace(args.Event)),
		Offset:    args.Offset,
		Limit:     args.Limit,
	})
	return marshalRPC(page)
}

func (s *Service) rpcOpenSettings(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		WorkspaceDir string `json:"workspaceDir"`
		GestureToken string `json:"gestureToken"`
	}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	if ws := strings.TrimSpace(args.WorkspaceDir); ws != "" {
		s.mu.Lock()
		s.focusWorkspace = ws
		s.focusWorkspaceAt = s.now()
		s.mu.Unlock()
		s.notifyTSXSurfaces(uiEventHooksUpdated, map[string]any{"focusWorkspace": ws})
	}
	if host == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, "host unavailable")
	}
	if err := host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenPanel,
		Target:       "settings",
		GestureToken: strings.TrimSpace(args.GestureToken),
	}); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return marshalRPC(map[string]any{"ok": true})
}

func (s *Service) rpcCopy(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid copy payload")
	}
	if host == nil {
		return pluginapi.UIRPCResponse{}, errors.New("host unavailable")
	}
	if err := host.Clipboard().WriteText(ctx, args.Text); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return marshalRPC(map[string]any{"ok": true})
}

func fetchHostProjects(ctx context.Context, host *pluginsdk.Host) ([]ProjectChoice, error) {
	if host == nil {
		return []ProjectChoice{}, nil
	}
	res, err := host.Capability(ctx, pluginapi.CapSessionsRead, "projects", "", "", nil)
	if err != nil || len(res.Data) == 0 {
		return []ProjectChoice{}, err
	}
	var env struct {
		Projects []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Path string `json:"path"`
			Root string `json:"root"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(res.Data, &env); err != nil {
		return []ProjectChoice{}, err
	}
	out := make([]ProjectChoice, 0, len(env.Projects))
	for _, p := range env.Projects {
		root := firstNonEmpty(p.Path, p.Root)
		if root == "" {
			continue
		}
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = filepath.Base(root)
		}
		out = append(out, ProjectChoice{
			ID:       firstNonEmpty(strings.TrimSpace(p.ID), root),
			Name:     name,
			RootPath: root,
		})
	}
	return out, nil
}

func projectListContains(list []ProjectChoice, root string) bool {
	target := canonicalPath(root)
	for _, p := range list {
		if canonicalPath(p.RootPath) == target {
			return true
		}
	}
	return false
}

// locateHookByIndexOrFingerprint 按索引定位目标钩子，并在提供 origFingerprint 时校验内容指纹，
// 防止 .plume/config.json 被外部工具并发修改后误删/误改错行。
func locateHookByIndexOrFingerprint(set *HookSet, ev Event, gIdx, hIdx int, origFP string) (int, int, error) {
	if set == nil || set.Events == nil {
		return -1, -1, pluginapi.NewError(pluginapi.CodeNotFound, "hook entry not found")
	}
	groups := set.Events[ev]
	fp := strings.TrimSpace(origFP)
	inBounds := gIdx >= 0 && gIdx < len(groups) && hIdx >= 0 && hIdx < len(groups[gIdx].Hooks)
	if fp == "" {
		if !inBounds {
			return -1, -1, pluginapi.NewError(pluginapi.CodeNotFound, "hook entry not found")
		}
		return gIdx, hIdx, nil
	}
	if inBounds {
		if Fingerprint(ev, groups[gIdx].Matcher, groups[gIdx].Hooks[hIdx]) == fp {
			return gIdx, hIdx, nil
		}
	}
	matchedG, matchedH, matches := -1, -1, 0
	for gi, grp := range groups {
		for hi, def := range grp.Hooks {
			if Fingerprint(ev, grp.Matcher, def) == fp {
				matchedG, matchedH = gi, hi
				matches++
			}
		}
	}
	if matches == 1 {
		return matchedG, matchedH, nil
	}
	return -1, -1, pluginapi.NewError(pluginapi.CodeHandlerError, "hook configuration changed externally; refresh and retry")
}

func removeHookAt(set *HookSet, ev Event, gIdx, hIdx int) bool {
	if set == nil || set.Events == nil {
		return false
	}
	groups := set.Events[ev]
	if gIdx < 0 || gIdx >= len(groups) {
		return false
	}
	hooks := groups[gIdx].Hooks
	if hIdx < 0 || hIdx >= len(hooks) {
		return false
	}
	hooks = append(hooks[:hIdx], hooks[hIdx+1:]...)
	if len(hooks) == 0 {
		groups = append(groups[:gIdx], groups[gIdx+1:]...)
	} else {
		groups[gIdx].Hooks = hooks
	}
	if len(groups) == 0 {
		delete(set.Events, ev)
	} else {
		set.Events[ev] = groups
	}
	return true
}

func insertHookIntoSet(set *HookSet, ev Event, matcher string, def HookDefinition) {
	if set.Events == nil {
		set.Events = map[Event][]MatcherGroup{}
	}
	groups := set.Events[ev]
	for i := range groups {
		if strings.TrimSpace(groups[i].Matcher) == matcher {
			groups[i].Hooks = append(groups[i].Hooks, def)
			set.Events[ev] = groups
			return
		}
	}
	set.Events[ev] = append(groups, MatcherGroup{
		Matcher: matcher,
		Hooks:   []HookDefinition{def},
	})
}

func marshalRPC(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}
