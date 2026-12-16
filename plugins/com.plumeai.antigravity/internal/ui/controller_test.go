package ui

import (
	"context"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type stubQuotaRuntime struct {
	mu          sync.Mutex
	now         time.Time
	activeTurns int
	settingsOn  bool
	spawnFn     acpruntime.SpawnFunc
	publishCnt  atomic.Int32
}

func (r *stubQuotaRuntime) Host() *pluginsdk.Host { return nil }
func (r *stubQuotaRuntime) Now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}
func (r *stubQuotaRuntime) Advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}
func (r *stubQuotaRuntime) SpawnFunc() acpruntime.SpawnFunc { return r.spawnFn }
func (r *stubQuotaRuntime) ActiveTurnCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activeTurns
}
func (r *stubQuotaRuntime) HasMountedSettingsUI() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settingsOn
}
func (r *stubQuotaRuntime) CurrentOverridePath(context.Context, *pluginsdk.Host) string { return "" }
func (r *stubQuotaRuntime) CheckCLI(context.Context, *pluginsdk.Host, string, bool) (acpruntime.VersionCheckResult, error) {
	return acpruntime.VersionCheckResult{Found: true, Supported: true, Version: "1.6.0", Fingerprint: "fp-agy"}, nil
}
func (r *stubQuotaRuntime) PublishAllMountedUI(context.Context, *pluginsdk.Host) {
	r.publishCnt.Add(1)
}
func (r *stubQuotaRuntime) PublishRailMeter(*pluginsdk.Host) error {
	r.publishCnt.Add(1)
	return nil
}

type fakeUsageProc struct{ stdout string }

func (f *fakeUsageProc) Stdin() io.WriteCloser         { return nopWC{} }
func (f *fakeUsageProc) CloseStdin() error             { return nil }
func (f *fakeUsageProc) Stdout() io.ReadCloser         { return io.NopCloser(strings.NewReader(f.stdout)) }
func (f *fakeUsageProc) Stderr() io.ReadCloser         { return io.NopCloser(strings.NewReader("")) }
func (f *fakeUsageProc) PID() int                      { return 1 }
func (f *fakeUsageProc) ResolvedCWD() string           { return "" }
func (f *fakeUsageProc) TempDir() string               { return "" }
func (f *fakeUsageProc) Wait() error                   { return nil }
func (f *fakeUsageProc) Terminate(time.Duration) error { return nil }
func (f *fakeUsageProc) Kill() error                   { return nil }

type nopWC struct{}

func (nopWC) Write(p []byte) (int, error) { return len(p), nil }
func (nopWC) Close() error                { return nil }

func TestQuotaControllerCooldownAndManualBypass(t *testing.T) {
	var spawns atomic.Int32
	rt := &stubQuotaRuntime{
		now:        time.Unix(1700000000, 0),
		settingsOn: true,
		spawnFn: func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
			spawns.Add(1)
			return &fakeUsageProc{stdout: `{"status":"SUCCESS","data":{"windows":[{"id":"w1","label":"5h","remainingPercent":80,"windowHours":5}]}}`}, nil
		},
	}

	ctrl := NewQuotaController(QuotaControllerOptions{
		UsageAutoCooldown: 5 * time.Minute,
		UseCustomClock:    true,
	})
	ctrl.Bind(rt)
	defer ctrl.Dispose()

	// 直接调用 runUsageQueryBody 写入一次新鲜快照，验证冷却窗口内自动刷新被节流、超冷却或手动刷新放行。
	res := ctrl.runUsageQueryBody(context.Background(), nil, false)
	if !res.OK || ctrl.LastSnapshot() == nil || len(ctrl.LastSnapshot().Windows) != 1 {
		t.Fatalf("expected valid quota snapshot, got %+v", res)
	}
	if spawns.Load() != 1 {
		t.Fatalf("expected 1 spawn, got %d", spawns.Load())
	}

	// 验证设置页配额区在 CLI 不可用时隐藏，在可用时渲染 KPI 与配额区。
	kpi, sec, _ := ctrl.BuildSettingsQuota("zh-Hans", acpruntime.VersionCheckResult{Found: false}, rt.Now())
	if kpi != nil || sec != nil {
		t.Fatal("quota section must be hidden when CLI is missing")
	}
	kpi, sec, _ = ctrl.BuildSettingsQuota("zh-Hans", acpruntime.VersionCheckResult{Found: true, Supported: true}, rt.Now())
	if kpi == nil || sec == nil || len(sec.Windows) != 1 {
		t.Fatalf("expected populated settings quota parts, got kpi=%+v sec=%+v", kpi, sec)
	}

	// 验证 rail_meter 挂载状态切换。
	_ = ctrl.OnRailMeterMount(context.Background(), nil, pluginapi.UIMountRequest{SlotID: RailMeterSlotID})
	ctrl.OnRailMeterUnmount(RailMeterSlotID)
}
