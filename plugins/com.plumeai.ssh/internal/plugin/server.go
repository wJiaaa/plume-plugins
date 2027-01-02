// server.go 装配 com.plumeai.ssh 插件服务端、生命周期钩子、审批角标/通知中心与 UI 事件广播。
package sshplugin

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.ssh/internal/sshcore"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

// Options 配置独立 SSH 插件实例的数据目录与可选测试参数。
type Options struct {
	DataDir         string
	MetricsInterval time.Duration
	DialTimeout     time.Duration
	Sealer          sshcore.Sealer
}

type mountedSurface struct {
	SurfaceID string
	SlotID    string
	Kind      pluginapi.UISlotKind
	MountSeq  uint64
}

// Service 持有 com.plumeai.ssh 插件运行时 Server、纯 Go SSH 核心与终端流桥接状态。
type Service struct {
	srv     *pluginsdk.Server
	core    *sshcore.Service
	lifeCtx context.Context
	cancel  context.CancelFunc

	readyOnce sync.Once
	readyCh   chan struct{}

	mu              sync.Mutex
	host            *pluginsdk.Host
	locale          string
	settings        Settings
	mountedSurfaces map[string]mountedSurface
	pageVisible     bool
	pageFocused     bool
	metricsActive   bool
	activeConnID    string
	lastBadgeCount  int
	hasBadgeSynced  bool

	pendingApprovals atomic.Int32

	pubMu sync.Mutex
	revs  map[string]uint64

	prefsMu     sync.Mutex
	prefs       uiPrefs
	prefsLoaded bool
	prefsVer    uint64

	assistantMu sync.Mutex

	bridgeMu sync.Mutex
	bridges  map[string]*ptyBridge

	pendingMu  sync.Mutex
	pendingSeq uint64
	pending    map[string]*pendingConnectEntry
}

// New 创建并注册全部能力、工具、拦截器与 UI RPC 的 com.plumeai.ssh 服务实例。
func New(opts Options) (*Service, error) {
	lifeCtx, cancel := context.WithCancel(context.Background())
	s := &Service{
		lifeCtx:         lifeCtx,
		cancel:          cancel,
		readyCh:         make(chan struct{}),
		mountedSurfaces: map[string]mountedSurface{},
		revs:            map[string]uint64{},
		bridges:         map[string]*ptyBridge{},
		pending:         map[string]*pendingConnectEntry{},
		settings:        DefaultSettings(),
	}

	coreSvc, err := sshcore.NewService(sshcore.ServiceOptions{
		DataDir:         opts.DataDir,
		Sealer:          opts.Sealer,
		MetricsInterval: opts.MetricsInterval,
		DialTimeout:     opts.DialTimeout,
		OnMetricsUpdate: func(connID string, snap sshcore.MetricsSnapshot) {
			s.publishEvent(context.Background(), "ssh.metrics", map[string]any{
				"connectionId": connID,
				"metrics":      snap,
			})
		},
		OnTransferUpdate: func(snap sshcore.TransferSnapshot) {
			payload := map[string]any{"transfer": snap}
			if snap.State == sshcore.TransferCompleted && snap.Direction == sshcore.TransferUpload {
				payload["connectionId"] = snap.ConnectionID
				payload["sftpRefresh"] = true
			}
			s.publishEvent(context.Background(), "ssh.transfer", payload)
		},
		OnSessionDisconnect: func(connID string, exitCode int) {
			s.stopPTYBridge(connID)
			s.mu.Lock()
			if s.activeConnID == connID {
				s.activeConnID = ""
			}
			s.mu.Unlock()
			s.publishEvent(context.Background(), "ssh.disconnected", map[string]any{
				"connectionId": connID,
				"exitCode":     exitCode,
				"manual":       false,
			})
		},
	})
	if err != nil {
		cancel()
		return nil, err
	}
	s.core = coreSvc

	srv := pluginsdk.New(PluginIdentity())
	s.srv = srv
	s.locale = srv.Locale()

	_ = srv.OnStarted(s.handleStarted)
	_ = srv.OnLocaleChanged(s.handleLocaleChanged)
	_ = srv.OnUIMount(s.handleUIMount)
	_ = srv.OnUIUnmount(s.handleUIUnmount)
	_ = srv.OnUIRPC(s.handleUIRPC)
	_ = srv.OnIntercept(pluginapi.InterceptModelContext, pluginapi.PhaseBefore, s.handleModelContextIntercept)

	if err := srv.Tool(ToolNameSessions, sshSessionsInputSchema, s.handleSessionsTool); err != nil {
		cancel()
		return nil, err
	}
	if err := srv.Tool(ToolNameConnect, sshConnectInputSchema, s.handleConnectTool); err != nil {
		cancel()
		return nil, err
	}
	if err := srv.Tool(ToolNameRun, sshRunInputSchema, s.handleRunTool); err != nil {
		cancel()
		return nil, err
	}
	return s, nil
}

// Server 返回底层 pluginsdk.Server。
func (s *Service) Server() *pluginsdk.Server { return s.srv }

// Core 返回底层纯 Go SSH 服务（供单测核验）。
func (s *Service) Core() *sshcore.Service { return s.core }

func (s *Service) handleStarted(ctx context.Context, host *pluginsdk.Host) {
	s.readyOnce.Do(func() {
		defer close(s.readyCh)
		if host != nil {
			s.core.Store().SetSealer(hostSealer{host: host})
		}
		cfg := loadSettings(ctx, host)
		s.preloadPrefs(ctx, host)

		s.mu.Lock()
		s.host = host
		s.settings = cfg
		if host != nil {
			s.locale = host.Locale()
		}
		s.mu.Unlock()

		s.core.StartMetrics(s.lifeCtx)
		if host != nil {
			go s.core.Store().WarmSecrets(s.lifeCtx)
		}
	})
}

// Close 停止全部终端桥接、在途建连、后台监控协程、在途传输与活跃 SSH 连接。
func (s *Service) Close() {
	s.cancelAllPendingConnects()
	s.stopAllPTYBridges()
	s.cancel()
	s.core.Close()
}

func (s *Service) waitReady(ctx context.Context) error {
	select {
	case <-s.readyCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) resolveHost(host *pluginsdk.Host) *pluginsdk.Host {
	if host != nil {
		s.mu.Lock()
		if s.host == nil {
			s.host = host
		}
		s.mu.Unlock()
		return host
	}
	s.mu.Lock()
	h := s.host
	s.mu.Unlock()
	return h
}

func (s *Service) currentLocale(host *pluginsdk.Host) string {
	s.mu.Lock()
	loc := s.locale
	s.mu.Unlock()
	if loc == "" && host != nil {
		loc = host.Locale()
	}
	return loc
}

func (s *Service) currentSettings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

func (s *Service) handleLocaleChanged(_ context.Context, locale string, host *pluginsdk.Host) error {
	s.resolveHost(host)
	s.mu.Lock()
	s.locale = locale
	s.mu.Unlock()
	s.publishEvent(context.Background(), "ssh.locale", map[string]any{"locale": locale})
	return nil
}

func (s *Service) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	target := s.resolveHost(host)

	s.mu.Lock()
	sid := strings.TrimSpace(req.SurfaceID)
	if sid != "" {
		prev, ok := s.mountedSurfaces[sid]
		if ok && req.MountSeq > 0 && prev.MountSeq > 0 && req.MountSeq < prev.MountSeq {
			s.mu.Unlock()
			return nil
		}
		s.mountedSurfaces[sid] = mountedSurface{
			SurfaceID: sid,
			SlotID:    firstNonEmpty(req.SlotID, string(req.Kind)),
			Kind:      req.Kind,
			MountSeq:  req.MountSeq,
		}
	}
	shouldActivate := false
	connID := ""
	if req.Kind == pluginapi.UISlotPage || req.SlotID == RailPageID {
		s.pageVisible = true
		s.pageFocused = true
		connID = s.activeConnID
		shouldActivate = true
	}
	s.mu.Unlock()

	if shouldActivate {
		s.applyMetricsVisibility(true, true, connID)
		_ = target
	}
	return nil
}

func (s *Service) handleUIUnmount(ctx context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	sid := strings.TrimSpace(body.SurfaceID)
	pause := false
	s.mu.Lock()
	if cur, ok := s.mountedSurfaces[sid]; ok {
		if body.MountSeq == 0 || cur.MountSeq == 0 || body.MountSeq == cur.MountSeq {
			delete(s.mountedSurfaces, sid)
			if cur.Kind == pluginapi.UISlotPage && !s.hasMountedPageLocked() {
				s.pageVisible = false
				s.pageFocused = false
				pause = true
			}
		}
	}
	s.mu.Unlock()
	if pause {
		s.setMetricsActive(false, "")
	}
	return nil
}

func (s *Service) hasMountedPageLocked() bool {
	for _, m := range s.mountedSurfaces {
		if m.Kind == pluginapi.UISlotPage {
			return true
		}
	}
	return false
}

func (s *Service) applyMetricsVisibility(visible, focused bool, connID string) {
	s.mu.Lock()
	s.pageVisible = visible
	s.pageFocused = focused
	if strings.TrimSpace(connID) != "" {
		s.activeConnID = strings.TrimSpace(connID)
	}
	autoPause := s.settings.AutoPauseMetricsOnBlur
	curConn := s.activeConnID
	s.mu.Unlock()

	active := visible && (focused || !autoPause)
	s.setMetricsActive(active, curConn)
}

func (s *Service) setMetricsActive(active bool, connID string) {
	s.mu.Lock()
	s.metricsActive = active
	s.mu.Unlock()
	_ = s.core.SetMetricsActive(active, connID)
}

func (s *Service) publishEvent(ctx context.Context, topic string, payload any) {
	host := s.resolveHost(nil)
	if host == nil || strings.TrimSpace(topic) == "" {
		return
	}
	s.mu.Lock()
	targets := make([]mountedSurface, 0, len(s.mountedSurfaces))
	for _, m := range s.mountedSurfaces {
		if m.Kind == pluginapi.UISlotPage || m.Kind == pluginapi.UISlotPageSidebar || m.Kind == pluginapi.UISlotSettings {
			targets = append(targets, m)
		}
	}
	s.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].SurfaceID < targets[j].SurfaceID })
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}

	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	for _, t := range targets {
		key := t.SurfaceID + ":" + topic
		s.revs[key]++
		_ = host.PublishUI(ctx, pluginapi.UIPublishBody{
			SurfaceID: t.SurfaceID,
			SlotID:    t.SlotID,
			MountSeq:  t.MountSeq,
			Revision:  s.revs[key],
			Event:     topic,
			Payload:   raw,
		})
	}
}

func (s *Service) trackPendingApproval(ctx context.Context, host *pluginsdk.Host, notifID, hostName, sessionID string, delta int32) {
	count := s.pendingApprovals.Add(delta)
	if count < 0 {
		count = 0
		s.pendingApprovals.Store(0)
	}
	s.syncApprovalBadge(ctx, host, int(count))
	s.publishEvent(context.Background(), "ssh.approvals_changed", map[string]any{
		"pendingApprovals": count,
		"delta":            delta,
	})
	if host == nil || notifID == "" {
		return
	}
	if delta > 0 {
		cb := copyForLocale(s.currentLocale(host))
		title := cb.approvalNotifTitle
		if strings.TrimSpace(hostName) != "" {
			title = title + " · " + strings.TrimSpace(hostName)
		}
		raw, err := json.Marshal(pluginapi.NotificationUpsertRequest{
			Notification: pluginapi.NotificationSpec{
				ID:             notifID,
				Title:          title,
				Status:         cb.approvalNotifStatus,
				Tone:           "warning",
				Unread:         true,
				Priority:       50,
				SessionID:      sessionID,
				PageSlotID:     RailPageID,
				AutoReadOnPage: true,
			},
		})
		if err == nil {
			_, _ = host.Capability(ctx, pluginapi.CapUINotifications, pluginapi.NotificationActionUpsert, "", sessionID, raw)
		}
		return
	}
	raw, err := json.Marshal(pluginapi.NotificationRemoveRequest{ID: notifID})
	if err == nil {
		_, _ = host.Capability(ctx, pluginapi.CapUINotifications, pluginapi.NotificationActionRemove, "", sessionID, raw)
	}
}

func (s *Service) syncApprovalBadge(ctx context.Context, host *pluginsdk.Host, count int) {
	if host == nil {
		return
	}
	if count < 0 {
		count = 0
	}
	s.mu.Lock()
	unchanged := s.hasBadgeSynced && s.lastBadgeCount == count
	s.mu.Unlock()
	if unchanged {
		return
	}
	if err := host.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionSetBadge,
		Target:  RailPageID,
		Payload: map[string]any{"count": count},
	}); err == nil {
		s.mu.Lock()
		s.lastBadgeCount = count
		s.hasBadgeSynced = true
		s.mu.Unlock()
	}
}
