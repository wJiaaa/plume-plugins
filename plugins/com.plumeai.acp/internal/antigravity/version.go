// version.go 实现本机 agy 二进制解析与隔离 `agy --version` 版本门禁检查（>= 1.5.22，10s 超时）。
package antigravity

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	defaultVersionTimeout = 10 * time.Second
	maxVersionOutputBytes = 64 * 1024
)

var (
	semverExtractRe = regexp.MustCompile(`(?:^|[^0-9A-Za-z._-])v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)`)
	semverExactRe   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
)

// VersionCheckOptions 配置 agy 版本探测参数（支持注入 Resolve/Spawn 便于离线单测）。
type VersionCheckOptions struct {
	OverridePath string
	MinVersion   string
	Timeout      time.Duration
	Resolve      func(context.Context, enginekit.ResolveBinarySpec) (enginekit.ResolveResult, error)
	Spawn        func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error)
}

// VersionCheckResult 描述 CLI 可执行文件解析与版本门禁检查结果。
type VersionCheckResult struct {
	Found       bool   `json:"found"`
	Path        string `json:"path,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	SSHEnvVar   string `json:"sshEnvVar,omitempty"`
	Platform    string `json:"platform,omitempty"`
	Version     string `json:"version,omitempty"`
	Supported   bool   `json:"supported"`
	Error       string `json:"error,omitempty"`
}

// CheckVersion 解析 agy 并直跑 `agy --version` 校验最低版本要求。
func CheckVersion(ctx context.Context, opts VersionCheckOptions) (VersionCheckResult, error) {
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
		return VersionCheckResult{}, err
	}
	base := VersionCheckResult{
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

	ver := ParseVersionOutput(string(outBytes))
	if ver == "" {
		ver = ParseVersionOutput(string(errBytes))
	}
	if ver == "" {
		base.Error = MsgCLIVersionUnparsed(minVer)
		return base, nil
	}
	base.Version = ver
	cmp, cmpErr := CompareSemver(ver, minVer)
	if cmpErr != nil || cmp < 0 {
		base.Error = MsgCLIVersionTooOld(ver, minVer)
		return base, nil
	}
	base.Supported = true
	return base, nil
}

// ParseVersionOutput 从 agy --version 输出中提取 SemVer 字符串。
func ParseVersionOutput(output string) string {
	if strings.TrimSpace(output) == "" {
		return ""
	}
	m := semverExtractRe.FindStringSubmatchIndex(output)
	if len(m) < 4 {
		return ""
	}
	end := m[3]
	if end < len(output) {
		next := output[end]
		if (next >= '0' && next <= '9') || (next >= 'A' && next <= 'Z') || (next >= 'a' && next <= 'z') || next == '.' {
			return ""
		}
	}
	return output[m[2]:m[3]]
}

type parsedSemver struct {
	major, minor, patch int
	pre                 []string
}

func parseSemverParts(v string) (parsedSemver, bool) {
	m := semverExactRe.FindStringSubmatch(strings.TrimSpace(v))
	if len(m) < 4 {
		return parsedSemver{}, false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	var pre []string
	if len(m) > 4 && m[4] != "" {
		pre = strings.Split(m[4], ".")
	}
	return parsedSemver{major: maj, minor: min, patch: pat, pre: pre}, true
}

// CompareSemver 按 SemVer 2.0.0 语义比较版本号，返回 -1、0 或 1。
func CompareSemver(a, b string) (int, error) {
	pa, okA := parseSemverParts(a)
	pb, okB := parseSemverParts(b)
	if !okA || !okB {
		return 0, fmt.Errorf("invalid semver comparison: %q vs %q", a, b)
	}
	if pa.major != pb.major {
		return cmpInt(pa.major, pb.major), nil
	}
	if pa.minor != pb.minor {
		return cmpInt(pa.minor, pb.minor), nil
	}
	if pa.patch != pb.patch {
		return cmpInt(pa.patch, pb.patch), nil
	}
	if len(pa.pre) == 0 && len(pb.pre) == 0 {
		return 0, nil
	}
	if len(pa.pre) == 0 {
		return 1, nil
	}
	if len(pb.pre) == 0 {
		return -1, nil
	}
	for i := 0; i < len(pa.pre) || i < len(pb.pre); i++ {
		if i >= len(pa.pre) {
			return -1, nil
		}
		if i >= len(pb.pre) {
			return 1, nil
		}
		sa, sb := pa.pre[i], pb.pre[i]
		if sa == sb {
			continue
		}
		na, errA := strconv.Atoi(sa)
		nb, errB := strconv.Atoi(sb)
		if errA == nil && errB == nil {
			if na != nb {
				return cmpInt(na, nb), nil
			}
			continue
		}
		if (errA == nil) != (errB == nil) {
			if errA == nil {
				return -1, nil
			}
			return 1, nil
		}
		if sa < sb {
			return -1, nil
		}
		return 1, nil
	}
	return 0, nil
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	return 1
}
