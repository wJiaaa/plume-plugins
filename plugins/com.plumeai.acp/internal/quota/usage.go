// Package quota 实现零自动轮询的 Antigravity 手动 `/usage` 配额查询、结构化解析与异常熔断保护。
//
// usage.go 负责隔离只读拉起 `agy usage --json`（>= 1.5.22）或回退 `agy -p /usage --output-format json`、64 KiB stdout 封顶、零 stderr 透传与熔断持久化。
package quota

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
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
	Error         string         `json:"error,omitempty"`
}

// QueryUsageOptions 配置手动配额查询。
type QueryUsageOptions struct {
	Bridge       acp.StdioBridge
	Store        antigravity.StoreBridge
	OverridePath string
	CLIVersion   string
	Fingerprint  string
	ResetCircuit bool
	Timeout      time.Duration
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
		return true, "检测到上游 /usage 触发了非零模型回合，已自动熔断保护。"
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
			reason = "检测到上游 /usage 触发了非零模型回合，已自动熔断保护。"
		}
		return true, reason
	}
	return false, ""
}

func usageQueryArgs(cliVersion string) ([]string, bool) {
	if antigravity.SupportsUsageSubcommand(cliVersion) {
		return []string{"usage", "--json"}, true
	}
	// 严禁附加 --disable-slash-commands，否则 /usage 会作为普通对话提交给 LLM。
	return []string{"-p", "/usage", "--output-format", "json"}, false
}

// QueryUsageManual 仅由用户显式动作触发，按 CLI 版本分流执行 `agy usage --json`（>= 1.5.22）或回退 `agy -p /usage --output-format json`。
func QueryUsageManual(ctx context.Context, opts QueryUsageOptions) UsageResult {
	if opts.Bridge == nil {
		return UsageResult{Error: "受控进程能力未就绪，无法查询配额。"}
	}
	if opts.ResetCircuit {
		ResetUsageCircuitState(ctx, opts.Store)
	} else if broken, reason := LoadUsageCircuitStateFor(ctx, opts.Store, strings.TrimSpace(opts.CLIVersion), strings.TrimSpace(opts.Fingerprint)); broken {
		return UsageResult{CircuitBroken: true, CircuitReason: reason, Error: reason}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultUsageTimeout
	}
	deadline := time.Now().Add(timeout)

	args, usedSubcmd := usageQueryArgs(opts.CLIVersion)
	res, fallbackLegacy := runUsageQueryOnce(ctx, opts, args, time.Until(deadline))
	if fallbackLegacy && usedSubcmd && ctx.Err() == nil {
		rem := time.Until(deadline)
		if rem <= 0 {
			return UsageResult{Error: "配额查询超时（20 秒），请稍后重试。"}
		}
		res, _ = runUsageQueryOnce(ctx, opts, []string{"-p", "/usage", "--output-format", "json"}, rem)
	}
	return res
}

func runUsageQueryOnce(ctx context.Context, opts QueryUsageOptions, args []string, timeout time.Duration) (UsageResult, bool) {
	if timeout <= 0 {
		return UsageResult{Error: "配额查询超时（20 秒），请稍后重试。"}, false
	}
	spawned, err := opts.Bridge.Spawn(ctx, pluginsdk.ProcessSpawnRequest{
		Binary:       antigravity.BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
		Args:         args,
		CWDMode:      "isolated-empty",
		SandboxMode:  "read-only",
		Env:          map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"},
		StripEnv:     append([]string(nil), antigravity.StripEnvPatterns...),
	})
	if err != nil {
		return UsageResult{Error: "启动 agy 配额查询进程失败，请确认 CLI 已安装且登录状态正常。"}, false
	}

	var (
		mu       sync.Mutex
		outBuf   bytes.Buffer
		errBuf   bytes.Buffer
		overflow bool
		exited   bool
		exitCode int
		doneOnce sync.Once
		doneCh   = make(chan struct{})
	)
	finish := func() { doneOnce.Do(func() { close(doneCh) }) }

	unsub := opts.Bridge.OnEvent(spawned.ProcID, func(ev pluginapi.ProcessStdioEvent) {
		mu.Lock()
		switch ev.Kind {
		case "stdout":
			chunk := decodeEventBytes(ev)
			if outBuf.Len()+len(chunk) > MaxUsageStdoutBytes {
				overflow = true
				mu.Unlock()
				finish()
				return
			}
			outBuf.Write(chunk)
		case "stderr":
			// 仅在内存有限缓冲内检测固定特征短语（绝不透传或拼入返回错误文本）。
			const maxInternalStderrScan = 4096
			if errBuf.Len() < maxInternalStderrScan {
				chunk := decodeEventBytes(ev)
				remain := maxInternalStderrScan - errBuf.Len()
				if len(chunk) > remain {
					chunk = chunk[:remain]
				}
				errBuf.Write(chunk)
			}
		case "exit":
			exited = true
			exitCode = ev.ExitCode
			mu.Unlock()
			finish()
			return
		case "error":
			exited = true
			exitCode = -1
			mu.Unlock()
			finish()
			return
		}
		mu.Unlock()
	})
	defer func() {
		unsub()
		mu.Lock()
		done := exited
		mu.Unlock()
		if !done {
			kctx, kcancel := context.WithTimeout(context.Background(), 3*time.Second)
			// 超时或超限后强杀查询进程，进程已退出时忽略错误。
			_, _ = opts.Bridge.Kill(kctx, spawned.ProcID, true)
			kcancel()
		}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	var timedOut, aborted bool
	select {
	case <-doneCh:
	case <-timer.C:
		timedOut = true
	case <-ctx.Done():
		aborted = true
	}

	mu.Lock()
	rawOut := outBuf.String()
	stderrLower := strings.ToLower(errBuf.String())
	isOverflow := overflow
	code := exitCode
	mu.Unlock()

	if aborted {
		return UsageResult{Error: "配额查询已取消。"}, false
	}
	if timedOut {
		return UsageResult{Error: "配额查询超时（20 秒），请稍后重试。"}, false
	}
	if isOverflow {
		return UsageResult{Error: "配额查询输出超过 64 KiB 上限，已安全终止。"}, false
	}

	if code != 0 && isUnsupportedUsageSubcommandStderr(stderrLower) {
		return UsageResult{Error: "当前 agy CLI 版本暂不支持 usage 子命令。"}, true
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
		return parsed, false
	}
	if !parsed.OK && code != 0 {
		if strings.Contains(stderrLower, "please sign in") {
			parsed.Error = "配额查询未认证，请先执行 agy acp --login 登录后重试。"
		} else if parsed.Error == "" {
			parsed.Error = fmt.Sprintf("配额查询退出异常（code=%d），请确认已完成 agy 登录。", code)
		}
	}
	return parsed, false
}

func isUnsupportedUsageSubcommandStderr(stderrLower string) bool {
	for _, pat := range []string{
		"unexpected argument",
		"unknown command",
		"unknown subcommand",
		"unrecognized subcommand",
		"no such subcommand",
		"invalid subcommand",
	} {
		if strings.Contains(stderrLower, pat) {
			return true
		}
	}
	return false
}

func decodeEventBytes(ev pluginapi.ProcessStdioEvent) []byte {
	if ev.DataBase64 != "" {
		if b, err := base64.StdEncoding.DecodeString(ev.DataBase64); err == nil {
			return b
		}
	}
	if ev.Text != "" {
		return []byte(ev.Text)
	}
	return nil
}
