// Package quota 实现 Antigravity `agy usage --json` 配额查询、结构化解析、失败分类与异常熔断保护。
//
// usage.go 负责直跑 `agy usage --json`、64 KiB stdout 封顶、零 stderr 透传与熔断持久化。
package quota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
)

const (
	UsageCircuitBrokenStoreKey = "usage_circuit_broken"
	DefaultUsageTimeout        = 20 * time.Second
	MaxUsageStdoutBytes        = 64 * 1024
)

// UsageWindow 描述单个配额时间窗口（如 5 小时或每周配额）。
type UsageWindow struct {
	ID               string  `json:"id"`
	Label            string  `json:"label"`
	Group            string  `json:"group,omitempty"`
	UsedPercent      float64 `json:"usedPercent"`
	RemainingPercent float64 `json:"remainingPercent"`
	ResetAt          string  `json:"resetAt,omitempty"`
	WindowHours      int     `json:"windowHours,omitempty"`
}

// UsageSnapshot 是持久化与 UI 展示共用的脱敏配额快照。
type UsageSnapshot struct {
	Windows     []UsageWindow `json:"windows"`
	Summary     string        `json:"summary,omitempty"`
	Plan        string        `json:"plan,omitempty"`
	FetchedAtMs int64         `json:"fetchedAtMs"`
}

// UsageResult 描述手动 `/usage` 查询的完整返回结果。
type UsageResult struct {
	OK            bool           `json:"ok"`
	Snapshot      *UsageSnapshot `json:"snapshot,omitempty"`
	Windows       []UsageWindow  `json:"windows,omitempty"`
	FetchedAtMs   int64          `json:"fetchedAtMs,omitempty"`
	CircuitBroken bool           `json:"circuitBroken,omitempty"`
	CircuitReason string         `json:"circuitReason,omitempty"`
	FailureKind   string         `json:"failureKind,omitempty"`
	SignInHold    bool           `json:"signInHold,omitempty"`
	RetryAfterSec int            `json:"retryAfterSec,omitempty"`
	Error         string         `json:"error,omitempty"`
}

// QueryUsageOptions 配置手动配额查询（支持注入 Spawn 便于离线单测）。
type QueryUsageOptions struct {
	Store        antigravity.StoreBridge
	OverridePath string
	CLIVersion   string
	Fingerprint  string
	ResetCircuit bool
	Timeout      time.Duration
	Spawn        func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error)
}

type usageCircuitState struct {
	Broken      bool   `json:"broken"`
	Reason      string `json:"reason,omitempty"`
	CLIVersion  string `json:"cliVersion,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	AtMs        int64  `json:"atMs,omitempty"`
}

// ResetUsageCircuitState 显式清除持久化的 `/usage` 熔断标记（如用户点击重新检测或 CLI 升级后）。
func ResetUsageCircuitState(ctx context.Context, store antigravity.StoreBridge) {
	if store == nil {
		return
	}
	// 清理熔断标记失败不阻断后续查询。
	_ = store.Set(ctx, UsageCircuitBrokenStoreKey, usageCircuitState{Broken: false, AtMs: time.Now().UnixMilli()})
}

// LoadUsageCircuitState 读取持久化的 `/usage` 熔断状态。
func LoadUsageCircuitState(ctx context.Context, store antigravity.StoreBridge) (bool, string) {
	return LoadUsageCircuitStateFor(ctx, store, "", "")
}

// LoadUsageCircuitStateFor 按当前 CLI 版本与二进制指纹读取熔断状态；若 CLI 已更新则自动解除熔断。
func LoadUsageCircuitStateFor(ctx context.Context, store antigravity.StoreBridge, cliVersion, fingerprint string) (bool, string) {
	if store == nil {
		return false, ""
	}
	raw, exists, err := store.Get(ctx, UsageCircuitBrokenStoreKey)
	if err != nil || !exists || len(raw) == 0 {
		return false, ""
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil && b {
		return true, msgUsageCircuitBrokenDefault
	}
	var st usageCircuitState
	if json.Unmarshal(raw, &st) == nil && st.Broken {
		verChanged := cliVersion != "" && st.CLIVersion != "" && st.CLIVersion != cliVersion
		fpChanged := fingerprint != "" && st.Fingerprint != "" && st.Fingerprint != fingerprint
		if verChanged || fpChanged {
			ResetUsageCircuitState(ctx, store)
			return false, ""
		}
		reason := st.Reason
		if reason == "" {
			reason = msgUsageCircuitBrokenDefault
		}
		return true, reason
	}
	return false, ""
}

// QueryUsageManual 执行 `agy usage --json`（要求 agy >= 1.5.22）获取结构化配额快照。
func QueryUsageManual(ctx context.Context, opts QueryUsageOptions) UsageResult {
	if opts.ResetCircuit {
		ResetUsageCircuitState(ctx, opts.Store)
	} else if broken, reason := LoadUsageCircuitStateFor(ctx, opts.Store, strings.TrimSpace(opts.CLIVersion), strings.TrimSpace(opts.Fingerprint)); broken {
		return UsageResult{CircuitBroken: true, CircuitReason: reason, Error: reason}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultUsageTimeout
	}
	return runUsageQueryOnce(ctx, opts, []string{"usage", "--json"}, timeout)
}

func runUsageQueryOnce(ctx context.Context, opts QueryUsageOptions, args []string, timeout time.Duration) UsageResult {
	if timeout <= 0 {
		return UsageResult{FailureKind: FailureKindTimeout, Error: msgUsageTimeout}
	}
	spawnFn := opts.Spawn
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}

	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	proc, err := spawnFn(tctx, enginekit.ProcessSpec{
		Binary:       antigravity.BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
		SearchHints:  antigravity.BinarySearchHints(),
		Args:         args,
		Env:          map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"},
		StripEnv:     append([]string(nil), antigravity.StripEnvPatterns...),
	})
	if err != nil {
		return UsageResult{Error: msgUsageSpawnFailed}
	}
	defer func() {
		_ = proc.Terminate(3 * time.Second)
	}()

	var (
		mu       sync.Mutex
		outBuf   bytes.Buffer
		errBuf   bytes.Buffer
		overflow bool
		exitCode int
		readWG   sync.WaitGroup
	)

	if stdout := proc.Stdout(); stdout != nil {
		readWG.Add(1)
		go func() {
			defer readWG.Done()
			buf := make([]byte, 4096)
			for {
				n, rerr := stdout.Read(buf)
				if n > 0 {
					mu.Lock()
					if outBuf.Len()+n > MaxUsageStdoutBytes {
						overflow = true
						mu.Unlock()
						_ = proc.Terminate(2 * time.Second)
						return
					}
					outBuf.Write(buf[:n])
					mu.Unlock()
				}
				if rerr != nil {
					return
				}
			}
		}()
	}

	if stderr := proc.Stderr(); stderr != nil {
		readWG.Add(1)
		go func() {
			defer readWG.Done()
			// 仅在内存有限缓冲内检测固定特征短语（绝不透传或拼入返回错误文本）。
			const maxInternalStderrScan = 4096
			chunk, _ := io.ReadAll(io.LimitReader(stderr, maxInternalStderrScan))
			mu.Lock()
			errBuf.Write(chunk)
			mu.Unlock()
			_, _ = io.Copy(io.Discard, stderr)
		}()
	}

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		readWG.Wait()
		werr := proc.Wait()
		mu.Lock()
		if werr != nil {
			var exitErr *exec.ExitError
			if errors.As(werr, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else {
				exitCode = -1
			}
		} else {
			exitCode = 0
		}
		mu.Unlock()
	}()

	var timedOut, aborted bool
	select {
	case <-doneCh:
	case <-tctx.Done():
		_ = proc.Terminate(2 * time.Second)
		if ctx.Err() != nil {
			aborted = true
		} else {
			timedOut = true
		}
		select {
		case <-doneCh:
		case <-time.After(250 * time.Millisecond):
		}
	}

	mu.Lock()
	rawOut := outBuf.String()
	stderrLower := strings.ToLower(errBuf.String())
	isOverflow := overflow
	code := exitCode
	mu.Unlock()

	if aborted {
		return UsageResult{Error: msgUsageCanceled}
	}
	if timedOut {
		if stderrShowsInteractiveSignIn(stderrLower) {
			return UsageResult{
				FailureKind: FailureKindMissingCredentials,
				SignInHold:  true,
				Error:       msgUsageUnauth,
			}
		}
		return UsageResult{FailureKind: FailureKindTimeout, Error: msgUsageTimeout}
	}
	if isOverflow {
		return UsageResult{Error: msgUsageOverflow}
	}

	parsed := ParseUsageOutput(rawOut, time.Now().UnixMilli())
	if parsed.CircuitBroken {
		if opts.Store != nil {
			_ = opts.Store.Set(ctx, UsageCircuitBrokenStoreKey, usageCircuitState{
				Broken:      true,
				Reason:      parsed.CircuitReason,
				CLIVersion:  strings.TrimSpace(opts.CLIVersion),
				Fingerprint: strings.TrimSpace(opts.Fingerprint),
				AtMs:        time.Now().UnixMilli(),
			})
		}
		return parsed
	}
	if !parsed.OK {
		if classified := classifyUsageFailure(rawOut, stderrLower); classified != nil {
			parsed.FailureKind = classified.kind
			parsed.SignInHold = classified.signInHold
			parsed.RetryAfterSec = classified.retryAfterSec
			parsed.Error = classified.message
		} else if code != 0 && parsed.Error == "" {
			parsed.FailureKind = FailureKindParse
			parsed.Error = msgUsageExitError(code)
		} else if parsed.FailureKind == "" {
			parsed.FailureKind = FailureKindParse
		}
	}
	return parsed
}
