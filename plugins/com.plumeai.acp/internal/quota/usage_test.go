package quota

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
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

type fakeUsageProcess struct {
	stdinR, stdinW   *io.PipeReader
	stdinPW          *io.PipeWriter
	stdoutR, stdoutW *io.PipeReader
	stdoutPW         *io.PipeWriter
	stderrR, stderrW *io.PipeReader
	stderrPW         *io.PipeWriter
	waitCh           chan error
	waitOnce         sync.Once
	killed           atomic.Int32
}

func newFakeUsageProcess(run func(stdout, stderr io.Writer, done <-chan struct{}) error) *fakeUsageProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeUsageProcess{
		stdinR:   inR,
		stdinPW:  inW,
		stdoutR:  outR,
		stdoutPW: outW,
		stderrR:  errR,
		stderrPW: errW,
		waitCh:   make(chan error, 1),
	}
	stopCh := make(chan struct{})
	go func() {
		err := run(outW, errW, stopCh)
		_ = outW.Close()
		_ = errW.Close()
		p.finish(err)
	}()
	return p
}

func (p *fakeUsageProcess) finish(err error) {
	p.waitOnce.Do(func() {
		p.waitCh <- err
		close(p.waitCh)
	})
}

func (p *fakeUsageProcess) Stdin() io.WriteCloser         { return p.stdinPW }
func (p *fakeUsageProcess) Stdout() io.ReadCloser         { return p.stdoutR }
func (p *fakeUsageProcess) Stderr() io.ReadCloser         { return p.stderrR }
func (p *fakeUsageProcess) PID() int                      { return 42 }
func (p *fakeUsageProcess) ResolvedCWD() string           { return "/tmp/iso" }
func (p *fakeUsageProcess) TempDir() string               { return "/tmp/iso" }
func (p *fakeUsageProcess) CloseStdin() error             { return p.stdinPW.Close() }
func (p *fakeUsageProcess) Wait() error                   { return <-p.waitCh }
func (p *fakeUsageProcess) Terminate(time.Duration) error { return p.Kill() }
func (p *fakeUsageProcess) Kill() error {
	p.killed.Add(1)
	_ = p.stdoutPW.Close()
	_ = p.stderrPW.Close()
	p.finish(errors.New("killed"))
	return nil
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
	var (
		spawns   atomic.Int32
		lastArgs []string
	)
	spawn := func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		spawns.Add(1)
		lastArgs = append([]string(nil), spec.Args...)
		return newFakeUsageProcess(func(stdout, stderr io.Writer, _ <-chan struct{}) error {
			_, _ = stderr.Write([]byte("SUPER_SECRET_STDERR_TOKEN"))
			_, _ = stdout.Write([]byte(`{"num_turns":1,"conversation_id":"conv-bad"}`))
			return nil
		}), nil
	}

	res := QueryUsageManual(context.Background(), QueryUsageOptions{
		Store:   store,
		Timeout: 2 * time.Second,
		Spawn:   spawn,
	})
	if !res.CircuitBroken {
		t.Fatalf("expected circuit breaker tripped, got %+v", res)
	}
	if strings.Contains(res.Error, "SUPER_SECRET_STDERR_TOKEN") || strings.Contains(res.CircuitReason, "SUPER_SECRET_STDERR_TOKEN") {
		t.Fatalf("stderr leaked into usage result: %+v", res)
	}
	for _, a := range lastArgs {
		if a == "--disable-slash-commands" {
			t.Fatalf("forbidden flag --disable-slash-commands present: %v", lastArgs)
		}
	}

	// 熔断后再次调用必须直接短路，不再 spawn。
	res2 := QueryUsageManual(context.Background(), QueryUsageOptions{Store: store, Spawn: spawn})
	if !res2.CircuitBroken || spawns.Load() != 1 {
		t.Fatalf("expected circuit short-circuit with spawnCount=1, got %+v spawns=%d", res2, spawns.Load())
	}
}

func TestQueryUsageManualStdoutCapForceKill(t *testing.T) {
	var proc *fakeUsageProcess
	spawn := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		proc = newFakeUsageProcess(func(stdout, _ io.Writer, _ <-chan struct{}) error {
			_, _ = stdout.Write([]byte(strings.Repeat("x", MaxUsageStdoutBytes+10)))
			return nil
		})
		return proc, nil
	}
	res := QueryUsageManual(context.Background(), QueryUsageOptions{Timeout: 2 * time.Second, Spawn: spawn})
	if res.OK || !strings.Contains(res.Error, "64 KiB") || proc.killed.Load() == 0 {
		t.Fatalf("expected 64 KiB cap error and terminate, got res=%+v killed=%d", res, proc.killed.Load())
	}
}

func TestQueryUsageManualUsesUsageSubcommand(t *testing.T) {
	realPayload := "checking quota...\n" + `{"conversation_id":"","status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.65,"reset_time":"2026-12-13T03:50:13Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.98,"reset_time":"2026-12-07T11:09:49Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","name":"Quota","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`
	var lastArgs []string
	spawn := func(_ context.Context, spec enginekit.ProcessSpec) (enginekit.Process, error) {
		lastArgs = append([]string(nil), spec.Args...)
		return newFakeUsageProcess(func(stdout, _ io.Writer, _ <-chan struct{}) error {
			_, _ = stdout.Write([]byte(realPayload))
			return nil
		}), nil
	}
	res := QueryUsageManual(context.Background(), QueryUsageOptions{
		CLIVersion: "1.5.22",
		Timeout:    2 * time.Second,
		Spawn:      spawn,
	})
	if !res.OK || len(res.Windows) != 3 {
		t.Fatalf("expected OK with 3 windows, got %+v", res)
	}
	if strings.Join(lastArgs, " ") != "usage --json" {
		t.Fatalf("got args %v, want [usage --json]", lastArgs)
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
	spawnTimeout := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return newFakeUsageProcess(func(_, stderr io.Writer, _ <-chan struct{}) error {
			_, _ = stderr.Write([]byte("Authentication required. Please visit the URL https://accounts.google.com/secret_state_xyz"))
			time.Sleep(500 * time.Millisecond)
			return nil
		}), nil
	}
	resTimeout := QueryUsageManual(context.Background(), QueryUsageOptions{
		CLIVersion: "1.5.25",
		Timeout:    100 * time.Millisecond,
		Spawn:      spawnTimeout,
	})
	if resTimeout.OK || !resTimeout.SignInHold || resTimeout.FailureKind != FailureKindMissingCredentials {
		t.Fatalf("expected SignInHold on interactive sign-in timeout, got %+v", resTimeout)
	}
	if strings.Contains(resTimeout.Error, "secret_state_xyz") {
		t.Fatalf("stderr leaked into error: %q", resTimeout.Error)
	}

	// 2. AGY_ERROR 429 限流识别并提取 Retry-After 秒数。
	spawnRate := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return newFakeUsageProcess(func(_, stderr io.Writer, _ <-chan struct{}) error {
			_, _ = stderr.Write([]byte("AGY_ERROR: {\"status\":\"RESOURCE_EXHAUSTED\",\"error_code\":429}\nRetry-After: 120"))
			return errors.New("exit 1")
		}), nil
	}
	resRate := QueryUsageManual(context.Background(), QueryUsageOptions{
		CLIVersion: "1.5.25",
		Timeout:    2 * time.Second,
		Spawn:      spawnRate,
	})
	if resRate.OK || resRate.SignInHold || resRate.FailureKind != FailureKindRateLimited || resRate.RetryAfterSec != 120 {
		t.Fatalf("expected rate-limited failure with RetryAfterSec=120, got %+v", resRate)
	}

	// 3. AGY_ERROR 403 无订阅权限同样置 SignInHold。
	spawnNoSub := func(_ context.Context, _ enginekit.ProcessSpec) (enginekit.Process, error) {
		return newFakeUsageProcess(func(_, stderr io.Writer, _ <-chan struct{}) error {
			_, _ = stderr.Write([]byte(`AGY_ERROR: {"status":"PERMISSION_DENIED","error_code":403}`))
			return errors.New("exit 1")
		}), nil
	}
	resNoSub := QueryUsageManual(context.Background(), QueryUsageOptions{
		CLIVersion: "1.5.25",
		Timeout:    2 * time.Second,
		Spawn:      spawnNoSub,
	})
	if resNoSub.OK || !resNoSub.SignInHold || resNoSub.FailureKind != FailureKindNoSubscription {
		t.Fatalf("expected no-subscription SignInHold, got %+v", resNoSub)
	}
}
