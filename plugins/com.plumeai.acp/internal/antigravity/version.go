// version.go 实现本机 agy 二进制探测与只读隔离 `agy --version` 版本门禁检查（>= 1.5.5，10s 超时）。
package antigravity

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	defaultVersionTimeout = 10 * time.Second
	maxVersionOutputBytes = 64 * 1024
	RecommendedMinVersion = "1.5.15"
)

// VersionCheckOptions 配置 agy 版本探测参数。
type VersionCheckOptions struct {
	Bridge       acp.StdioBridge
	OverridePath string
	MinVersion   string
	Timeout      time.Duration
}

// VersionCheckResult 描述 agy CLI 解析与版本门禁检查结果。
type VersionCheckResult struct {
	Found         bool     `json:"found"`
	Path          string   `json:"path,omitempty"`
	Fingerprint   string   `json:"fingerprint,omitempty"`
	SSHEnvVar     string   `json:"sshEnvVar,omitempty"`
	Platform      string   `json:"platform,omitempty"`
	ProtectedDirs []string `json:"protectedDirs,omitempty"`
	Version       string   `json:"version,omitempty"`
	Supported     bool     `json:"supported"`
	Outdated      bool     `json:"outdated,omitempty"`
	Error         string   `json:"error,omitempty"`
}

// CheckVersion 解析 agy 并启动只读隔离 `agy --version` 校验最低版本要求。
func CheckVersion(ctx context.Context, opts VersionCheckOptions) (VersionCheckResult, error) {
	minVer := opts.MinVersion
	if minVer == "" {
		minVer = MinVersion
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultVersionTimeout
	}
	resolved, err := opts.Bridge.Resolve(ctx, pluginsdk.ProcessResolveRequest{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
	})
	if err != nil {
		return VersionCheckResult{}, err
	}
	base := VersionCheckResult{
		Found:         resolved.Found,
		Path:          resolved.Path,
		Fingerprint:   resolved.Fingerprint,
		SSHEnvVar:     resolved.SSHEnvVar,
		Platform:      resolved.Platform,
		ProtectedDirs: sanitizeProtectedDirs(resolved.ProtectedDirs),
	}
	if !resolved.Found {
		base.Error = fmt.Sprintf("未在本机找到 agy CLI，请安装 Antigravity CLI (>= %s) 并确认已加入 PATH。", minVer)
		return base, nil
	}

	spawned, err := opts.Bridge.Spawn(ctx, pluginsdk.ProcessSpawnRequest{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
		Args:         []string{"--version"},
		CWDMode:      "isolated-empty",
		SandboxMode:  "read-only",
		Env:          map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"},
		StripEnv:     append([]string(nil), StripEnvPatterns...),
	})
	if err != nil {
		base.Error = "启动 agy --version 检测版本失败，请确认二进制权限与沙箱环境正常。"
		return base, nil
	}

	var (
		mu        sync.Mutex
		stdoutBuf bytes.Buffer
		stderrBuf bytes.Buffer
		exited    bool
		doneOnce  sync.Once
		doneCh    = make(chan struct{})
	)
	finish := func() { doneOnce.Do(func() { close(doneCh) }) }

	unsub := opts.Bridge.OnEvent(spawned.ProcID, func(ev pluginapi.ProcessStdioEvent) {
		mu.Lock()
		switch ev.Kind {
		case "stdout":
			if stdoutBuf.Len() < maxVersionOutputBytes {
				stdoutBuf.Write(decodeEventBytes(ev))
			}
		case "stderr":
			if stderrBuf.Len() < maxVersionOutputBytes {
				stderrBuf.Write(decodeEventBytes(ev))
			}
		case "exit", "error":
			exited = true
			mu.Unlock()
			finish()
			return
		}
		mu.Unlock()
	})
	defer func() {
		unsub()
		mu.Lock()
		alreadyExited := exited
		mu.Unlock()
		if !alreadyExited {
			kctx, kcancel := context.WithTimeout(context.Background(), 3*time.Second)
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
	if aborted {
		base.Error = "agy 版本检测已取消。"
		return base, nil
	}
	if timedOut {
		base.Error = "检测 agy CLI 版本超时，请检查本机 agy 运行状态。"
		return base, nil
	}

	mu.Lock()
	outText := stdoutBuf.String()
	errText := stderrBuf.String()
	mu.Unlock()

	ver := ParseVersionOutput(outText)
	if ver == "" {
		ver = ParseVersionOutput(errText)
	}
	if ver == "" {
		base.Error = fmt.Sprintf("无法解析 agy CLI 版本号，请确认已安装 Antigravity CLI (>= %s)。", minVer)
		return base, nil
	}
	base.Version = ver
	cmp, cmpErr := CompareSemver(ver, minVer)
	if cmpErr != nil || cmp < 0 {
		base.Error = fmt.Sprintf("当前 agy CLI 版本为 %s，低于最低要求 %s，请升级后重试。", ver, minVer)
		return base, nil
	}
	base.Supported = true
	if recCmp, recErr := CompareSemver(ver, RecommendedMinVersion); recErr == nil && recCmp < 0 {
		base.Outdated = true
	}
	return base, nil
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

func sanitizeProtectedDirs(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		t := strings.TrimSpace(item)
		if t == "" || strings.ContainsRune(t, '\x00') || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
