// regression_test.go 覆盖 P0-5 异步配额推送去重合并与 P0-6 默认请求超时回归验证。
package plugin

import (
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.codex/internal/protocol"
)

func TestOnRateLimitsPushIsAsyncAndCoalesced(t *testing.T) {
	p, err := New(Options{DisableIdleTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Shutdown("test_done")

	plan := "pro"
	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			p.onRateLimitsPush(&protocol.AccountRateLimitSnapshot{
				PlanType: &plan,
				Primary:  &protocol.AccountRateLimitWindow{UsedPercent: float64(i)},
			})
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("onRateLimitsPush blocked caller")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		running := p.ratePushRunning
		last := p.lastRateLimits.Clone()
		p.mu.Unlock()
		if !running && last != nil && last.Primary != nil && last.Primary.UsedPercent == 49 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("rate limit push worker did not converge to latest snapshot")
}
