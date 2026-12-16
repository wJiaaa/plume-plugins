// version.go 实现通用 CLI 版本输出解析、SemVer 2.0.0 比较及单 CLI 版本门禁检查结果定义。
package acpruntime

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	semverExtractRe = regexp.MustCompile(`(?:^|[^0-9A-Za-z._-])v?(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?)`)
	semverExactRe   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)
)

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

// ParseVersionOutput 从 CLI `--version` 输出中提取首个合法 SemVer 字符串。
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
