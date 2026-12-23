// server.go 装配 com.plumeai.trace 按需（onDemand）插件服务端：
// 历史与持久化轨迹单一读取宿主 telemetry.observe/list，仅在面板挂载期缓存未落盘的在途实时事件并节流通知 UI 刷新。
package trace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	defaultFlushDebounce     = 80 * time.Millisecond
	maxSnapshotPayloadBytes  = 192 * 1024 // 留足响应信封开销，确保永不超过 256 KiB RPC 载荷上限
	maxSingleEntryBytes      = 160 * 1024
	maxLiveEventsPerSession  = 512
	hostTelemetryPageLimit   = 500
	rpcMethodSnapshot        = "trace.snapshot"
	rpcMethodExport          = "trace.export"
	uiEventTraceUpdated      = "trace.updated"
	uiEventTraceExportResult = "trace.exportResult"
)

// Options 配置调用轨迹插件的身份标识、导出临时目录与 UI 刷新防抖周期。
type Options struct {
	Identity      pluginapi.Identity
	TempDir       string
	FlushDebounce time.Duration
}

type mountedSurface struct {
	surfaceID string
	slotID    string
	mountSeq  uint64
}

type pendingPush struct {
	version uint64
	timer   *time.Timer
}

// Service 承载 com.plumeai.trace 的无盘按需视图协调器与 pluginsdk.Server。
type Service struct {
	srv           *pluginsdk.Server
	tempDir       string
	flushDebounce time.Duration
	lifeCtx       context.Context
	lifeCancel    context.CancelFunc
	exportWg      sync.WaitGroup

	mu              sync.Mutex
	closed          bool
	host            *pluginsdk.Host
	mountedSurfaces map[string]mountedSurface
	liveEvents      map[string][]pluginapi.TelemetryEvent
	versions        map[string]uint64
	nextExportID    uint64
	pendingPushes   map[string]*pendingPush
}

// New 构造并注册完整的 com.plumeai.trace 服务端处理器。
func New(opts Options) (*Service, error) {
	id := opts.Identity
	if strings.TrimSpace(id.ID) == "" {
		id.ID = PluginID
	}
	if strings.TrimSpace(id.Version) == "" {
		id.Version = DefaultVersion
	}
	if id.API == (pluginapi.VersionRange{}) {
		id.API = pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11}
	}
	debounce := opts.FlushDebounce
	if debounce <= 0 {
		debounce = defaultFlushDebounce
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())

	svc := &Service{
		srv: pluginsdk.New(pluginapi.Identity{
			ID:      id.ID,
			Version: id.Version,
			API:     id.API,
		}),
		tempDir:         strings.TrimSpace(opts.TempDir),
		flushDebounce:   debounce,
		lifeCtx:         lifeCtx,
		lifeCancel:      lifeCancel,
		mountedSurfaces: make(map[string]mountedSurface),
		liveEvents:      make(map[string][]pluginapi.TelemetryEvent),
		versions:        make(map[string]uint64),
		pendingPushes:   make(map[string]*pendingPush),
	}

	// 抬高 UI/事件通道并发上限，避免遥测事件突发与面板 trace.snapshot RPC 争抢默认 8 槽位。
	if err := svc.srv.WithUIEventConcurrency(32); err != nil {
		return nil, err
	}
	if err := svc.registerHandlers(); err != nil {
		return nil, err
	}
	return svc, nil
}

// Server 返回底层 pluginsdk.Server 供 main.go 或 plugintest 驱动。
func (s *Service) Server() *pluginsdk.Server { return s.srv }

// Close 停止全部待触发节流定时器并取消在途异步导出，确保退出阶段无残留协程或临时文件。
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	for sid, p := range s.pendingPushes {
		if p != nil && p.timer != nil {
			p.timer.Stop()
		}
		delete(s.pendingPushes, sid)
	}
	clear(s.liveEvents)
	cancel := s.lifeCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.exportWg.Wait()
}

func (s *Service) registerHandlers() error {
	if err := s.srv.OnStarted(func(_ context.Context, host *pluginsdk.Host) {
		s.mu.Lock()
		s.host = host
		s.mu.Unlock()
	}); err != nil {
		return err
	}
	if err := s.srv.OnHook(string(pluginapi.EventTelemetry), s.handleTelemetryEvent); err != nil {
		return err
	}
	if err := s.srv.OnHook(string(pluginapi.EventSessionDeleted), s.handleSessionDeleted); err != nil {
		return err
	}
	if err := s.srv.OnHook(string(pluginapi.EventSessionTruncated), s.handleSessionTruncated); err != nil {
		return err
	}
	if err := s.srv.OnUIMount(s.handleUIMount); err != nil {
		return err
	}
	if err := s.srv.OnUIUnmount(s.handleUIUnmount); err != nil {
		return err
	}
	if err := s.srv.OnUIRPC(s.handleUIRPC); err != nil {
		return err
	}
	return nil
}

func (s *Service) handleTelemetryEvent(_ context.Context, ev pluginapi.HookEvent) error {
	te, err := pluginapi.DecodeTelemetryEvent(ev)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.closed || len(s.mountedSurfaces) == 0 {
		s.mu.Unlock()
		return nil
	}
	if te.Source == pluginapi.TelemetrySourceLifecycle && te.Status != pluginapi.TelemetryStatusRunning {
		// 回合终态到达时宿主 sessions.db 已落盘齐整，清空在途缓存并以宿主快照为准。
		delete(s.liveEvents, te.SessionID)
	} else if isInFlightLiveSource(te.Source) {
		buf := append(s.liveEvents[te.SessionID], te)
		if len(buf) > maxLiveEventsPerSession {
			buf = buf[len(buf)-maxLiveEventsPerSession:]
		}
		s.liveEvents[te.SessionID] = buf
	}
	s.versions[te.SessionID]++
	ver := s.versions[te.SessionID]
	s.mu.Unlock()

	s.scheduleThrottledUpdate(te.SessionID, ver)
	return nil
}

func (s *Service) handleSessionDeleted(_ context.Context, ev pluginapi.HookEvent) error {
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return nil
	}
	s.mu.Lock()
	delete(s.liveEvents, sid)
	s.versions[sid]++
	ver := s.versions[sid]
	s.cancelPendingPushLocked(sid)
	s.mu.Unlock()

	s.pushTraceUpdateNow(sid, ver, "deleted")
	return nil
}

func (s *Service) handleSessionTruncated(_ context.Context, ev pluginapi.HookEvent) error {
	if _, err := pluginapi.DecodeSessionTruncatedPayload(ev); err != nil {
		return err
	}
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return nil
	}
	s.mu.Lock()
	delete(s.liveEvents, sid)
	s.versions[sid]++
	ver := s.versions[sid]
	s.cancelPendingPushLocked(sid)
	s.mu.Unlock()

	s.pushTraceUpdateNow(sid, ver, "truncated")
	return nil
}

func (s *Service) handleUIMount(_ context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	surfID := strings.TrimSpace(req.SurfaceID)
	if surfID == "" {
		surfID = PanelSlotID
	}
	slotID := strings.TrimSpace(req.SlotID)
	if slotID == "" {
		slotID = PanelSlotID
	}

	s.mu.Lock()
	s.host = host
	if cur, ok := s.mountedSurfaces[surfID]; !ok || req.MountSeq == 0 || cur.mountSeq <= req.MountSeq {
		s.mountedSurfaces[surfID] = mountedSurface{
			surfaceID: surfID,
			slotID:    slotID,
			mountSeq:  req.MountSeq,
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	surfID := strings.TrimSpace(body.SurfaceID)
	if surfID == "" {
		return nil
	}
	s.mu.Lock()
	if cur, ok := s.mountedSurfaces[surfID]; ok {
		if body.MountSeq == 0 || cur.mountSeq == 0 || cur.mountSeq == body.MountSeq {
			delete(s.mountedSurfaces, surfID)
		}
	}
	if len(s.mountedSurfaces) == 0 {
		clear(s.liveEvents)
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	s.mu.Lock()
	if host != nil {
		s.host = host
	}
	s.mu.Unlock()

	switch strings.TrimSpace(req.Method) {
	case rpcMethodSnapshot:
		return s.handleSnapshotRPC(ctx, req, host)
	case rpcMethodExport:
		return s.handleExportRPC(ctx, req, host)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeUnsupported, "unsupported ui rpc method: "+req.Method)
	}
}

type snapshotRPCArgs struct {
	SessionID string `json:"sessionId"`
	Offset    int    `json:"offset"`
	Limit     int    `json:"limit"`
}

type snapshotRPCResult struct {
	SessionID    string       `json:"sessionId"`
	SessionTitle string       `json:"sessionTitle,omitempty"`
	EngineID     string       `json:"engineId,omitempty"`
	Version      uint64       `json:"version"`
	Total        int          `json:"total"`
	Offset       int          `json:"offset"`
	NextOffset   int          `json:"nextOffset"`
	HasMore      bool         `json:"hasMore"`
	Entries      []TraceEntry `json:"entries"`
}

func (s *Service) handleSnapshotRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args snapshotRPCArgs
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid trace.snapshot args")
		}
	}
	if args.Offset < 0 || args.Limit < 0 {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "offset and limit must be non-negative")
	}

	targetSID := strings.TrimSpace(args.SessionID)
	if targetSID == "" {
		targetSID = strings.TrimSpace(req.SessionID)
	}
	if targetSID == "" {
		return marshalRPCResult(snapshotRPCResult{Entries: []TraceEntry{}})
	}

	entries, engineID, version, err := s.loadEntriesForSession(ctx, host, targetSID)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}

	sessionTitle := ""
	if host != nil {
		if summary, serr := host.Sessions().Get(ctx, targetSID); serr == nil {
			sessionTitle = strings.TrimSpace(summary.Title)
			if engineID == "" {
				engineID = strings.TrimSpace(summary.HarnessID)
			}
		}
	}

	page, nextOffset, hasMore := paginateEntriesByBudget(entries, args.Offset, args.Limit, maxSnapshotPayloadBytes)
	return marshalRPCResult(snapshotRPCResult{
		SessionID:    targetSID,
		SessionTitle: sessionTitle,
		EngineID:     engineID,
		Version:      version,
		Total:        len(entries),
		Offset:       args.Offset,
		NextOffset:   nextOffset,
		HasMore:      hasMore,
		Entries:      page,
	})
}

func (s *Service) handleExportRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	var args struct {
		SessionID    string   `json:"sessionId"`
		Format       string   `json:"format"`
		EntryIDs     []string `json:"entryIds"`
		GestureToken string   `json:"gestureToken"`
	}
	if len(req.Args) > 0 {
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid trace.export args")
		}
	}
	token := strings.TrimSpace(args.GestureToken)
	if token == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodePermissionDenied, "trace.export requires gestureToken")
	}

	targetSID := strings.TrimSpace(args.SessionID)
	if targetSID == "" {
		targetSID = strings.TrimSpace(req.SessionID)
	}

	var entries []TraceEntry
	if targetSID != "" {
		var err error
		entries, _, _, err = s.loadEntriesForSession(ctx, host, targetSID)
		if err != nil {
			return pluginapi.UIRPCResponse{}, err
		}
	}
	if len(args.EntryIDs) > 0 {
		keep := make(map[string]bool, len(args.EntryIDs))
		for _, id := range args.EntryIDs {
			keep[id] = true
		}
		filtered := make([]TraceEntry, 0, len(args.EntryIDs))
		for _, e := range entries {
			if keep[e.ID] {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	sessionTitle := ""
	if host != nil && targetSID != "" {
		if summary, serr := host.Sessions().Get(ctx, targetSID); serr == nil {
			sessionTitle = strings.TrimSpace(summary.Title)
		}
	}

	if host == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	prep, err := PrepareExport(ExportSaveOptions{
		Format:       args.Format,
		SessionTitle: sessionTitle,
		Locale:       host.Locale(),
		GestureToken: token,
		TempDir:      s.tempDir,
		Entries:      entries,
	})
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}

	// 因为系统「另存为」对话框等待用户浏览选路径耗时可能超过 ui.rpc 30s 上限，
	// 所以先落临时文件再脱离 ui.rpc 异步发起 files.export/save_as，完成后经 trace.exportResult 回推 UI 并清理临时文件。
	surfID := strings.TrimSpace(req.SurfaceID)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		prep.Cleanup()
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "trace service is closed")
	}
	s.nextExportID++
	exportID := fmt.Sprintf("exp-%d", s.nextExportID)
	targetSurf, hasTarget := s.mountedSurfaces[surfID]
	s.exportWg.Add(1)
	s.mu.Unlock()

	go s.runAsyncExport(host, targetSurf, hasTarget, exportID, prep, token)

	return marshalRPCResult(map[string]any{
		"pending":  true,
		"exportId": exportID,
		"format":   prep.Format,
		"count":    prep.Count,
		"bytes":    prep.Bytes,
	})
}

func (s *Service) runAsyncExport(
	host *pluginsdk.Host,
	targetSurf mountedSurface,
	hasTarget bool,
	exportID string,
	prep *PreparedExport,
	gestureToken string,
) {
	defer s.exportWg.Done()
	outcome, err := SavePreparedExport(s.lifeCtx, host, prep, gestureToken)

	payloadObj := map[string]any{
		"exportId": exportID,
		"format":   prep.Format,
		"count":    prep.Count,
		"bytes":    prep.Bytes,
	}
	if err != nil {
		payloadObj["error"] = err.Error()
	} else {
		payloadObj["path"] = outcome.Path
		payloadObj["cancelled"] = outcome.Cancelled
	}
	s.publishExportResult(host, targetSurf, hasTarget, payloadObj)
}

func (s *Service) publishExportResult(host *pluginsdk.Host, targetSurf mountedSurface, hasTarget bool, payloadObj map[string]any) {
	s.mu.Lock()
	if s.closed || host == nil || len(s.mountedSurfaces) == 0 {
		s.mu.Unlock()
		return
	}
	var surfaces []mountedSurface
	if hasTarget {
		if cur, ok := s.mountedSurfaces[targetSurf.surfaceID]; ok && (targetSurf.mountSeq == 0 || cur.mountSeq == targetSurf.mountSeq) {
			surfaces = []mountedSurface{cur}
		}
	}
	if len(surfaces) == 0 && !hasTarget {
		surfaces = make([]mountedSurface, 0, len(s.mountedSurfaces))
		for _, surf := range s.mountedSurfaces {
			surfaces = append(surfaces, surf)
		}
	}
	s.mu.Unlock()
	if len(surfaces) == 0 {
		return
	}
	rawPayload, err := json.Marshal(payloadObj)
	if err != nil {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, surf := range surfaces {
		_ = host.PublishUI(pubCtx, pluginapi.UIPublishBody{
			SurfaceID: surf.surfaceID,
			SlotID:    surf.slotID,
			MountSeq:  surf.mountSeq,
			Event:     uiEventTraceExportResult,
			Payload:   rawPayload,
		})
	}
}

func (s *Service) loadEntriesForSession(
	ctx context.Context,
	host *pluginsdk.Host,
	sessionID string,
) ([]TraceEntry, string, uint64, error) {
	committed, engineID, err := listHostTelemetry(ctx, host, sessionID)
	if err != nil {
		return nil, "", 0, err
	}
	s.mu.Lock()
	live := append([]pluginapi.TelemetryEvent(nil), s.liveEvents[sessionID]...)
	version := s.versions[sessionID]
	s.mu.Unlock()

	merged := mergeHostAndLiveEvents(committed, live)
	if engineID == "" {
		for _, ev := range merged {
			if ev.EngineID != "" {
				engineID = ev.EngineID
				break
			}
		}
	}
	return BuildEntries(merged), engineID, version, nil
}

type hostTelemetryListReq struct {
	SessionID string `json:"sessionId"`
	Offset    int    `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

type hostTelemetryListResp struct {
	SessionID  string                     `json:"sessionId"`
	EngineID   string                     `json:"engineId,omitempty"`
	Total      int                        `json:"total"`
	Offset     int                        `json:"offset"`
	NextOffset int                        `json:"nextOffset"`
	HasMore    bool                       `json:"hasMore"`
	Entries    []pluginapi.TelemetryEvent `json:"entries"`
}

func listHostTelemetry(ctx context.Context, host *pluginsdk.Host, sessionID string) ([]pluginapi.TelemetryEvent, string, error) {
	if host == nil || strings.TrimSpace(sessionID) == "" {
		return nil, "", nil
	}
	var (
		all      []pluginapi.TelemetryEvent
		engineID string
		offset   int
	)
	for {
		payload, err := json.Marshal(hostTelemetryListReq{
			SessionID: sessionID,
			Offset:    offset,
			Limit:     hostTelemetryPageLimit,
		})
		if err != nil {
			return nil, "", err
		}
		res, err := host.Capability(ctx, pluginapi.CapTelemetryObserve, "list", "", sessionID, payload)
		if err != nil {
			var perr *pluginapi.Error
			if errors.As(err, &perr) && perr.Code == pluginapi.CodeNotFound {
				return nil, "", nil
			}
			return nil, "", err
		}
		var page hostTelemetryListResp
		if err := json.Unmarshal(res.Data, &page); err != nil {
			return nil, "", pluginapi.NewError(pluginapi.CodeProtocolError, "invalid telemetry.observe list response")
		}
		if engineID == "" && strings.TrimSpace(page.EngineID) != "" {
			engineID = strings.TrimSpace(page.EngineID)
		}
		all = append(all, page.Entries...)
		if !page.HasMore || page.NextOffset <= offset {
			break
		}
		offset = page.NextOffset
	}
	return all, engineID, nil
}

func isInFlightLiveSource(src pluginapi.TelemetrySource) bool {
	switch src {
	case pluginapi.TelemetrySourceToolCall,
		pluginapi.TelemetrySourceToolResult,
		pluginapi.TelemetrySourceThinking,
		pluginapi.TelemetrySourceAssistant:
		return true
	default:
		return false
	}
}

func mergeHostAndLiveEvents(committed, live []pluginapi.TelemetryEvent) []pluginapi.TelemetryEvent {
	if len(live) == 0 {
		return committed
	}
	seenToolCall := make(map[string]bool)
	seenToolResult := make(map[string]bool)
	seenReqSource := make(map[string]bool)
	var maxSeq int64
	for _, ev := range committed {
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
		if ev.Source == pluginapi.TelemetrySourceToolCall && ev.CallID != "" {
			seenToolCall[ev.CallID] = true
		} else if ev.Source == pluginapi.TelemetrySourceToolResult && ev.CallID != "" {
			seenToolResult[ev.CallID] = true
		} else if ev.RequestID != "" {
			seenReqSource[string(ev.Source)+":"+ev.RequestID] = true
		}
	}
	out := make([]pluginapi.TelemetryEvent, len(committed), len(committed)+len(live))
	copy(out, committed)
	for _, ev := range live {
		if ev.Source == pluginapi.TelemetrySourceToolCall && ev.CallID != "" {
			if seenToolCall[ev.CallID] {
				continue
			}
			seenToolCall[ev.CallID] = true
		} else if ev.Source == pluginapi.TelemetrySourceToolResult && ev.CallID != "" {
			if seenToolResult[ev.CallID] {
				continue
			}
			seenToolResult[ev.CallID] = true
		} else if ev.RequestID != "" {
			key := string(ev.Source) + ":" + ev.RequestID
			if seenReqSource[key] {
				continue
			}
			seenReqSource[key] = true
		}
		maxSeq++
		ev.Seq = maxSeq
		out = append(out, ev)
	}
	return out
}

func (s *Service) scheduleThrottledUpdate(sessionID string, version uint64) {
	s.mu.Lock()
	if s.closed || s.host == nil || len(s.mountedSurfaces) == 0 {
		s.mu.Unlock()
		return
	}
	if cur, ok := s.pendingPushes[sessionID]; ok {
		if version > cur.version {
			cur.version = version
		}
		s.mu.Unlock()
		return
	}
	p := &pendingPush{version: version}
	p.timer = time.AfterFunc(s.flushDebounce, func() {
		s.flushPendingPush(sessionID, p)
	})
	s.pendingPushes[sessionID] = p
	s.mu.Unlock()
}

func (s *Service) flushPendingPush(sessionID string, target *pendingPush) {
	s.mu.Lock()
	cur, ok := s.pendingPushes[sessionID]
	if !ok || cur != target || s.closed {
		s.mu.Unlock()
		return
	}
	ver := cur.version
	delete(s.pendingPushes, sessionID)
	s.mu.Unlock()
	s.pushTraceUpdateNow(sessionID, ver, "telemetry")
}

func (s *Service) cancelPendingPushLocked(sessionID string) {
	if cur, ok := s.pendingPushes[sessionID]; ok {
		if cur.timer != nil {
			cur.timer.Stop()
		}
		delete(s.pendingPushes, sessionID)
	}
}

func (s *Service) pushTraceUpdateNow(sessionID string, version uint64, reason string) {
	s.mu.Lock()
	if s.closed || s.host == nil || len(s.mountedSurfaces) == 0 {
		s.mu.Unlock()
		return
	}
	host := s.host
	surfaces := make([]mountedSurface, 0, len(s.mountedSurfaces))
	for _, surf := range s.mountedSurfaces {
		surfaces = append(surfaces, surf)
	}
	s.mu.Unlock()

	rawPayload, err := json.Marshal(map[string]any{
		"sessionId": sessionID,
		"version":   version,
		"reason":    reason,
	})
	if err != nil {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, surf := range surfaces {
		_ = host.PublishUI(pubCtx, pluginapi.UIPublishBody{
			SurfaceID: surf.surfaceID,
			SlotID:    surf.slotID,
			MountSeq:  surf.mountSeq,
			Event:     uiEventTraceUpdated,
			Payload:   rawPayload,
		})
	}
}

func marshalRPCResult(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, "failed to encode rpc result")
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}
