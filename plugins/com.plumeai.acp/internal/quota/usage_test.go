package quota

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type memQuotaStore struct {
	mu sync.Mutex
	m  map[string]json.RawMessage
}

func (s *memQuotaStore) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok, nil
}

func (s *memQuotaStore) Set(_ context.Context, key string, val any) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.m[key] = b
	s.mu.Unlock()
	return nil
}

type fakeUsageBridge struct {
	mu         sync.Mutex
	onSub      func(procID string, fn func(pluginapi.ProcessStdioEvent))
	spawnCount int
	lastArgs   []string
	killed     int
}

func (b *fakeUsageBridge) Resolve(_ context.Context, _ pluginsdk.ProcessResolveRequest) (acp.ResolveResult, error) {
	return acp.ResolveResult{Found: true, Path: "/bin/agy"}, nil
}

func (b *fakeUsageBridge) Spawn(_ context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	b.mu.Lock()
	b.spawnCount++
	b.lastArgs = append([]string(nil), req.Args...)
	b.mu.Unlock()
	return pluginsdk.ProcessSpawnResult{ProcID: "usage-1", PID: 1, ResolvedCWD: "/tmp/iso"}, nil
}

func (b *fakeUsageBridge) Write(_ context.Context, _ string, data []byte) (pluginsdk.ProcessWriteResult, error) {
	return pluginsdk.ProcessWriteResult{BytesWritten: len(data)}, nil
}

func (b *fakeUsageBridge) CloseStdin(_ context.Context, _ string) error { return nil }

func (b *fakeUsageBridge) Kill(_ context.Context, _ string, _ bool) (pluginsdk.ProcessKillResult, error) {
	b.mu.Lock()
	b.killed++
	b.mu.Unlock()
	return pluginsdk.ProcessKillResult{OK: true, Exited: true}, nil
}

func (b *fakeUsageBridge) OnEvent(procID string, fn func(pluginapi.ProcessStdioEvent)) func() {
	if b.onSub != nil {
		go b.onSub(procID, fn)
	}
	return func() {}
}

func TestParseUsageOutputStructuredAndEpochZeroReset(t *testing.T) {
	raw := `{
		"num_turns": 0,
		"command": {
			"data": {
				"groups": [
					{
						"label": "Gemini Pro",
						"buckets": [
							{"label": "5 小时配额", "remainingFraction": 0.65, "resetTime": "2099-01-01T00:00:00Z", "windowHours": 5},
							{"label": "每周配额", "remainingFraction": 0.40, "resetTime": "1970-01-01T00:00:00Z", "windowHours": 168}
						]
					}
				]
			}
		}
	}`
	res := ParseUsageOutput(raw, 1700000000000)
	if !res.OK || len(res.Windows) != 2 {
		t.Fatalf("expected 2 parsed windows, got %+v", res)
	}
	if res.Windows[0].RemainingPercent != 65 || res.Windows[0].ResetAt != "2099-01-01T00:00:00Z" {
		t.Fatalf("unexpected window 0: %+v", res.Windows[0])
	}
	if res.Windows[1].ResetAt != "" {
		t.Fatalf("epoch-0 resetTime must be cleared, got %q", res.Windows[1].ResetAt)
	}
}

func TestQueryUsageManualCircuitBreakerAndZeroStderrLeak(t *testing.T) {
	store := &memQuotaStore{m: make(map[string]json.RawMessage)}
	br := &fakeUsageBridge{
		onSub: func(procID string, fn func(pluginapi.ProcessStdioEvent)) {
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stderr",
				DataBase64: base64.StdEncoding.EncodeToString([]byte("SUPER_SECRET_STDERR_TOKEN")),
			})
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stdout",
				DataBase64: base64.StdEncoding.EncodeToString([]byte(`{"num_turns":1,"conversation_id":"conv-bad"}`)),
			})
			fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
		},
	}

	res := QueryUsageManual(context.Background(), QueryUsageOptions{
		Bridge:  br,
		Store:   store,
		Timeout: 2 * time.Second,
	})
	if !res.CircuitBroken {
		t.Fatalf("expected circuit breaker tripped, got %+v", res)
	}
	if strings.Contains(res.Error, "SUPER_SECRET_STDERR_TOKEN") || strings.Contains(res.CircuitReason, "SUPER_SECRET_STDERR_TOKEN") {
		t.Fatalf("stderr leaked into usage result: %+v", res)
	}
	// 验证不传 --disable-slash-commands。
	for _, a := range br.lastArgs {
		if a == "--disable-slash-commands" {
			t.Fatalf("forbidden flag --disable-slash-commands present: %v", br.lastArgs)
		}
	}

	// 熔断后再次调用必须直接短路，不再 spawn。
	res2 := QueryUsageManual(context.Background(), QueryUsageOptions{Bridge: br, Store: store})
	if !res2.CircuitBroken || br.spawnCount != 1 {
		t.Fatalf("expected circuit short-circuit with spawnCount=1, got %+v spawns=%d", res2, br.spawnCount)
	}
}

func TestQueryUsageManualStdoutCapForceKill(t *testing.T) {
	br := &fakeUsageBridge{
		onSub: func(procID string, fn func(pluginapi.ProcessStdioEvent)) {
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stdout",
				DataBase64: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", MaxUsageStdoutBytes+10))),
			})
		},
	}
	res := QueryUsageManual(context.Background(), QueryUsageOptions{Bridge: br, Timeout: 2 * time.Second})
	if res.OK || !strings.Contains(res.Error, "64 KiB") || br.killed == 0 {
		t.Fatalf("expected 64 KiB cap error and force kill, got res=%+v killed=%d", res, br.killed)
	}
}

func TestQueryUsageManualUsesUsageSubcommand(t *testing.T) {
	realPayload := "checking quota...\n" + `{"conversation_id":"","status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.65,"reset_time":"2026-12-13T03:50:13Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.98,"reset_time":"2026-12-07T11:09:49Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","name":"Quota","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

	br := &fakeUsageBridge{
		onSub: func(procID string, fn func(pluginapi.ProcessStdioEvent)) {
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stdout",
				DataBase64: base64.StdEncoding.EncodeToString([]byte(realPayload)),
			})
			fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
		},
	}
	res := QueryUsageManual(context.Background(), QueryUsageOptions{
		Bridge:     br,
		CLIVersion: "1.5.22",
		Timeout:    2 * time.Second,
	})
	if !res.OK || len(res.Windows) != 3 {
		t.Fatalf("expected OK with 3 windows, got %+v", res)
	}
	if strings.Join(br.lastArgs, " ") != "usage --json" {
		t.Fatalf("got args %v, want [usage --json]", br.lastArgs)
	}
	if res.Windows[0].WindowHours != 168 || res.Windows[1].WindowHours != 5 {
		t.Fatalf("unexpected window hours: %+v", res.Windows)
	}
	if res.Windows[2].WindowHours != 168 || res.Windows[2].ResetAt != "" {
		t.Fatalf("expected window field inference and epoch-0 cleared, got %+v", res.Windows[2])
	}
}

func TestParseUsageOutputRejectsNonSuccessStatus(t *testing.T) {
	bad := ParseUsageOutput(`{"status":"ERROR","message":"quota service unavailable","command":{"data":{"groups":[{"name":"G","buckets":[{"remaining_fraction":0.5}]}]}}}`, 1700000000000)
	if bad.OK || !strings.Contains(bad.Error, "quota service unavailable") {
		t.Fatalf("expected non-SUCCESS status rejected, got %+v", bad)
	}
}

func TestQueryUsageClassifiesSignInHoldRateLimitAndInteractiveTimeout(t *testing.T) {
	// 1. 交互登录导致超时时必须触发 SignInHold 且不泄露 URL/stderr。
	brTimeout := &fakeUsageBridge{
		onSub: func(procID string, fn func(pluginapi.ProcessStdioEvent)) {
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stderr",
				DataBase64: base64.StdEncoding.EncodeToString([]byte("Authentication required. Please visit the URL https://accounts.google.com/secret_state_xyz")),
			})
		},
	}
	resTimeout := QueryUsageManual(context.Background(), QueryUsageOptions{
		Bridge:     brTimeout,
		CLIVersion: "1.5.25",
		Timeout:    80 * time.Millisecond,
	})
	if resTimeout.OK || !resTimeout.SignInHold || resTimeout.FailureKind != FailureKindMissingCredentials {
		t.Fatalf("expected SignInHold on interactive sign-in timeout, got %+v", resTimeout)
	}
	if strings.Contains(resTimeout.Error, "secret_state_xyz") {
		t.Fatalf("stderr leaked into error: %q", resTimeout.Error)
	}

	// 2. AGY_ERROR 429 限流识别并提取 Retry-After 秒数。
	brRate := &fakeUsageBridge{
		onSub: func(procID string, fn func(pluginapi.ProcessStdioEvent)) {
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stderr",
				DataBase64: base64.StdEncoding.EncodeToString([]byte("AGY_ERROR: {\"status\":\"RESOURCE_EXHAUSTED\",\"error_code\":429}\nRetry-After: 120")),
			})
			fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 1})
		},
	}
	resRate := QueryUsageManual(context.Background(), QueryUsageOptions{
		Bridge:     brRate,
		CLIVersion: "1.5.25",
		Timeout:    2 * time.Second,
	})
	if resRate.OK || resRate.SignInHold || resRate.FailureKind != FailureKindRateLimited || resRate.RetryAfterSec != 120 {
		t.Fatalf("expected rate-limited failure with RetryAfterSec=120, got %+v", resRate)
	}

	// 3. AGY_ERROR 403 无订阅权限同样置 SignInHold 避免后台反复轮询。
	brNoSub := &fakeUsageBridge{
		onSub: func(procID string, fn func(pluginapi.ProcessStdioEvent)) {
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stderr",
				DataBase64: base64.StdEncoding.EncodeToString([]byte(`AGY_ERROR: {"status":"PERMISSION_DENIED","error_code":403}`)),
			})
			fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 1})
		},
	}
	resNoSub := QueryUsageManual(context.Background(), QueryUsageOptions{
		Bridge:     brNoSub,
		CLIVersion: "1.5.25",
		Timeout:    2 * time.Second,
	})
	if resNoSub.OK || !resNoSub.SignInHold || resNoSub.FailureKind != FailureKindNoSubscription {
		t.Fatalf("expected no-subscription SignInHold, got %+v", resNoSub)
	}
}
