// version.go 实现本机 agy 二进制解析与隔离 `agy --version` 版本门禁检查（>= 1.5.22，10s 超时）。
package antigravity

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	defaultVersionTimeout = 10 * time.Second
	maxVersionOutputBytes = 64 * 1024
)

// VersionCheckOptions 配置 agy 版本探测参数。
type VersionCheckOptions struct {
	OverridePath string
	MinVersion   string
	Timeout      time.Duration
	Resolve      acpruntime.ResolveFunc
	Spawn        acpruntime.SpawnFunc
}

// CheckVersion 解析 agy 并直跑 `agy --version` 校验最低版本要求。
func CheckVersion(ctx context.Context, opts VersionCheckOptions) (acpruntime.VersionCheckResult, error) {
	minVer := opts.MinVersion
	if minVer == "" {
		minVer = MinVersion
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultVersionTimeout
	}
	resolveFn := opts.Resolve
	if resolveFn == nil {
		resolveFn = enginekit.ResolveBinary
	}
	spawnFn := opts.Spawn
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}

	resolved, err := resolveFn(ctx, enginekit.ResolveBinarySpec{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
		SearchHints:  BinarySearchHints(),
	})
	if err != nil {
		return acpruntime.VersionCheckResult{}, err
	}
	base := acpruntime.VersionCheckResult{
		Found:       resolved.Found,
		Path:        resolved.Path,
		Fingerprint: resolved.Fingerprint,
		SSHEnvVar:   resolved.SSHEnvVar,
		Platform:    resolved.Platform,
	}
	if !resolved.Found {
		base.Error = MsgCLINotFound(minVer)
		return base, nil
	}

	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	proc, err := spawnFn(tctx, enginekit.ProcessSpec{
		Binary:       BinaryName,
		OverridePath: strings.TrimSpace(opts.OverridePath),
		SearchHints:  BinarySearchHints(),
		Args:         []string{"--version"},
		Env:          map[string]string{"AGY_CLI_DISABLE_AUTO_UPDATE": "true"},
		StripEnv:     append([]string(nil), StripEnvPatterns...),
	})
	if err != nil {
		base.Error = MsgCLIVersionSpawnFailed(err)
		return base, nil
	}
	defer func() {
		_ = proc.Terminate(2 * time.Second)
	}()

	var (
		outBytes []byte
		errBytes []byte
		readWG   sync.WaitGroup
	)
	if stdout := proc.Stdout(); stdout != nil {
		readWG.Add(1)
		go func() {
			defer readWG.Done()
			outBytes, _ = io.ReadAll(io.LimitReader(stdout, maxVersionOutputBytes))
		}()
	}
	if stderr := proc.Stderr(); stderr != nil {
		readWG.Add(1)
		go func() {
			defer readWG.Done()
			errBytes, _ = io.ReadAll(io.LimitReader(stderr, maxVersionOutputBytes))
		}()
	}

	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		readWG.Wait()
		_ = proc.Wait()
	}()

	select {
	case <-waitDone:
	case <-tctx.Done():
		_ = proc.Terminate(2 * time.Second)
		if ctx.Err() != nil {
			base.Error = MsgCLIVersionCanceled()
		} else {
			base.Error = MsgCLIVersionTimeout()
		}
		return base, nil
	}

	ver := acpruntime.ParseVersionOutput(string(outBytes))
	if ver == "" {
		ver = acpruntime.ParseVersionOutput(string(errBytes))
	}
	if ver == "" {
		base.Error = MsgCLIVersionUnparsed(minVer)
		return base, nil
	}
	base.Version = ver
	cmp, cmpErr := acpruntime.CompareSemver(ver, minVer)
	if cmpErr != nil || cmp < 0 {
		base.Error = MsgCLIVersionTooOld(ver, minVer)
		return base, nil
	}
	base.Supported = true
	return base, nil
}
