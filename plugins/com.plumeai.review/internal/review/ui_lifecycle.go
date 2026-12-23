// ui_lifecycle.go 实现 com.plumeai.review 插件的 UI 表面挂载/卸载追踪（OnUIMount/OnUIUnmount）：
// 校验本插件槽位与单调 MountSeq，卸载时立即注销表面并取消绑定该挂载的在途工作。
package review

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const cardUpdatedEvent = "card.updated"

type mountedSurface struct {
	SurfaceID string
	SlotID    string
	Kind      pluginapi.UISlotKind
	SessionID string
	CallID    string
	MountSeq  uint64
	Ctx       context.Context
	Cancel    context.CancelFunc
}

type briefCardEventPayload struct {
	BriefDetails
	SurfaceID string `json:"surfaceId,omitempty"`
	CallID    string `json:"callId,omitempty"`
	Done      bool   `json:"done"`
}

func extractMountCallID(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var env struct {
		CallID     string `json:"callId,omitempty"`
		ToolCallID string `json:"toolCallId,omitempty"`
	}
	if json.Unmarshal(trimmed, &env) != nil {
		return ""
	}
	return firstNonEmpty(env.CallID, env.ToolCallID)
}

func isValidReviewSlot(kind pluginapi.UISlotKind, slotID string) bool {
	sid := strings.TrimSpace(slotID)
	switch kind {
	case pluginapi.UISlotNativeSettings:
		return sid == "" || sid == settingsDocID
	case pluginapi.UISlotToolCard:
		return sid == "" || sid == toolCardSlotID
	case pluginapi.UISlotStartPaneItem:
		return sid == "" || sid == startPaneSlotID || strings.HasPrefix(sid, startPaneSlotID+"-")
	default:
		return false
	}
}

func (s *reviewService) trackSurfaceMount(req pluginapi.UIMountRequest) (surfCtx context.Context, accepted bool) {
	sid := strings.TrimSpace(req.SurfaceID)
	if sid == "" {
		return nil, true
	}

	var prevCancel context.CancelFunc
	s.mountMu.Lock()
	if prev, exists := s.mountedSurfaces[sid]; exists {
		// 落后于当前活跃 MountSeq 的迟到挂载必须丢弃，避免覆盖新挂载实例。
		if req.MountSeq > 0 && prev.MountSeq > 0 && req.MountSeq < prev.MountSeq {
			s.mountMu.Unlock()
			return nil, false
		}
		prevCancel = prev.Cancel
	}
	surfCtx, cancel := context.WithCancel(context.Background())
	s.mountedSurfaces[sid] = mountedSurface{
		SurfaceID: sid,
		SlotID:    strings.TrimSpace(req.SlotID),
		Kind:      req.Kind,
		SessionID: strings.TrimSpace(req.SessionID),
		CallID:    extractMountCallID(req.Context),
		MountSeq:  req.MountSeq,
		Ctx:       surfCtx,
		Cancel:    cancel,
	}
	s.mountMu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	return surfCtx, true
}

func (s *reviewService) rollbackSurfaceMount(surfaceID string, mountSeq uint64) {
	sid := strings.TrimSpace(surfaceID)
	if sid == "" {
		return
	}
	var cancel context.CancelFunc
	s.mountMu.Lock()
	if cur, exists := s.mountedSurfaces[sid]; exists && cur.MountSeq == mountSeq {
		cancel = cur.Cancel
		delete(s.mountedSurfaces, sid)
	}
	s.mountMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *reviewService) isSurfaceActive(surfaceID string, mountSeq uint64) bool {
	sid := strings.TrimSpace(surfaceID)
	if sid == "" {
		return true
	}
	s.mountMu.Lock()
	cur, ok := s.mountedSurfaces[sid]
	s.mountMu.Unlock()
	if !ok {
		return false
	}
	return mountSeq == 0 || cur.MountSeq == mountSeq
}

func (s *reviewService) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	if !isValidReviewSlot(req.Kind, req.SlotID) {
		return pluginapi.NewError(pluginapi.CodeNotFound, "unknown review ui slot")
	}

	surfCtx, accepted := s.trackSurfaceMount(req)
	if !accepted {
		return nil
	}

	s.opMu.Lock()
	if s.host == nil && host != nil {
		s.host = host
	}
	targetHost := host
	if targetHost == nil {
		targetHost = s.host
	}
	s.opMu.Unlock()

	if req.Kind == pluginapi.UISlotToolCard {
		sid := strings.TrimSpace(req.SessionID)
		callID := extractMountCallID(req.Context)
		det, hasBrief := s.lookupBrief(sid, callID)
		if !hasBrief {
			return nil
		}
		pubCtx, stop := mergeCancelContext(ctx, surfCtx)
		defer stop()
		surf := mountedSurface{
			SurfaceID: strings.TrimSpace(req.SurfaceID),
			SlotID:    firstNonEmpty(req.SlotID, toolCardSlotID),
			Kind:      req.Kind,
			SessionID: sid,
			CallID:    callID,
			MountSeq:  req.MountSeq,
		}
		return s.publishBriefCardUpdate(pubCtx, targetHost, surf, det, firstNonEmpty(det.CallID, surf.CallID))
	}

	if req.Kind != pluginapi.UISlotNativeSettings {
		return nil
	}

	pubCtx, stop := mergeCancelContext(ctx, surfCtx)
	defer stop()

	if !s.isSurfaceActive(req.SurfaceID, req.MountSeq) {
		return nil
	}
	s.opMu.Lock()
	err := s.publishSettingsLocked(pubCtx, targetHost)
	s.opMu.Unlock()
	if err != nil {
		s.rollbackSurfaceMount(req.SurfaceID, req.MountSeq)
		return err
	}
	return nil
}

func (s *reviewService) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	sid := strings.TrimSpace(body.SurfaceID)
	if sid == "" {
		return nil
	}

	var cancel context.CancelFunc
	s.mountMu.Lock()
	cur, ok := s.mountedSurfaces[sid]
	if !ok {
		s.mountMu.Unlock()
		return nil
	}
	// 旧挂载的延迟卸载不得清除序号更高的新挂载表面。
	if body.MountSeq > 0 && cur.MountSeq > 0 && body.MountSeq < cur.MountSeq {
		s.mountMu.Unlock()
		return nil
	}
	cancel = cur.Cancel
	delete(s.mountedSurfaces, sid)
	s.unmountCount++
	s.mountMu.Unlock()

	if cancel != nil {
		cancel()
	}
	return nil
}

func (s *reviewService) surfaceLifecycleSnapshot() (mounted int, unmounted uint64) {
	s.mountMu.Lock()
	mounted = len(s.mountedSurfaces)
	unmounted = s.unmountCount
	s.mountMu.Unlock()
	return mounted, unmounted
}

func (s *reviewService) mountedSurfaceCtx(surfaceID string) context.Context {
	s.mountMu.Lock()
	cur := s.mountedSurfaces[strings.TrimSpace(surfaceID)]
	s.mountMu.Unlock()
	return cur.Ctx
}

func (s *reviewService) publishBriefCardUpdate(
	ctx context.Context,
	host *pluginsdk.Host,
	surf mountedSurface,
	det BriefDetails,
	callID string,
) error {
	if host == nil || strings.TrimSpace(surf.SurfaceID) == "" {
		return nil
	}
	if !s.isSurfaceActive(surf.SurfaceID, surf.MountSeq) {
		return nil
	}
	payload, err := json.Marshal(briefCardEventPayload{
		BriefDetails: det,
		SurfaceID:    surf.SurfaceID,
		CallID:       firstNonEmpty(callID, surf.CallID),
		Done:         true,
	})
	if err != nil {
		return err
	}
	s.opMu.Lock()
	s.revs[surf.SurfaceID]++
	rev := s.revs[surf.SurfaceID]
	s.opMu.Unlock()
	if !s.isSurfaceActive(surf.SurfaceID, surf.MountSeq) {
		return nil
	}
	return host.PublishUI(ctx, pluginapi.UIPublishBody{
		SurfaceID: surf.SurfaceID,
		SlotID:    firstNonEmpty(surf.SlotID, toolCardSlotID),
		MountSeq:  surf.MountSeq,
		Revision:  rev,
		Event:     cardUpdatedEvent,
		Payload:   payload,
	})
}

func (s *reviewService) publishBriefCardsForSession(
	ctx context.Context,
	host *pluginsdk.Host,
	sessionID, callID string,
	det BriefDetails,
) {
	if host == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	sid := strings.TrimSpace(sessionID)
	cid := strings.TrimSpace(callID)
	s.mountMu.Lock()
	targets := make([]mountedSurface, 0, len(s.mountedSurfaces))
	for _, cur := range s.mountedSurfaces {
		if cur.Kind != pluginapi.UISlotToolCard {
			continue
		}
		if cur.SessionID != "" && cur.SessionID != sid {
			continue
		}
		if cur.CallID != "" && cid != "" && cur.CallID != cid {
			continue
		}
		targets = append(targets, cur)
	}
	s.mountMu.Unlock()
	slices.SortFunc(targets, func(a, b mountedSurface) int {
		return strings.Compare(a.SurfaceID, b.SurfaceID)
	})
	for _, surf := range targets {
		pubCtx, stop := mergeCancelContext(ctx, surf.Ctx)
		_ = s.publishBriefCardUpdate(pubCtx, host, surf, det, cid)
		stop()
	}
}

func mergeCancelContext(parent, surfaceCtx context.Context) (context.Context, func()) {
	if parent == nil {
		parent = context.Background()
	}
	if surfaceCtx == nil {
		return parent, func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(surfaceCtx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}
