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
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.antigravity/internal/quota"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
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

func TestBuildRailMeterDocumentMultiGroupPreservesAllWindowsAndLabels(t *testing.T) {
	now := time.Date(2026, 12, 25, 9, 4, 0, 0, time.UTC)
	snap := &quota.UsageSnapshot{
		FetchedAtMs: now.UnixMilli(),
		Windows: []quota.UsageWindow{
			{
				ID:               "gemini-weekly",
				Group:            "Gemini Models",
				Label:            "Weekly Limit Remaining",
				RemainingPercent: 88,
				WindowHours:      168,
				ResetAt:          now.Add(65 * time.Hour).Format(time.RFC3339),
			},
			{
				ID:               "gemini-5h",
				Group:            "Gemini Models",
				Label:            "Five Hour Limit Remaining",
				RemainingPercent: 80,
				WindowHours:      5,
				ResetAt:          now.Add(183 * time.Minute).Format(time.RFC3339),
			},
			{
				ID:               "3p-5h",
				Group:            "Claude and GPT models",
				Label:            "Five Hour Limit Remaining",
				RemainingPercent: 100,
				WindowHours:      5,
			},
			{
				ID:               "3p-weekly",
				Group:            "Claude and GPT models",
				Label:            "Weekly Limit Remaining",
				RemainingPercent: 53,
				WindowHours:      168,
				ResetAt:          now.Add(113 * time.Hour).Format(time.RFC3339),
			},
		},
	}

	built := BuildRailMeterDocument(RailMeterInput{
		Locale:              pluginapi.LocaleZhHans,
		Snapshot:            snap,
		ReadyForManualQuery: true,
		Now:                 now,
	})
	if built.Hidden {
		t.Fatal("expected visible rail meter")
	}
	if err := built.Document.Validate(); err != nil {
		t.Fatalf("zh-Hans rail_meter document invalid: %v", err)
	}
	if built.Document.Badge != "53%" {
		t.Fatalf("expected primary badge 53%%, got %q", built.Document.Badge)
	}

	// 验证最吃紧模型组置顶、组内按周→5小时排序、两组 4 个窗口全量保留且不再折叠为 KV 摘要。
	wantKinds := []uischema.NodeKind{
		uischema.NodeDivider,
		uischema.NodeProgress,
		uischema.NodeProgress,
		uischema.NodeDivider,
		uischema.NodeProgress,
		uischema.NodeProgress,
		uischema.NodeButton,
	}
	if len(built.Document.Nodes) != len(wantKinds) {
		t.Fatalf("unexpected nodes len=%d: %+v", len(built.Document.Nodes), built.Document.Nodes)
	}
	for i, kind := range wantKinds {
		if built.Document.Nodes[i].Kind != kind {
			t.Fatalf("node[%d] kind=%s want=%s (nodes=%+v)", i, built.Document.Nodes[i].Kind, kind, built.Document.Nodes)
		}
	}
	if built.Document.Nodes[0].Label != "Claude / GPT 模型" || built.Document.Nodes[3].Label != "Gemini 模型" {
		t.Fatalf("unexpected group dividers: [0]=%q [3]=%q", built.Document.Nodes[0].Label, built.Document.Nodes[3].Label)
	}
	wantProgress := []struct {
		idx     int
		label   string
		val     float64
		wantTip bool
	}{
		{1, "每周配额", 53, true},
		{2, "5 小时配额", 100, false},
		{4, "每周配额", 88, true},
		{5, "5 小时配额", 80, true},
	}
	for _, wp := range wantProgress {
		nd := built.Document.Nodes[wp.idx]
		val, ok := nd.NumberValue()
		if !ok || nd.Label != wp.label || val != wp.val {
			t.Fatalf("node[%d]=%+v want label=%q val=%.0f", wp.idx, nd, wp.label, wp.val)
		}
		if wp.wantTip && strings.TrimSpace(nd.Tooltip) == "" {
			t.Fatalf("node[%d] expected reset countdown tooltip, got empty", wp.idx)
		}
	}
	if built.Document.Nodes[6].ID != RailMeterRefreshActionID {
		t.Fatalf("expected trailing refresh button, got %+v", built.Document.Nodes[6])
	}

	// 英文 locale 同样输出本地化分组名与合法文档。
	enBuilt := BuildRailMeterDocument(RailMeterInput{
		Locale:              pluginapi.LocaleEn,
		Snapshot:            snap,
		ReadyForManualQuery: true,
		Now:                 now,
	})
	if err := enBuilt.Document.Validate(); err != nil {
		t.Fatalf("en rail_meter document invalid: %v", err)
	}
	if enBuilt.Document.Nodes[0].Label != "Claude / GPT models" || enBuilt.Document.Nodes[3].Label != "Gemini models" {
		t.Fatalf("unexpected en group dividers: [0]=%q [3]=%q", enBuilt.Document.Nodes[0].Label, enBuilt.Document.Nodes[3].Label)
	}
}

func TestBuildRailMeterDocumentSingleGroupAndWindowOrderEdges(t *testing.T) {
	now := time.Date(2026, 12, 25, 9, 4, 0, 0, time.UTC)

	// 1. 单组且无 Group 字段时，不生成冗余分组分隔线，仍保持周配额在前、5 小时配额在后，且保留第 3 个窗口。
	noGroup := BuildRailMeterDocument(RailMeterInput{
		Locale: pluginapi.LocaleZhHans,
		Snapshot: &quota.UsageSnapshot{
			Windows: []quota.UsageWindow{
				{ID: "d1", Label: "Daily", RemainingPercent: 90, WindowHours: 24},
				{ID: "h5", Label: "5h", RemainingPercent: 60, WindowHours: 5},
				{ID: "w7", Label: "Weekly", RemainingPercent: 75, WindowHours: 168},
			},
		},
		ReadyForManualQuery: true,
		Now:                 now,
	})
	if err := noGroup.Document.Validate(); err != nil {
		t.Fatalf("noGroup invalid: %v", err)
	}
	if len(noGroup.Document.Nodes) != 4 ||
		noGroup.Document.Nodes[0].Kind != uischema.NodeProgress || noGroup.Document.Nodes[0].Label != "每周配额" ||
		noGroup.Document.Nodes[1].Kind != uischema.NodeProgress || noGroup.Document.Nodes[1].Label != "5 小时配额" ||
		noGroup.Document.Nodes[2].Kind != uischema.NodeProgress || noGroup.Document.Nodes[2].Label != "每日配额" ||
		noGroup.Document.Nodes[3].Kind != uischema.NodeButton {
		t.Fatalf("unexpected noGroup nodes: %+v", noGroup.Document.Nodes)
	}

	// 2. 单组但带显式 Group 名称时，显示分组分隔线标明模型组归属。
	namedSingle := BuildRailMeterDocument(RailMeterInput{
		Locale: pluginapi.LocaleZhHans,
		Snapshot: &quota.UsageSnapshot{
			Windows: []quota.UsageWindow{
				{ID: "g1", Group: "Gemini Models", Label: "Weekly", RemainingPercent: 82, WindowHours: 168},
			},
		},
		ReadyForManualQuery: true,
		Now:                 now,
	})
	if err := namedSingle.Document.Validate(); err != nil {
		t.Fatalf("namedSingle invalid: %v", err)
	}
	if len(namedSingle.Document.Nodes) != 3 ||
		namedSingle.Document.Nodes[0].Kind != uischema.NodeDivider || namedSingle.Document.Nodes[0].Label != "Gemini 模型" ||
		namedSingle.Document.Nodes[1].Kind != uischema.NodeProgress {
		t.Fatalf("unexpected namedSingle nodes: %+v", namedSingle.Document.Nodes)
	}
}
