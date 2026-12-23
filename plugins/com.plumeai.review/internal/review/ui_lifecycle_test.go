// ui_lifecycle_test.go 回归验证 com.plumeai.review 的 OnUIMount/OnUIUnmount 完整生命周期：
// 覆盖冷启挂载与卸载计数、表面上下文取消、乱序 MountSeq 守卫、重挂替换旧在途工作与未知槽位拒载。
package review

import (
	"context"
	"errors"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestReviewUIMountUnmountTrackingSeqGuardAndUnknownSlot(t *testing.T) {
	srv, _, svc := newServerWithService(pluginapi.Identity{ID: PluginID, Version: PluginVersion, API: PluginAPIRange}, nil)
	h := plugintest.New(t, srv,
		plugintest.WithCapabilities(allReviewCaps...),
		plugintest.WithSessionID("s-life"),
	)

	// 1. 未知槽位明确拒绝且不泄漏挂载状态。
	err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "ext:com.plumeai.review:unknown",
		SlotID:    "unknown-slot",
		Kind:      pluginapi.UISlotPanel,
		MountSeq:  1,
	})
	var perr *pluginapi.Error
	if !errors.As(err, &perr) || perr.Code != pluginapi.CodeNotFound {
		t.Fatalf("expected CodeNotFound for unknown review slot, got %v", err)
	}
	if mounted, _ := svc.surfaceLifecycleSnapshot(); mounted != 0 {
		t.Fatalf("rejected mount must not leak surface tracking, got mounted=%d", mounted)
	}

	// 2. 冷启挂载 review-brief-card（MountSeq=2）成功，记录活跃上下文。
	const cardSurf = "ext:com.plumeai.review:review-brief-card:call-1"
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: cardSurf,
		SlotID:    toolCardSlotID,
		Kind:      pluginapi.UISlotToolCard,
		SessionID: "s-life",
		MountSeq:  2,
	}); err != nil {
		t.Fatalf("MountUI(tool_card, seq=2) failed: %v", err)
	}
	ctx2 := svc.mountedSurfaceCtx(cardSurf)
	if ctx2 == nil || ctx2.Err() != nil {
		t.Fatalf("expected active non-canceled surface context for seq=2, got %v", ctx2)
	}

	// 3. 乱序旧序号卸载（MountSeq=1）不得误卸 MountSeq=2。
	if err := h.UnmountUI(pluginapi.UIUnmountBody{
		SurfaceID: cardSurf,
		MountSeq:  1,
		Reason:    "stale_unmount",
	}); err != nil {
		t.Fatalf("stale UnmountUI(seq=1) returned error: %v", err)
	}
	if ctx2.Err() != nil {
		t.Fatal("stale UnmountUI(seq=1) must not cancel newer seq=2 mount")
	}
	if mounted, unmounted := svc.surfaceLifecycleSnapshot(); mounted != 1 || unmounted != 0 {
		t.Fatalf("stale unmount mutated lifecycle counts: mounted=%d unmounted=%d", mounted, unmounted)
	}

	// 4. 重挂更高序号（MountSeq=3）取消旧序号上下文并替换为新实例。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: cardSurf,
		SlotID:    toolCardSlotID,
		Kind:      pluginapi.UISlotToolCard,
		SessionID: "s-life",
		MountSeq:  3,
	}); err != nil {
		t.Fatalf("MountUI(tool_card, seq=3) failed: %v", err)
	}
	if !errors.Is(ctx2.Err(), context.Canceled) {
		t.Fatalf("remounting seq=3 must cancel replaced seq=2 context, got %v", ctx2.Err())
	}
	ctx3 := svc.mountedSurfaceCtx(cardSurf)
	if ctx3 == nil || ctx3.Err() != nil {
		t.Fatalf("expected active surface context for seq=3, got %v", ctx3)
	}

	// 5. 匹配序号卸载（MountSeq=3）：注销表面、递增卸载计数并取消表面上下文，重复卸载幂等。
	if err := h.UnmountUI(pluginapi.UIUnmountBody{
		SurfaceID: cardSurf,
		MountSeq:  3,
		Reason:    "closed",
	}); err != nil {
		t.Fatalf("UnmountUI(seq=3) failed: %v", err)
	}
	if !errors.Is(ctx3.Err(), context.Canceled) {
		t.Fatalf("UnmountUI(seq=3) must cancel surface context, got %v", ctx3.Err())
	}
	if mounted, unmounted := svc.surfaceLifecycleSnapshot(); mounted != 0 || unmounted != 1 {
		t.Fatalf("unexpected lifecycle counts after unmount: mounted=%d unmounted=%d", mounted, unmounted)
	}
	if err := h.UnmountUI(pluginapi.UIUnmountBody{
		SurfaceID: cardSurf,
		MountSeq:  3,
		Reason:    "duplicate_closed",
	}); err != nil {
		t.Fatalf("duplicate UnmountUI must be idempotent, got %v", err)
	}
	if mounted, unmounted := svc.surfaceLifecycleSnapshot(); mounted != 0 || unmounted != 1 {
		t.Fatalf("duplicate unmount must not double-count: mounted=%d unmounted=%d", mounted, unmounted)
	}

	// 6. 设置页槽位挂载与卸载同样完整生效。
	const setSurf = "ext:com.plumeai.review:settings"
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: setSurf,
		SlotID:    settingsDocID,
		Kind:      pluginapi.UISlotNativeSettings,
		MountSeq:  4,
	}); err != nil {
		t.Fatalf("MountUI(settings, seq=4) failed: %v", err)
	}
	setCtx := svc.mountedSurfaceCtx(setSurf)
	if setCtx == nil || setCtx.Err() != nil {
		t.Fatalf("expected active settings surface ctx, got %v", setCtx)
	}
	if err := h.UnmountUI(pluginapi.UIUnmountBody{
		SurfaceID: setSurf,
		MountSeq:  4,
		Reason:    "settings_closed",
	}); err != nil {
		t.Fatalf("UnmountUI(settings, seq=4) failed: %v", err)
	}
	if !errors.Is(setCtx.Err(), context.Canceled) {
		t.Fatalf("settings unmount must cancel surface ctx, got %v", setCtx.Err())
	}
	if mounted, unmounted := svc.surfaceLifecycleSnapshot(); mounted != 0 || unmounted != 2 {
		t.Fatalf("expected mounted=0 unmounted=2 after settings unmount, got mounted=%d unmounted=%d", mounted, unmounted)
	}
}
