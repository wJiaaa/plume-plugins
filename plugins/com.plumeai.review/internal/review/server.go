// server.go 实现 com.plumeai.review 的纯 v2 契约插件服务端装配（NewServer）：
// 承载启动期 KV 偏好加载、native_settings 设置交互、TSX 卡片状态查询与文件预览路由、
// StartPaneItem 发布以及会话删除/归档缓存清理。
package review

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	sideChatOwnerID     = "plume.side-chat"
	maxOpaqueSurfaceLen = 128
)

type reviewService struct {
	pluginID   string
	legacySeed *Settings

	readyOnce sync.Once
	readyCh   chan struct{}

	// 锁序：settingsMu（串行化 KV 写盘）-> opMu（串行化内存状态更新与递增 revision 的 ui.publish）；
	// mountMu 为独立叶子锁，仅短持保护 mountedSurfaces 与 unmountCount，严禁持锁做任何宿主 I/O。
	settingsMu sync.Mutex
	opMu       sync.Mutex
	mountMu    sync.Mutex

	host            *pluginsdk.Host
	locale          string
	settings        Settings
	briefs          map[string]BriefDetails
	briefsByCall    map[string]BriefDetails // sid + "\x00" + callID -> BriefDetails
	publishedItems  map[string]string       // sessionID -> StartPaneItem ID
	revs            map[string]uint64
	mountedSurfaces map[string]mountedSurface
	unmountCount    uint64
}

// NewServer 构造发行身份参数化的代码审阅纯契约插件服务端与对应 v2 清单。
// 首次激活时若插件 KV 无历史记录且 legacySeed 非空，将一次性写入 KV 并生效。
func NewServer(id pluginapi.Identity, legacySeed *Settings) (*pluginsdk.Server, pluginapi.Manifest) {
	srv, manifest, _ := newServerWithService(id, legacySeed)
	return srv, manifest
}

func newServerWithService(id pluginapi.Identity, legacySeed *Settings) (*pluginsdk.Server, pluginapi.Manifest, *reviewService) {
	normID := normalizeIdentity(id)
	manifest := buildManifest(normID)
	srv := pluginsdk.New(normID)

	svc := &reviewService{
		pluginID:        normID.ID,
		legacySeed:      cloneSettingsPtr(legacySeed),
		readyCh:         make(chan struct{}),
		locale:          srv.Locale(),
		settings:        Settings{DefaultEffort: DefaultEffort},
		briefs:          make(map[string]BriefDetails),
		briefsByCall:    make(map[string]BriefDetails),
		publishedItems:  make(map[string]string),
		revs:            make(map[string]uint64),
		mountedSurfaces: make(map[string]mountedSurface),
	}

	// 以下注册在未启动的新 Server 上仅校验静态非空回调与预校验 Schema，恒定成功。
	_ = srv.OnStarted(svc.handleStarted)
	if err := srv.Tool(BriefToolName, briefInputSchema, svc.handleBriefTool); err != nil {
		panic("review: register tool " + BriefToolName + ": " + err.Error())
	}
	_ = srv.OnCommandList(svc.handleCommandList)
	_ = srv.OnCommand(reviewCommandName, svc.handleReviewCommand)
	_ = srv.OnHook(string(pluginapi.EventSessionDeleted), svc.handleHookEvent)
	_ = srv.OnHook(string(pluginapi.EventSessionArchived), svc.handleHookEvent)
	_ = srv.OnSessionEvent(svc.handleSessionEvent)
	_ = srv.OnUIMount(svc.handleUIMount)
	_ = srv.OnUIUnmount(svc.handleUIUnmount)
	_ = srv.OnUIAction(svc.handleUIAction)
	_ = srv.OnUIRPC(svc.handleUIRPC)
	_ = srv.OnLocaleChanged(svc.handleLocaleChanged)

	return srv, manifest, svc
}

func (s *reviewService) handleStarted(ctx context.Context, host *pluginsdk.Host) {
	s.readyOnce.Do(func() {
		defer close(s.readyCh)

		loaded := s.loadOrMigrateSettings(ctx, host)
		s.opMu.Lock()
		s.host = host
		if host != nil {
			s.locale = host.Locale()
		}
		s.settings = loaded
		// 初始设置文档若遇连接关闭或尚未挂载，在后续 ui.mount / ui.action 中自动重试。
		_ = s.publishSettingsLocked(ctx, host)
		s.opMu.Unlock()
	})
}

func (s *reviewService) loadOrMigrateSettings(ctx context.Context, host *pluginsdk.Host) Settings {
	if host == nil {
		if s.legacySeed != nil {
			return Settings{DefaultEffort: s.legacySeed.EffectiveDefaultEffort()}
		}
		return Settings{DefaultEffort: DefaultEffort}
	}
	raw, found, err := host.Store().Get(ctx, settingsKVKey)
	if err == nil && found && len(bytes.TrimSpace(raw)) > 0 {
		var loaded Settings
		if json.Unmarshal(raw, &loaded) == nil {
			loaded.DefaultEffort = loaded.EffectiveDefaultEffort()
			return loaded
		}
	}
	if s.legacySeed != nil {
		seeded := Settings{DefaultEffort: s.legacySeed.EffectiveDefaultEffort()}
		if err == nil && !found {
			// 仅当 KV 尚无持久化记录时执行一次性旧偏好迁移，避免覆盖用户已在新 KV 中修改的配置。
			_ = host.Store().Set(ctx, settingsKVKey, seeded)
		}
		return seeded
	}
	return Settings{DefaultEffort: DefaultEffort}
}

func (s *reviewService) waitReady(ctx context.Context) error {
	select {
	case <-s.readyCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *reviewService) handleLocaleChanged(ctx context.Context, locale string, host *pluginsdk.Host) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.host == nil && host != nil {
		s.host = host
	}
	s.locale = locale
	if err := s.publishSettingsLocked(ctx, s.host); err != nil {
		return err
	}
	s.republishStartPaneItemsLocked(ctx)
	return nil
}

func (s *reviewService) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	var (
		ev    uischema.ActionEvent
		hasEv bool
	)
	if len(bytes.TrimSpace(req.Payload)) > 0 {
		decoded, err := pluginsdk.DecodeUIActionEvent(req)
		if err != nil {
			if req.ActionID != openIntentActionID && req.ActionID != openPreviewActionID {
				return err
			}
		} else {
			ev = decoded
			hasEv = true
		}
	}

	if hasEv && ev.Slot == uischema.SlotNativeSettings && ev.DocumentID == settingsDocID {
		return s.handleSettingsAction(ctx, ev.Values, host)
	}

	actionID := strings.TrimSpace(req.ActionID)
	if hasEv && strings.TrimSpace(ev.ActionID) != "" {
		actionID = strings.TrimSpace(ev.ActionID)
	}
	if actionID == openIntentActionID || actionID == openPreviewActionID || (hasEv && ev.Slot == uischema.SlotStartPaneItem) {
		var explicitPath, explicitSID, rawToken string
		if hasEv {
			// 可选载荷字段若非字符串则忽略并回退到会话缓存简报路径或默认 review/intent.md。
			explicitPath, _, _ = readStringValue(ev.Values, "path", "targetPath")
			explicitSID, _, _ = readStringValue(ev.Values, "sessionId")
			rawToken = strings.TrimSpace(ev.GestureToken)
		} else if len(bytes.TrimSpace(req.Payload)) > 0 {
			var direct struct {
				Path         string `json:"path,omitempty"`
				TargetPath   string `json:"targetPath,omitempty"`
				SessionID    string `json:"sessionId,omitempty"`
				GestureToken string `json:"gestureToken,omitempty"`
			}
			if json.Unmarshal(req.Payload, &direct) == nil {
				explicitPath = firstNonEmpty(direct.Path, direct.TargetPath)
				explicitSID = strings.TrimSpace(direct.SessionID)
				rawToken = strings.TrimSpace(direct.GestureToken)
			}
		}
		sid := firstNonEmpty(explicitSID, req.SessionID)
		targetPath := s.resolvePreviewPath(sid, explicitPath)
		return s.openFilePreview(ctx, host, sid, targetPath, strings.TrimSpace(rawToken))
	}
	return nil
}

func (s *reviewService) handleSettingsAction(ctx context.Context, values map[string]json.RawMessage, host *pluginsdk.Host) error {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	s.opMu.Lock()
	cur := s.settings
	targetHost := host
	if targetHost == nil {
		targetHost = s.host
	}
	s.opMu.Unlock()

	next, err := applySettingsAction(cur, values)
	if err != nil {
		return err
	}
	if targetHost != nil {
		if err := targetHost.Store().Set(ctx, settingsKVKey, next); err != nil {
			return err
		}
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.host == nil && targetHost != nil {
		s.host = targetHost
	}
	s.settings = next
	return s.publishSettingsLocked(ctx, s.host)
}

func (s *reviewService) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.waitReady(ctx); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	switch strings.TrimSpace(req.Method) {
	case briefStateRPCMethod:
		var args struct {
			SessionID string `json:"sessionId,omitempty"`
			CallID    string `json:"callId,omitempty"`
		}
		if len(bytes.TrimSpace(req.Args)) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid brief.state rpc args")
			}
		}
		sid := firstNonEmpty(args.SessionID, req.SessionID)
		callID := strings.TrimSpace(args.CallID)
		det, found := s.lookupBrief(sid, callID)
		resp := struct {
			Found   bool          `json:"found"`
			Details *BriefDetails `json:"details,omitempty"`
		}{Found: found}
		if found {
			detCopy := det
			resp.Details = &detCopy
		}
		encoded, err := json.Marshal(resp)
		if err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidResult, "failed to encode brief.state result")
		}
		return pluginapi.UIRPCResponse{Result: encoded}, nil
	case openPreviewActionID, openIntentActionID:
		var args struct {
			Path         string `json:"path,omitempty"`
			TargetPath   string `json:"targetPath,omitempty"`
			SessionID    string `json:"sessionId,omitempty"`
			GestureToken string `json:"gestureToken,omitempty"`
		}
		if len(bytes.TrimSpace(req.Args)) > 0 {
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid open preview rpc args")
			}
		}
		sid := firstNonEmpty(args.SessionID, req.SessionID)
		targetPath := s.resolvePreviewPath(sid, firstNonEmpty(args.Path, args.TargetPath))
		if err := s.openFilePreview(ctx, host, sid, targetPath, strings.TrimSpace(args.GestureToken)); err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
		encoded, err := json.Marshal(map[string]any{"ok": true, "path": targetPath})
		if err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidResult, "failed to encode rpc result")
		}
		return pluginapi.UIRPCResponse{Result: encoded}, nil
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "unknown ui rpc method")
	}
}

func (s *reviewService) lookupBrief(sessionID, callID string) (BriefDetails, bool) {
	sid := strings.TrimSpace(sessionID)
	cid := strings.TrimSpace(callID)
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if cid != "" {
		det, ok := s.briefsByCall[briefCallKey(sid, cid)]
		if ok && strings.TrimSpace(det.CallID) == cid {
			return det, true
		}
		return BriefDetails{}, false
	}
	if sid == "" {
		return BriefDetails{}, false
	}
	det, ok := s.briefs[sid]
	return det, ok
}

func (s *reviewService) handleHookEvent(ctx context.Context, ev pluginapi.HookEvent) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	return s.handleLifecycleCleanup(ctx, string(ev.Name), ev.SessionID, ev.Payload)
}

func (s *reviewService) handleSessionEvent(ctx context.Context, ev pluginapi.SessionEventBody) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	return s.handleLifecycleCleanup(ctx, ev.Event, ev.SessionID, ev.Payload)
}

func (s *reviewService) handleLifecycleCleanup(ctx context.Context, eventName, sessionID string, payload json.RawMessage) error {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	switch eventName {
	case string(pluginapi.EventSessionDeleted):
		s.clearSessionState(ctx, sid)
	case string(pluginapi.EventSessionArchived):
		var p struct {
			Archived *bool `json:"archived,omitempty"`
		}
		if len(bytes.TrimSpace(payload)) > 0 {
			// 载荷解析失败时保持 p.Archived == nil，按保守语义视为归档并清理缓存，避免遗留僵尸条目。
			_ = json.Unmarshal(payload, &p)
		}
		if p.Archived == nil || *p.Archived {
			s.clearSessionState(ctx, sid)
		}
	}
	return nil
}

func (s *reviewService) clearSessionState(ctx context.Context, sid string) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	delete(s.briefs, sid)
	prefix := sid + "\x00"
	for k := range s.briefsByCall {
		if strings.HasPrefix(k, prefix) {
			delete(s.briefsByCall, k)
		}
	}
	itemID, published := s.publishedItems[sid]
	if !published {
		return
	}
	if err := s.clearStartPaneItemLocked(ctx, sid, itemID); err == nil {
		delete(s.publishedItems, sid)
	}
}

func (s *reviewService) resolvePreviewPath(sessionID, explicitPath string) string {
	if p := strings.TrimSpace(explicitPath); p != "" {
		return filepath.ToSlash(p)
	}
	sid := strings.TrimSpace(sessionID)
	if sid != "" {
		s.opMu.Lock()
		det, ok := s.briefs[sid]
		s.opMu.Unlock()
		if ok && strings.TrimSpace(det.Path) != "" {
			return filepath.ToSlash(strings.TrimSpace(det.Path))
		}
	}
	return IntentRelPath
}

func (s *reviewService) openFilePreview(ctx context.Context, host *pluginsdk.Host, sessionID, targetPath, gestureToken string) error {
	// 因为 HostActionOpenPanel 属于敏感宿主导航动作（RequiresGesture()==true），
	// 所以此处严禁伪造手势令牌，缺失真实 gestureToken 时直接返回 CodeInvalidArgument。
	token := strings.TrimSpace(gestureToken)
	if token == "" {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "open file preview requires non-empty gestureToken")
	}
	targetHost := host
	if targetHost == nil {
		s.opMu.Lock()
		targetHost = s.host
		s.opMu.Unlock()
	}
	if targetHost == nil {
		return pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	payload := map[string]any{"path": targetPath}
	if sid := strings.TrimSpace(sessionID); sid != "" {
		payload["sessionId"] = sid
	}
	return targetHost.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenPanel,
		Target:       filePreviewTarget,
		Payload:      payload,
		GestureToken: token,
	})
}

func briefCallKey(sessionID, callID string) string {
	return strings.TrimSpace(sessionID) + "\x00" + strings.TrimSpace(callID)
}

func (s *reviewService) publishSettingsLocked(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	doc := buildSettingsDocument(s.locale, s.settings)
	return s.publishDocLocked(ctx, host, settingsDocID, settingsDocID, doc)
}

func (s *reviewService) publishStartPaneItemLocked(ctx context.Context, host *pluginsdk.Host, sid string, det BriefDetails) error {
	if host == nil || strings.TrimSpace(sid) == "" {
		return nil
	}
	item := buildStartPaneItem(s.locale, sid, det)
	s.revs[item.ID]++
	return host.PublishStartPaneItem(ctx, s.revs[item.ID], item)
}

func (s *reviewService) republishStartPaneItemsLocked(ctx context.Context) {
	if s.host == nil || len(s.publishedItems) == 0 {
		return
	}
	sids := make([]string, 0, len(s.publishedItems))
	for sid := range s.publishedItems {
		sids = append(sids, sid)
	}
	slices.Sort(sids)
	for _, sid := range sids {
		if det, ok := s.briefs[sid]; ok {
			// 语言切换时尽量刷新所有活跃开始页条目的展示文案，单条失败不中断其余会话更新。
			_ = s.publishStartPaneItemLocked(ctx, s.host, sid, det)
		}
	}
}

func (s *reviewService) clearStartPaneItemLocked(ctx context.Context, sid, itemID string) error {
	if s.host == nil {
		return nil
	}
	txt := textsForLocale(s.locale)
	// 因为宿主 uibatch 约定带 session:<sid>:<key> 作用域且 Disabled=true、无 Nodes 的合法文档为显式清空，
	// 所以此处携带最小合法 StartPaneItem 元信息并置 Disabled=true，以立即移除旧条目并归还配额。
	doc := uischema.Document{
		SchemaVersion: uischema.SchemaVersion,
		Slot:          uischema.SlotStartPaneItem,
		ID:            itemID,
		Disabled:      true,
		StartPaneItem: &uischema.StartPaneItem{
			ID:        itemID,
			Kind:      "review",
			Title:     txt.briefTitle,
			SessionID: sid,
		},
	}
	surfaceID := itemID
	if scoped := "session:" + sid + ":" + itemID; len(scoped) <= maxOpaqueSurfaceLen && !strings.ContainsAny(scoped, " \t\r\n") {
		surfaceID = scoped
	}
	return s.publishDocLocked(ctx, s.host, surfaceID, string(uischema.SlotStartPaneItem), doc)
}

func (s *reviewService) publishDocLocked(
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
