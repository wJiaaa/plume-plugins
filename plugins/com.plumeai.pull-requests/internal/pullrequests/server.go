// server.go 实现 com.plumeai.pull-requests 纯 v2 外部市场插件服务端装配、跨表面事件广播与环境区/开始页发布。
package pullrequests

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

type pluginServer struct {
	service *Service

	readyOnce sync.Once
	readyCh   chan struct{}

	// 锁序：actionMu（串行化账号管理 RPC 变更）-> opMu（保护 locale/revs/selectedItemID 与递增 ui.publish）。
	// mountMu 为叶子锁（仅保护 mountedSurfaces/unmountCount），绝不在持 mountMu 时获取 opMu/actionMu 或调用 cancel。
	// 严禁在持有 opMu 期间调用远程网络请求（Verify / RefreshAll）。
	actionMu    sync.Mutex
	opMu        sync.Mutex
	mountMu     sync.Mutex
	assistantMu sync.Mutex

	host               *pluginsdk.Host
	lifeCtx            context.Context
	locale             string
	lastCWD            string
	selectedItemID     string
	assistantSessionID string
	envMounted         bool
	startPanePublished bool
	lastBadgeCount     int
	badgeSynced        bool
	revs               map[string]uint64
	mountedSurfaces    map[string]mountedSurface
	unmountCount       uint64
}

// NewServer 构造发行身份参数化的多平台拉取请求市场插件服务端与对应 v2 清单。
func NewServer(id pluginapi.Identity) (*pluginsdk.Server, pluginapi.Manifest) {
	normID := normalizeIdentity(id)
	manifest := buildManifest(normID)
	srv := pluginsdk.New(normID)

	ps := &pluginServer{
		service:         NewService(time.Now),
		readyCh:         make(chan struct{}),
		locale:          srv.Locale(),
		revs:            make(map[string]uint64),
		mountedSurfaces: make(map[string]mountedSurface),
	}

	// 以下注册在未启动的新 Server 上仅校验静态非空回调与预校验 Schema，恒定成功。
	_ = srv.OnStarted(ps.handleStarted)
	if err := srv.Tool(ToolReadPullRequest, readPRInputSchema, ps.handleReadPRTool); err != nil {
		panic("pullrequests: register tool " + ToolReadPullRequest + ": " + err.Error())
	}
	_ = srv.OnUIMount(ps.handleUIMount)
	_ = srv.OnUIUnmount(ps.handleUIUnmount)
	_ = srv.OnUIAction(ps.handleUIAction)
	_ = srv.OnUIRPC(ps.handleUIRPC)
	_ = srv.OnLocaleChanged(ps.handleLocaleChanged)

	return srv, manifest
}

func (s *pluginServer) handleStarted(ctx context.Context, host *pluginsdk.Host) {
	s.readyOnce.Do(func() {
		defer close(s.readyCh)

		// 启动阶段仅从插件 KV 恢复账号元数据与已读签名，不主动解密令牌或阻塞等待外网请求。
		_ = s.service.Load(ctx, host)

		s.opMu.Lock()
		s.host = host
		s.lifeCtx = ctx
		if host != nil {
			s.locale = host.Locale()
		}
		s.opMu.Unlock()
	})
}

func (s *pluginServer) waitReady(ctx context.Context) error {
	select {
	case <-s.readyCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *pluginServer) effectiveHost(host *pluginsdk.Host) *pluginsdk.Host {
	if host != nil {
		return host
	}
	s.opMu.Lock()
	h := s.host
	s.opMu.Unlock()
	return h
}

func (s *pluginServer) lifecycleContext() context.Context {
	s.opMu.Lock()
	ctx := s.lifeCtx
	s.opMu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (s *pluginServer) afterBackgroundRefresh(ctx context.Context, host *pluginsdk.Host, detached bool) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	targetHost := s.effectiveHost(host)
	if targetHost == nil {
		return
	}
	var tsxTargets []mountedTSXSurfaceTarget
	if detached {
		tsxTargets = s.mountedTSXSurfacesSnapshot()
	}
	s.opMu.Lock()
	_ = s.publishAllSurfacesLocked(ctx, targetHost)
	if detached && len(tsxTargets) > 0 {
		s.publishSurfaceEventLocked(ctx, targetHost, tsxTargets, eventPRUpdated, json.RawMessage(`{}`))
	}
	s.opMu.Unlock()
	s.syncWaitingReviewBadge(ctx, targetHost)
}

func (s *pluginServer) broadcastEvent(ctx context.Context, host *pluginsdk.Host, eventName string, payload any) {
	targetHost := s.effectiveHost(host)
	if targetHost == nil {
		return
	}
	raw := json.RawMessage(`{}`)
	if payload != nil {
		if encoded, err := json.Marshal(payload); err == nil {
			raw = encoded
		}
	}
	targets := s.mountedTSXSurfacesSnapshot()
	if len(targets) == 0 {
		return
	}
	s.opMu.Lock()
	s.publishSurfaceEventLocked(ctx, targetHost, targets, eventName, raw)
	s.opMu.Unlock()
}

const assistantSessionKVKey = "assistant_session"

func sanitizeAssistantSessionID(raw string) string {
	sid := strings.TrimSpace(raw)
	if sid == "" || len(sid) > 128 || strings.Contains(sid, "..") {
		return ""
	}
	for i := 0; i < len(sid); i++ {
		c := sid[i]
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' || c == ' ' || c == '\t' {
			return ""
		}
	}
	return sid
}

func (s *pluginServer) ensureAssistantSession(ctx context.Context, host *pluginsdk.Host) (string, error) {
	targetHost := s.effectiveHost(host)
	if targetHost == nil {
		return "", pluginapi.NewError(pluginapi.CodeProcessExited, "host transport unavailable")
	}
	s.assistantMu.Lock()
	defer s.assistantMu.Unlock()

	cur := sanitizeAssistantSessionID(s.assistantSessionID)
	if cur == "" {
		if raw, found, err := targetHost.Store().Get(ctx, assistantSessionKVKey); err == nil && found && len(bytes.TrimSpace(raw)) > 0 {
			var saved string
			if json.Unmarshal(raw, &saved) == nil {
				cur = sanitizeAssistantSessionID(saved)
			}
		}
	}
	if cur != "" && s.isLiveOwnedAssistantSession(ctx, targetHost, cur) {
		s.assistantSessionID = cur
		return cur, nil
	}

	resolved := s.findExistingOwnedAssistantSession(ctx, targetHost)
	if resolved == "" {
		launched, err := targetHost.Subsessions().Launch(ctx, pluginapi.SubsessionLaunchRequest{
			Owner:     PluginID,
			Title:     textsForLocale(s.currentLocale(targetHost)).assistantTitle,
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
	s.assistantSessionID = resolved
	_ = targetHost.Store().Set(ctx, assistantSessionKVKey, resolved)
	return resolved, nil
}

func (s *pluginServer) isLiveOwnedAssistantSession(ctx context.Context, host *pluginsdk.Host, sessionID string) bool {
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

func (s *pluginServer) findExistingOwnedAssistantSession(ctx context.Context, host *pluginsdk.Host) string {
	if host == nil {
		return ""
	}
	payload, err := json.Marshal(map[string]any{
		"limit":           200,
		"includeArchived": false,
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

func (s *pluginServer) publishSurfaceEventLocked(
	ctx context.Context,
	host *pluginsdk.Host,
	targets []mountedTSXSurfaceTarget,
	eventName string,
	payload json.RawMessage,
) {
	if host == nil || len(targets) == 0 || strings.TrimSpace(eventName) == "" {
		return
	}
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}
	for _, t := range targets {
		revKey := "event:" + t.SurfaceID + ":" + eventName
		s.revs[revKey]++
		// 单个表面推送失败不影响其余已挂载表面接收刷新信号。
		_ = host.PublishUI(ctx, pluginapi.UIPublishBody{
			SurfaceID: t.SurfaceID,
			SlotID:    t.SlotID,
			MountSeq:  t.MountSeq,
			Revision:  s.revs[revKey],
			Event:     eventName,
			Payload:   payload,
		})
	}
}

func (s *pluginServer) currentLocale(host *pluginsdk.Host) string {
	s.opMu.Lock()
	loc := s.locale
	s.opMu.Unlock()
	if loc == "" && host != nil {
		loc = host.Locale()
	}
	return loc
}

func (s *pluginServer) handleLocaleChanged(ctx context.Context, locale string, host *pluginsdk.Host) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	targetHost := s.effectiveHost(host)
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.host == nil && targetHost != nil {
		s.host = targetHost
	}
	s.locale = locale
	if s.envMounted {
		_ = s.publishEnvSectionLocked(ctx, targetHost)
	}
	if s.startPanePublished {
		_ = s.publishStartPaneLocked(ctx, targetHost)
	}
	return nil
}

func (s *pluginServer) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	targetHost := s.effectiveHost(host)

	var (
		ev    uischema.ActionEvent
		hasEv bool
	)
	if len(bytes.TrimSpace(req.Payload)) > 0 {
		decoded, err := pluginsdk.DecodeUIActionEvent(req)
		if err != nil {
			if req.ActionID != actionOpenPRPage && req.ActionID != actionOpenEnvPR {
				return err
			}
		} else {
			ev = decoded
			hasEv = true
		}
	}

	actionID := strings.TrimSpace(req.ActionID)
	if hasEv && strings.TrimSpace(ev.ActionID) != "" {
		actionID = strings.TrimSpace(ev.ActionID)
	}
	if actionID == actionOpenPRPage || actionOpenEnvPR == actionID ||
		(hasEv && (ev.Slot == uischema.SlotEnvSection || ev.Slot == uischema.SlotStartPaneItem)) {
		gesture := ""
		if hasEv {
			gesture = strings.TrimSpace(ev.GestureToken)
		} else if len(bytes.TrimSpace(req.Payload)) > 0 {
			var direct struct {
				GestureToken string `json:"gestureToken,omitempty"`
			}
			if json.Unmarshal(req.Payload, &direct) == nil {
				gesture = strings.TrimSpace(direct.GestureToken)
			}
		}
		return s.openPullRequestsPage(ctx, targetHost, gesture)
	}
	return nil
}

func (s *pluginServer) openPullRequestsPage(ctx context.Context, host *pluginsdk.Host, gestureToken string) error {
	token := strings.TrimSpace(gestureToken)
	if token == "" {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "open pull requests page requires non-empty gestureToken")
	}
	if host == nil {
		return pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	return host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenPanel,
		Target:       RailPageID,
		GestureToken: token,
	})
}

func (s *pluginServer) publishAllSurfacesLocked(ctx context.Context, host *pluginsdk.Host) error {
	if s.envMounted {
		_ = s.publishEnvSectionLocked(ctx, host)
	}
	_ = s.publishStartPaneLocked(ctx, host)
	return nil
}

// syncWaitingReviewBadge 将当前快照的待审 PR 数量经 HostActionSetBadge 同步至宿主侧栏角标。
func (s *pluginServer) syncWaitingReviewBadge(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	count := s.service.Snapshot().WaitingReviewCount()
	s.opMu.Lock()
	if s.lastBadgeCount == count && (s.badgeSynced || count == 0) {
		s.opMu.Unlock()
		return
	}
	s.opMu.Unlock()
	if err := host.HostAction(ctx, uischema.HostAction{
		Kind:   uischema.HostActionSetBadge,
		Target: RailPageID,
		Payload: map[string]any{
			"count": count,
		},
	}); err != nil {
		return
	}
	s.opMu.Lock()
	s.lastBadgeCount = count
	s.badgeSynced = true
	s.opMu.Unlock()
}

func (s *pluginServer) publishEnvSectionLocked(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	snap := s.service.Snapshot()
	repoHead := s.service.LastRepoHead()

	var matched *PRSummary
	repoCount := 0
	if repoHead.OriginURL != "" {
		if pr, ok := MatchAuthoredPRForRepo(snap.Items, repoHead.OriginURL, repoHead.Branch); ok {
			cp := pr
			matched = &cp
		}
		for i := range snap.Items {
			pr := snap.Items[i]
			if MatchRemoteToPR(repoHead.OriginURL, pr.BaseURL, pr.RepoFullName) {
				repoCount++
				if matched == nil {
					cp := pr
					matched = &cp
				}
			}
		}
	}
	doc := buildEnvSectionDocument(s.locale, matched, repoCount)
	return s.publishDocLocked(ctx, host, envSlotID, envSlotID, doc)
}

func (s *pluginServer) publishStartPaneLocked(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	snap := s.service.Snapshot()
	unread := 0
	for _, it := range snap.Items {
		if s.service.Store().IsUnread(it) {
			unread++
		}
	}
	item, ok := buildStartPaneItem(s.locale, snap.Items, unread, s.service.LastRepoHead())
	if !ok {
		if !s.startPanePublished {
			return nil
		}
		s.startPanePublished = false
		return s.clearStartPaneLocked(ctx, host)
	}
	s.revs[startPaneSlotID]++
	if err := host.PublishStartPaneItem(ctx, s.revs[startPaneSlotID], item); err != nil {
		return err
	}
	s.startPanePublished = true
	return nil
}

func (s *pluginServer) clearStartPaneLocked(ctx context.Context, host *pluginsdk.Host) error {
	txt := textsForLocale(s.locale)
	doc := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotStartPaneItem,
		ID:            startPaneSlotID,
		Disabled:      true,
		StartPaneItem: &uischema.StartPaneItem{
			ID:           startPaneSlotID,
			Kind:         startPaneKindPR,
			Title:        txt.startPaneTitle,
			TargetSlotID: RailPageID,
		},
	}
	return s.publishDocLocked(ctx, host, startPaneSlotID, string(uischema.SlotStartPaneItem), doc)
}

func (s *pluginServer) publishDocLocked(
	ctx context.Context,
	host *pluginsdk.Host,
	surfaceID, slotID string,
	doc uischema.Document,
) error {
	if host == nil {
		return nil
	}
	if err := doc.Validate(); err != nil {
		return err
	}
	rawDoc, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if len(rawDoc) > uischema.MaxDocumentBytes {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "ui document exceeds 64 KiB limit")
	}
	s.revs[doc.ID]++
	return host.PublishUI(ctx, pluginapi.UIPublishBody{
		SurfaceID: surfaceID,
		SlotID:    slotID,
		Revision:  s.revs[doc.ID],
		Document:  rawDoc,
	})
}

func extractCWDFromContext(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var obj struct {
		CWD string `json:"cwd,omitempty"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	return strings.TrimSpace(obj.CWD)
}
