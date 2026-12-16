// controller.go 实现 acpruntime.QuotaExtension：
// 托管 Antigravity 侧栏配额环与设置页配额区、按 5 分钟冷却在挂载/回合末自动刷新（零空闲轮询）、
// 支持手动刷新跳过冷却以及异常熔断持久化。
package ui

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.antigravity/internal/quota"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	StoreKeyUsageSnapshot    = "usage_snapshot"
	DefaultUsageAutoCooldown = 5 * time.Minute
)

// QuotaControllerOptions 配置配额控制器的超时与冷却窗口（便于离线单测）。
type QuotaControllerOptions struct {
	UsageTimeout      time.Duration
	UsageAutoCooldown time.Duration
	UseCustomClock    bool
}

type railSurfaceBinding struct {
	mounted   bool
	surfaceID string
	slotID    string
}

// QuotaController 实现 acpruntime.QuotaExtension，独立管理 Antigravity 配额查询与侧栏配额环。
type QuotaController struct {
	opts QuotaControllerOptions

	mu                   sync.Mutex
	rt                   acpruntime.QuotaRuntime
	railMeterUI          railSurfaceBinding
	lastUsage            *quota.UsageSnapshot
	lastUsageAttemptAt   time.Time
	usageAutoTimer       *time.Timer
	usageSignInHold      bool
	usageRetryAfter      time.Time
	usageManualRequested bool
	usageError           string
	usageLoading         bool
	usageCircuitOpen     bool
	usageCircuitMsg      string
	hadActiveMeter       bool
	disposed             bool

	publishMu    sync.Mutex
	railMeterRev atomic.Uint64
}

// NewQuotaController 构造 Antigravity 配额控制器。
func NewQuotaController(opts QuotaControllerOptions) *QuotaController {
	return &QuotaController{
		opts:        opts,
		railMeterUI: railSurfaceBinding{surfaceID: RailMeterSlotID, slotID: RailMeterSlotID},
	}
}

func (c *QuotaController) Bind(rt acpruntime.QuotaRuntime) {
	c.mu.Lock()
	c.rt = rt
	c.mu.Unlock()
}

func (c *QuotaController) RailMeterSlotID() string { return RailMeterSlotID }

func (c *QuotaController) cooldown() time.Duration {
	if c.opts.UsageAutoCooldown > 0 {
		return c.opts.UsageAutoCooldown
	}
	return DefaultUsageAutoCooldown
}

func (c *QuotaController) nowLocked() time.Time {
	if c.rt != nil {
		return c.rt.Now()
	}
	return time.Now()
}

func (c *QuotaController) hasMountedUsageUILocked() bool {
	if c.railMeterUI.mounted {
		return true
	}
	if c.rt != nil && c.rt.HasMountedSettingsUI() {
		return true
	}
	return false
}

func (c *QuotaController) stopAutoTimerLocked() {
	if c.usageAutoTimer != nil {
		c.usageAutoTimer.Stop()
		c.usageAutoTimer = nil
	}
}

func (c *QuotaController) latestFreshnessLocked() time.Time {
	latest := c.lastUsageAttemptAt
	if c.lastUsage != nil && c.lastUsage.FetchedAtMs > 0 {
		fetched := time.UnixMilli(c.lastUsage.FetchedAtMs)
		if latest.IsZero() || fetched.After(latest) {
			latest = fetched
		}
	}
	return latest
}

func (c *QuotaController) Hydrate(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	c.mu.Lock()
	alreadyLoaded := c.lastUsage != nil || c.usageCircuitOpen
	c.mu.Unlock()
	if alreadyLoaded {
		return
	}
	store := acpruntime.NewHostStoreAdapter(host)
	broken, reason := quota.LoadUsageCircuitState(ctx, store)
	var snap *quota.UsageSnapshot
	if raw, found, err := store.Get(ctx, StoreKeyUsageSnapshot); err == nil && found && len(raw) > 0 {
		var parsed quota.UsageSnapshot
		if json.Unmarshal(raw, &parsed) == nil && len(parsed.Windows) > 0 {
			snap = &parsed
		}
	}
	c.mu.Lock()
	if broken {
		c.usageCircuitOpen = true
		c.usageCircuitMsg = reason
	}
	if snap != nil && c.lastUsage == nil {
		c.lastUsage = snap
		c.hadActiveMeter = true
	}
	c.mu.Unlock()
}

func (c *QuotaController) OnSettingsMount(ctx context.Context, host *pluginsdk.Host, cli acpruntime.VersionCheckResult) {
	if cli.Found && cli.Supported {
		c.maybeAutoRefreshAsync(ctx, host, false)
	}
}

func (c *QuotaController) OnRailMeterMount(ctx context.Context, host *pluginsdk.Host, req pluginapi.UIMountRequest) error {
	surfID := req.SurfaceID
	if surfID == "" {
		surfID = RailMeterSlotID
	}
	slotID := req.SlotID
	if slotID == "" {
		slotID = RailMeterSlotID
	}
	c.mu.Lock()
	c.railMeterUI = railSurfaceBinding{mounted: true, surfaceID: surfID, slotID: slotID}
	rt := c.rt
	c.mu.Unlock()

	if rt != nil {
		return rt.PublishRailMeter(host)
	}
	return nil
}

func (c *QuotaController) OnRailMeterUnmount(surfaceID string) {
	c.mu.Lock()
	if surfaceID == c.railMeterUI.surfaceID || surfaceID == RailMeterSlotID {
		c.railMeterUI.mounted = false
	}
	if !c.hasMountedUsageUILocked() {
		c.stopAutoTimerLocked()
	}
	c.mu.Unlock()
}

func (c *QuotaController) OnSettingsUnmount() {
	c.mu.Lock()
	if !c.hasMountedUsageUILocked() {
		c.stopAutoTimerLocked()
	}
	c.mu.Unlock()
}

func (c *QuotaController) OnRecheck(ctx context.Context, host *pluginsdk.Host) {
	c.mu.Lock()
	c.usageCircuitOpen = false
	c.usageCircuitMsg = ""
	c.usageSignInHold = false
	c.usageRetryAfter = time.Time{}
	c.mu.Unlock()
	if host != nil {
		quota.ResetUsageCircuitState(ctx, acpruntime.NewHostStoreAdapter(host))
	}
}

func (c *QuotaController) HandleAction(ctx context.Context, actionID string, host *pluginsdk.Host) (bool, error) {
	if actionID == RailMeterRefreshActionID || actionID == acpruntime.ActionQueryUsage {
		c.triggerManualQueryAsync(ctx, host)
		return true, nil
	}
	return false, nil
}

func (c *QuotaController) BuildSettingsQuota(locale string, cli acpruntime.VersionCheckResult, now time.Time) (*enginekit.KPISpec, *enginekit.QuotaSectionSpec, []enginekit.CalloutSpec) {
	c.mu.Lock()
	var snapCopy *quota.UsageSnapshot
	if c.lastUsage != nil {
		cp := *c.lastUsage
		snapCopy = &cp
	}
	broken := c.usageCircuitOpen
	brokenMsg := c.usageCircuitMsg
	usageErr := c.usageError
	loading := c.usageLoading
	c.mu.Unlock()
	return BuildSettingsQuotaParts(locale, cli, snapCopy, broken, brokenMsg, usageErr, loading, now)
}

func (c *QuotaController) PublishRailMeter(host *pluginsdk.Host, cli acpruntime.VersionCheckResult) error {
	if host == nil {
		return nil
	}
	c.mu.Lock()
	if !c.railMeterUI.mounted {
		c.mu.Unlock()
		return nil
	}
	var snapCopy *quota.UsageSnapshot
	if c.lastUsage != nil {
		cp := *c.lastUsage
		snapCopy = &cp
	}
	ready := cli.Found && cli.Supported
	in := RailMeterInput{
		Locale:              host.Locale(),
		Snapshot:            snapCopy,
		CircuitBroken:       c.usageCircuitOpen,
		CircuitReason:       c.usageCircuitMsg,
		Error:               c.usageError,
		Loading:             c.usageLoading,
		ReadyForManualQuery: ready,
		HadActiveMeter:      c.hadActiveMeter && ready,
		Now:                 c.nowLocked(),
	}
	binding := c.railMeterUI
	c.mu.Unlock()

	built := BuildRailMeterDocument(in)
	if !built.Hidden && ready {
		c.mu.Lock()
		c.hadActiveMeter = true
		c.mu.Unlock()
	}

	c.publishMu.Lock()
	defer c.publishMu.Unlock()
	rev := c.railMeterRev.Add(1)
	return enginekit.PublishDocumentExplicit(host, binding.surfaceID, binding.slotID, rev, built.Document)
}

func (c *QuotaController) OnAfterTurn(ctx context.Context, host *pluginsdk.Host, res pluginapi.EngineTurnResult) {
	if host == nil {
		return
	}
	if res.StopReason == "done" {
		c.mu.Lock()
		c.usageSignInHold = false
		c.mu.Unlock()
	}
	c.maybeAutoRefreshAsync(ctx, host, true)
}

func (c *QuotaController) Dispose() {
	c.mu.Lock()
	c.disposed = true
	c.stopAutoTimerLocked()
	c.mu.Unlock()
}

func (c *QuotaController) maybeAutoRefreshAsync(ctx context.Context, host *pluginsdk.Host, allowDefer bool) {
	if host == nil {
		return
	}
	c.Hydrate(ctx, host)

	c.mu.Lock()
	rt := c.rt
	activeTurns := 0
	if rt != nil {
		activeTurns = rt.ActiveTurnCount()
	}
	if c.disposed || c.usageLoading || c.usageCircuitOpen || c.usageSignInHold || !c.hasMountedUsageUILocked() || activeTurns > 0 {
		c.mu.Unlock()
		return
	}
	now := c.nowLocked()
	if !c.usageRetryAfter.IsZero() && now.Before(c.usageRetryAfter) {
		c.mu.Unlock()
		return
	}
	cd := c.cooldown()
	if latest := c.latestFreshnessLocked(); !latest.IsZero() {
		elapsed := now.Sub(latest)
		if elapsed >= 0 && elapsed < cd {
			if allowDefer && c.usageAutoTimer == nil {
				wait := cd - elapsed
				var timer *time.Timer
				timer = time.AfterFunc(wait, func() {
					c.mu.Lock()
					if c.usageAutoTimer == timer {
						c.usageAutoTimer = nil
					}
					if c.disposed {
						c.mu.Unlock()
						return
					}
					r := c.rt
					c.mu.Unlock()
					if r != nil {
						if h := r.Host(); h != nil {
							c.maybeAutoRefreshAsync(context.Background(), h, false)
						}
					}
				})
				c.usageAutoTimer = timer
			}
			c.mu.Unlock()
			return
		}
	}
	c.stopAutoTimerLocked()
	c.usageLoading = true
	c.usageManualRequested = false
	c.lastUsageAttemptAt = now
	c.mu.Unlock()

	if rt != nil {
		rt.PublishAllMountedUI(ctx, host)
	}

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.runUsageQueryBody(bgCtx, host, false)
	}()
}

func (c *QuotaController) triggerManualQueryAsync(ctx context.Context, host *pluginsdk.Host) {
	c.Hydrate(ctx, host)
	c.mu.Lock()
	if c.disposed {
		c.mu.Unlock()
		return
	}
	rt := c.rt
	c.stopAutoTimerLocked()
	c.usageSignInHold = false
	c.usageRetryAfter = time.Time{}
	c.usageManualRequested = true
	if c.usageLoading {
		c.mu.Unlock()
		return
	}
	c.usageLoading = true
	c.usageError = ""
	c.lastUsageAttemptAt = c.nowLocked()
	c.mu.Unlock()

	if rt != nil {
		rt.PublishAllMountedUI(ctx, host)
	}

	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.runUsageQueryBody(bgCtx, host, true)
	}()
}

func (c *QuotaController) runUsageQueryBody(ctx context.Context, host *pluginsdk.Host, manual bool) quota.UsageResult {
	c.mu.Lock()
	rt := c.rt
	c.mu.Unlock()

	var (
		overridePath   string
		cliVersion     string
		cliFingerprint string
		spawnFn        acpruntime.SpawnFunc
	)
	if rt != nil {
		overridePath = rt.CurrentOverridePath(ctx, host)
		spawnFn = rt.SpawnFunc()
		if cli, err := rt.CheckCLI(ctx, host, overridePath, false); err == nil && cli.Found {
			cliVersion = cli.Version
			cliFingerprint = cli.Fingerprint
		}
	}
	res := quota.QueryUsageManual(ctx, quota.QueryUsageOptions{
		Store:        acpruntime.NewHostStoreAdapter(host),
		OverridePath: overridePath,
		CLIVersion:   cliVersion,
		Fingerprint:  cliFingerprint,
		Timeout:      c.opts.UsageTimeout,
		Spawn:        spawnFn,
	})

	c.mu.Lock()
	persisted := c.applyUsageResultLocked(res, manual)
	c.mu.Unlock()

	if persisted != nil && host != nil {
		_ = host.Store().Set(ctx, StoreKeyUsageSnapshot, persisted)
	}
	if rt != nil {
		rt.PublishAllMountedUI(ctx, host)
	}
	return res
}

func (c *QuotaController) applyUsageResultLocked(res quota.UsageResult, manual bool) *quota.UsageSnapshot {
	now := c.nowLocked()
	wasManual := manual || c.usageManualRequested
	c.usageLoading = false
	c.usageManualRequested = false
	c.lastUsageAttemptAt = now

	if res.CircuitBroken {
		c.usageCircuitOpen = true
		c.usageCircuitMsg = res.CircuitReason
		c.usageError = ""
		return nil
	}
	if res.OK && res.Snapshot != nil {
		cp := *res.Snapshot
		if c.opts.UseCustomClock {
			cp.FetchedAtMs = now.UnixMilli()
		}
		c.lastUsage = &cp
		c.hadActiveMeter = true
		c.usageError = ""
		c.usageSignInHold = false
		c.usageRetryAfter = time.Time{}
		out := cp
		return &out
	}
	if res.SignInHold {
		c.usageSignInHold = true
	}
	if res.RetryAfterSec > 0 {
		c.usageRetryAfter = now.Add(time.Duration(res.RetryAfterSec) * time.Second)
	}
	if res.Error != "" && (wasManual || c.lastUsage == nil) {
		c.usageError = res.Error
	}
	return nil
}

// LastSnapshot 返回当前缓存配额快照的副本（供单测核验）。
func (c *QuotaController) LastSnapshot() *quota.UsageSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastUsage == nil {
		return nil
	}
	cp := *c.lastUsage
	return &cp
}
