// usage_sync.go 实现与 Orca 对齐的 Antigravity 配额低频自动同步调度：
// 仅在设置页或侧栏配额环挂载时运行（默认 15 分钟轮询、5 分钟最小冷却、启动延迟 1 秒、
// 交互登录永久挂起 SignInHold、30 秒至 15 分钟指数退避与 Retry-After 尊重），全部卸载或退出时零泄漏停表。
package app

import (
	"context"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/quota"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	DefaultUsagePollInterval       = 15 * time.Minute
	DefaultUsageMinRefetchInterval = 5 * time.Minute
	DefaultUsageStartupDelay       = 1 * time.Second
	DefaultUsageFailureBackoffMin  = 30 * time.Second
	DefaultUsageFailureBackoffMax  = 15 * time.Minute
	maxUsageFailureStreak          = 8
)

func (p *Plugin) now() time.Time {
	if p.opts.NowFunc != nil {
		return p.opts.NowFunc()
	}
	return time.Now()
}

func (p *Plugin) usagePollInterval() time.Duration {
	if p.opts.UsagePollInterval > 0 {
		return p.opts.UsagePollInterval
	}
	return DefaultUsagePollInterval
}

func (p *Plugin) usageMinRefetchInterval() time.Duration {
	if p.opts.UsageMinRefetchInterval > 0 {
		return p.opts.UsageMinRefetchInterval
	}
	return DefaultUsageMinRefetchInterval
}

func (p *Plugin) usageStartupDelay() time.Duration {
	if p.opts.UsageStartupDelay > 0 {
		return p.opts.UsageStartupDelay
	}
	return DefaultUsageStartupDelay
}

func (p *Plugin) usageFailureBackoffBounds() (time.Duration, time.Duration) {
	minB := p.opts.UsageFailureBackoffMin
	if minB <= 0 {
		minB = DefaultUsageFailureBackoffMin
	}
	maxB := p.opts.UsageFailureBackoffMax
	if maxB <= 0 {
		maxB = DefaultUsageFailureBackoffMax
	}
	if maxB < minB {
		maxB = minB
	}
	return minB, maxB
}

func (p *Plugin) ensureUsageAutoSync(host *pluginsdk.Host) {
	if host == nil || p.opts.DisableUsageAutoSync {
		return
	}
	p.mu.Lock()
	if p.usageDisposed || (!p.settingsUI.mounted && !p.railMeterUI.mounted) {
		p.mu.Unlock()
		return
	}
	p.usageHost = host
	if p.usagePollCancel != nil {
		kick := p.usagePollKick
		p.mu.Unlock()
		select {
		case kick <- struct{}{}:
		default:
		}
		return
	}
	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	kick := make(chan struct{}, 1)
	p.usagePollCancel = cancel
	p.usagePollDone = done
	p.usagePollKick = kick
	p.mu.Unlock()

	go p.usagePollLoop(loopCtx, done, kick)
}

func (p *Plugin) kickUsageAutoSync(host *pluginsdk.Host) {
	if p.opts.DisableUsageAutoSync {
		return
	}
	p.mu.Lock()
	if host != nil {
		p.usageHost = host
	}
	kick := p.usagePollKick
	mounted := p.settingsUI.mounted || p.railMeterUI.mounted
	disposed := p.usageDisposed
	p.mu.Unlock()
	if disposed || !mounted || kick == nil {
		return
	}
	select {
	case kick <- struct{}{}:
	default:
	}
}

func (p *Plugin) stopUsageAutoSync() {
	p.mu.Lock()
	cancel := p.usagePollCancel
	done := p.usagePollDone
	p.usagePollCancel = nil
	p.usagePollDone = nil
	p.usagePollKick = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (p *Plugin) usagePollLoop(ctx context.Context, done chan struct{}, kick <-chan struct{}) {
	defer close(done)
	startupTimer := time.NewTimer(p.usageStartupDelay())
	defer startupTimer.Stop()
	ticker := time.NewTicker(p.usagePollInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-startupTimer.C:
			p.tryAutoRefreshUsage(ctx)
		case <-ticker.C:
			p.tryAutoRefreshUsage(ctx)
		case <-kick:
			p.tryAutoRefreshUsage(ctx)
		}
	}
}

func (p *Plugin) tryAutoRefreshUsage(ctx context.Context) {
	if ctx.Err() != nil || p.opts.DisableUsageAutoSync {
		return
	}
	p.mu.Lock()
	host := p.usageHost
	p.mu.Unlock()
	if host == nil {
		return
	}
	p.hydrateUsageFromStore(ctx, host)

	now := p.now()
	p.mu.Lock()
	if !p.shouldAutoRefreshUsageLocked(now) {
		p.mu.Unlock()
		return
	}
	p.usageLoading = true
	p.mu.Unlock()

	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	p.runUsageQueryBody(queryCtx, host, false)
}

func (p *Plugin) shouldAutoRefreshUsageLocked(now time.Time) bool {
	if p.opts.DisableUsageAutoSync || p.usageDisposed {
		return false
	}
	if !p.settingsUI.mounted && !p.railMeterUI.mounted {
		return false
	}
	if p.usageLoading || p.usageCircuitOpen || p.usageSignInHold {
		return false
	}
	if p.cachedCLI != nil && (!p.cachedCLI.Found || !p.cachedCLI.Supported) {
		return false
	}
	if !p.usageNextAutoAt.IsZero() && now.Before(p.usageNextAutoAt) {
		return false
	}
	if p.lastUsage != nil && p.lastUsage.FetchedAtMs > 0 {
		age := now.Sub(time.UnixMilli(p.lastUsage.FetchedAtMs))
		if age >= 0 && age < p.usageMinRefetchInterval() {
			return false
		}
	}
	return true
}

func (p *Plugin) applyUsageResultLocked(res quota.UsageResult, now time.Time) {
	p.usageLoading = false
	switch {
	case res.CircuitBroken:
		p.usageCircuitOpen = true
		p.usageCircuitMsg = res.CircuitReason
		p.usageError = res.Error
		p.usageFailureStreak = 0
		p.usageNextAutoAt = time.Time{}
	case res.OK && res.Snapshot != nil:
		cp := *res.Snapshot
		p.lastUsage = &cp
		p.usageCircuitOpen = false
		p.usageCircuitMsg = ""
		p.usageError = ""
		p.usageSignInHold = false
		p.usageFailureStreak = 0
		p.usageNextAutoAt = time.Time{}
		p.hadActiveMeter = true
	default:
		p.usageError = res.Error
		if res.SignInHold {
			p.usageSignInHold = true
			p.usageFailureStreak = 0
			p.usageNextAutoAt = time.Time{}
			return
		}
		if p.usageFailureStreak < maxUsageFailureStreak {
			p.usageFailureStreak++
		}
		minB, maxB := p.usageFailureBackoffBounds()
		backoff := minB
		for i := 1; i < p.usageFailureStreak && backoff < maxB; i++ {
			backoff *= 2
			if backoff > maxB {
				backoff = maxB
			}
		}
		if res.RetryAfterSec > 0 {
			if ra := time.Duration(res.RetryAfterSec) * time.Second; ra > backoff {
				backoff = ra
			}
		}
		p.usageNextAutoAt = now.Add(backoff)
	}
}

func (p *Plugin) resetUsageAutoSyncGateLocked() {
	p.usageSignInHold = false
	p.usageFailureStreak = 0
	p.usageNextAutoAt = time.Time{}
}

// onTurnCompletedUsageSync 在一次正常对话回合完成后解除登录挂起并按 5 分钟冷却门控触发同步。
func (p *Plugin) onTurnCompletedUsageSync(host *pluginsdk.Host) {
	if host == nil || p.opts.DisableUsageAutoSync {
		return
	}
	p.mu.Lock()
	if p.usageSignInHold {
		p.usageSignInHold = false
		p.usageFailureStreak = 0
		p.usageNextAutoAt = time.Time{}
	}
	mounted := p.settingsUI.mounted || p.railMeterUI.mounted
	p.mu.Unlock()
	if mounted {
		p.kickUsageAutoSync(host)
	}
}
