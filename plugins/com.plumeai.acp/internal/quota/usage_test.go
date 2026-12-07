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

func TestQueryUsageManualVersionRouting(t *testing.T) {
	realPayload := "checking quota...\n" + `{"conversation_id":"","status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.65,"reset_time":"2026-12-13T03:50:13Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.98,"reset_time":"2026-12-07T11:09:49Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","name":"Quota","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

	cases := []struct {
		name       string
		cliVersion string
		wantArgs   []string
	}{
		{
			name:       "1.5.22 uses usage subcommand",
			cliVersion: "1.5.22",
			wantArgs:   []string{"usage", "--json"},
		},
		{
			name:       "1.5.25 uses usage subcommand",
			cliVersion: "1.5.25",
			wantArgs:   []string{"usage", "--json"},
		},
		{
			name:       "1.5.21 falls back to print slash usage",
			cliVersion: "1.5.21",
			wantArgs:   []string{"-p", "/usage", "--output-format", "json"},
		},
		{
			name:       "empty version falls back to print slash usage",
			cliVersion: "",
			wantArgs:   []string{"-p", "/usage", "--output-format", "json"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
				CLIVersion: tc.cliVersion,
				Timeout:    2 * time.Second,
			})
			if !res.OK || len(res.Windows) != 3 {
				t.Fatalf("expected OK with 3 windows, got %+v", res)
			}
			if strings.Join(br.lastArgs, " ") != strings.Join(tc.wantArgs, " ") {
				t.Fatalf("got args %v, want %v", br.lastArgs, tc.wantArgs)
			}
			if res.Windows[0].WindowHours != 168 || res.Windows[1].WindowHours != 5 {
				t.Fatalf("unexpected window hours: %+v", res.Windows)
			}
			if res.Windows[2].WindowHours != 168 || res.Windows[2].ResetAt != "" {
				t.Fatalf("expected window field inference and epoch-0 cleared, got %+v", res.Windows[2])
			}
		})
	}
}

func TestParseUsageOutputRejectsNonSuccessStatusAndFallbackUnexpectedUsageArg(t *testing.T) {
	// 1. status != SUCCESS 必须判失败，不能错误采用窗口数据。
	bad := ParseUsageOutput(`{"status":"ERROR","message":"quota service unavailable","command":{"data":{"groups":[{"name":"G","buckets":[{"remaining_fraction":0.5}]}]}}}`, 1700000000000)
	if bad.OK || !strings.Contains(bad.Error, "quota service unavailable") {
		t.Fatalf("expected non-SUCCESS status rejected, got %+v", bad)
	}

	// 2. agy usage --json 遇到 unexpected argument "usage" 时自动回退 -p /usage --output-format json，且不泄漏 stderr。
	var calls [][]string
	br := &fakeUsageBridge{
		onSub: func(procID string, fn func(pluginapi.ProcessStdioEvent)) {
			if len(calls) == 1 {
				fn(pluginapi.ProcessStdioEvent{
					ProcID:     procID,
					Kind:       "stderr",
					DataBase64: base64.StdEncoding.EncodeToString([]byte(`error: unexpected argument "usage" SECRET_TOKEN_123`)),
				})
				fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 2})
				return
			}
			fn(pluginapi.ProcessStdioEvent{
				ProcID:     procID,
				Kind:       "stdout",
				DataBase64: base64.StdEncoding.EncodeToString([]byte(`{"status":"SUCCESS","num_turns":0,"command":{"data":{"groups":[{"name":"Gemini","buckets":[{"id":"b1","window":"5h","remaining_fraction":0.8}]}]}}}`)),
			})
			fn(pluginapi.ProcessStdioEvent{ProcID: procID, Kind: "exit", ExitCode: 0})
		},
	}
	// 包装 bridge 记录每次 spawn 的 args。
	wrapped := &recordingUsageBridge{fakeUsageBridge: br, calls: &calls}
	res := QueryUsageManual(context.Background(), QueryUsageOptions{
		Bridge:     wrapped,
		CLIVersion: "1.5.25",
		Timeout:    2 * time.Second,
	})
	if !res.OK || len(res.Windows) != 1 || len(calls) != 2 {
		t.Fatalf("expected fallback to succeed in 2 calls, got res=%+v calls=%v", res, calls)
	}
	if strings.Join(calls[0], " ") != "usage --json" || strings.Join(calls[1], " ") != "-p /usage --output-format json" {
		t.Fatalf("unexpected fallback call args: %v", calls)
	}
}

type recordingUsageBridge struct {
	*fakeUsageBridge
	calls *[][]string
}

func (r *recordingUsageBridge) Spawn(ctx context.Context, req pluginsdk.ProcessSpawnRequest) (pluginsdk.ProcessSpawnResult, error) {
	*r.calls = append(*r.calls, append([]string(nil), req.Args...))
	return r.fakeUsageBridge.Spawn(ctx, req)
}
