// ui_lifecycle.go 实现 com.plumeai.pull-requests 的 UI 表面挂载与卸载追踪（OnUIMount/OnUIUnmount）：
// 校验本插件槽位并按 (surfaceID, mountSeq) 精确注销表面追踪与取消绑定的在途工作。
package pullrequests

import (
	"context"
	"sort"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type mountedSurface struct {
	SurfaceID string
	SlotID    string
	Kind      pluginapi.UISlotKind
	SessionID string
	MountSeq  uint64
	Ctx       context.Context
	Cancel    context.CancelFunc
}

func isValidPRSlot(kind pluginapi.UISlotKind, slotID string) bool {
	sid := strings.TrimSpace(slotID)
	switch kind {
	case pluginapi.UISlotPage:
		return sid == "" || sid == RailPageID
	case pluginapi.UISlotPageSidebar:
		return sid == "" || sid == PageSidebarSlotID
	case pluginapi.UISlotSettings:
		return sid == "" || sid == settingsSlotID
	case pluginapi.UISlotEnvironmentSection:
		return sid == "" || sid == envSlotID
	case pluginapi.UISlotStartPaneItem:
		return sid == "" || sid == startPaneSlotID || strings.HasPrefix(sid, startPaneSlotID+"-")
	default:
		return false
	}
}

func (s *pluginServer) trackSurfaceMount(req pluginapi.UIMountRequest) (surfCtx context.Context, accepted bool) {
	sid := strings.TrimSpace(req.SurfaceID)
	if sid == "" {
		return nil, true
	}

	var prevCancel context.CancelFunc
	s.mountMu.Lock()
	if prev, exists := s.mountedSurfaces[sid]; exists {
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

func (s *pluginServer) rollbackSurfaceMount(surfaceID string, mountSeq uint64) {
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

func (s *pluginServer) isSurfaceActive(surfaceID string, mountSeq uint64) bool {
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

func (s *pluginServer) mountedSurfaceCtx(surfaceID string) context.Context {
	sid := strings.TrimSpace(surfaceID)
	if sid == "" {
		return nil
	}
	s.mountMu.Lock()
	cur := s.mountedSurfaces[sid]
	s.mountMu.Unlock()
	return cur.Ctx
}

type mountedTSXSurfaceTarget struct {
	SurfaceID string
	SlotID    string
	MountSeq  uint64
}

func (s *pluginServer) mountedTSXSurfacesSnapshot() []mountedTSXSurfaceTarget {
	s.mountMu.Lock()
	targets := make([]mountedTSXSurfaceTarget, 0, len(s.mountedSurfaces))
	for _, m := range s.mountedSurfaces {
		slotID := strings.TrimSpace(m.SlotID)
		switch m.Kind {
		case pluginapi.UISlotPage:
			if slotID == "" {
				slotID = RailPageID
			}
		case pluginapi.UISlotPageSidebar:
			if slotID == "" {
				slotID = PageSidebarSlotID
			}
		case pluginapi.UISlotSettings:
			if slotID == "" {
				slotID = settingsSlotID
			}
		default:
			continue
		}
		if strings.TrimSpace(m.SurfaceID) == "" {
			continue
		}
		targets = append(targets, mountedTSXSurfaceTarget{
			SurfaceID: m.SurfaceID,
			SlotID:    slotID,
			MountSeq:  m.MountSeq,
		})
	}
	s.mountMu.Unlock()

	sort.Slice(targets, func(i, j int) bool {
		return targets[i].SurfaceID < targets[j].SurfaceID
	})
	return targets
}

func (s *pluginServer) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	if err := s.waitReady(ctx); err != nil {
		return err
	}
	if !isValidPRSlot(req.Kind, req.SlotID) {
		return pluginapi.NewError(pluginapi.CodeNotFound, "unknown pullrequests ui slot")
	}

	surfCtx, accepted := s.trackSurfaceMount(req)
	if !accepted {
		return nil
	}
	mountCtx, stop := mergeCancelContext(ctx, surfCtx)
	defer stop()

	targetHost := s.effectiveHost(host)
	cwd := extractCWDFromContext(req.Context)
	if cwd != "" {
		s.opMu.Lock()
		s.lastCWD = cwd
		s.opMu.Unlock()
	}

	switch req.Kind {
	case pluginapi.UISlotSettings:
		if !s.isSurfaceActive(req.SurfaceID, req.MountSeq) {
			return nil
		}
		s.opMu.Lock()
		if s.host == nil && targetHost != nil {
			s.host = targetHost
		}
		s.opMu.Unlock()
		return nil

	case pluginapi.UISlotEnvironmentSection:
		s.service.QueryRepoHead(mountCtx, targetHost, cwd)
		if !s.isSurfaceActive(req.SurfaceID, req.MountSeq) {
			return nil
		}
		s.opMu.Lock()
		if s.host == nil && targetHost != nil {
			s.host = targetHost
		}
		s.envMounted = true
		err := s.publishEnvSectionLocked(mountCtx, targetHost)
		s.opMu.Unlock()
		if err != nil {
			s.rollbackSurfaceMount(req.SurfaceID, req.MountSeq)
		}
		return err

	case pluginapi.UISlotStartPaneItem:
		if cwd != "" {
			s.service.QueryRepoHead(mountCtx, targetHost, cwd)
		}
		if !s.isSurfaceActive(req.SurfaceID, req.MountSeq) {
			return nil
		}
		s.opMu.Lock()
		if s.host == nil && targetHost != nil {
			s.host = targetHost
		}
		err := s.publishStartPaneLocked(mountCtx, targetHost)
		s.opMu.Unlock()
		if err != nil {
			s.rollbackSurfaceMount(req.SurfaceID, req.MountSeq)
		}
		return err

	case pluginapi.UISlotPage, pluginapi.UISlotPageSidebar:
		if cwd != "" {
			s.service.QueryRepoHead(mountCtx, targetHost, cwd)
		}
		return nil
	default:
		return nil
	}
}

func (s *pluginServer) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	sid := strings.TrimSpace(body.SurfaceID)
	if sid == "" {
		return nil
	}

	var (
		cancel         context.CancelFunc
		clearEnvStatus bool
	)
	s.mountMu.Lock()
	cur, ok := s.mountedSurfaces[sid]
	if !ok {
		s.mountMu.Unlock()
		return nil
	}
	if body.MountSeq > 0 && cur.MountSeq > 0 && body.MountSeq != cur.MountSeq {
		s.mountMu.Unlock()
		return nil
	}
	cancel = cur.Cancel
	delete(s.mountedSurfaces, sid)
	s.unmountCount++
	if cur.Kind == pluginapi.UISlotEnvironmentSection {
		hasOtherEnv := false
		for _, m := range s.mountedSurfaces {
			if m.Kind == pluginapi.UISlotEnvironmentSection {
				hasOtherEnv = true
				break
			}
		}
		clearEnvStatus = !hasOtherEnv
	}
	s.mountMu.Unlock()

	if clearEnvStatus {
		s.opMu.Lock()
		s.envMounted = false
		s.opMu.Unlock()
	}
	if cancel != nil {
		cancel()
	}
	return nil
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
