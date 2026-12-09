// engine_sandbox.go 计算 Antigravity 回合的沙箱策略、写白名单与进程池隔离键（纯字符串提示，零本地磁盘访问）。
package app

import (
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
)

var resolveAgyAppDataAllowDirs = func() string { return antigravity.AgyAppDataAllowWriteDir }

// computeTurnSandboxForMode 在遵循 computeTurnSandbox 隔离规则的前提下，于非只读 full 权限且未显式锁定 read-only 沙箱时切至 none 并独立分池。
func computeTurnSandboxForMode(settings NormalizedSettings, canonicalCWD string, blockedRoots []string, readOnly bool, effectivePermMode string) (string, []string, string) {
	if !readOnly && strings.EqualFold(strings.TrimSpace(effectivePermMode), "full") && settings.SandboxMode != "read-only" {
		fullSettings := settings
		fullSettings.SandboxMode = "none"
		return computeTurnSandbox(fullSettings, canonicalCWD, blockedRoots, false)
	}
	return computeTurnSandbox(settings, canonicalCWD, blockedRoots, readOnly)
}

// computeTurnSandbox 按统一规则计算回合沙箱、写白名单与进程池隔离键：
// 默认 workspace-write 始终放行 ~/.gemini/antigravity-cli（由宿主安全展开）供 agy 落盘会话，
// 既不放开桌面版 ~/.gemini/antigravity 也不依赖沙箱内失真的 $HOME；
// ReadOnly/Plan 回合仅放行该会话目录而不放行项目目录并独立分池。
func computeTurnSandbox(settings NormalizedSettings, canonicalCWD string, blockedRoots []string, readOnly bool) (string, []string, string) {
	profileKey := BuildProfileKey(settings, canonicalCWD, readOnly)
	switch settings.SandboxMode {
	case "none":
		return "none", nil, profileKey
	case "read-only":
		return "read-only", nil, profileKey
	default:
		var dirs []string
		if !readOnly {
			dirs = append(dirs, ComputeSafeAllowWriteDirs(canonicalCWD, blockedRoots)...)
		}
		if agyDir := strings.TrimSpace(resolveAgyAppDataAllowDirs()); agyDir != "" && !isUserBlockedAgyDir(agyDir, settings.ExtraBlockedRoots) {
			if !containsExact(dirs, agyDir) {
				dirs = append(dirs, agyDir)
			}
		}
		return "workspace-write", dirs, profileKey
	}
}

func isUserBlockedAgyDir(agyDir string, userBlocked []string) bool {
	if len(userBlocked) == 0 {
		return false
	}
	norm := func(raw string) string {
		s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
		s = strings.TrimRight(s, "/")
		return strings.ToLower(s)
	}
	target := norm(agyDir)
	targetSuffix := strings.TrimPrefix(target, "~")
	for _, root := range userBlocked {
		rc := norm(root)
		if rc == "" {
			continue
		}
		if target == rc || strings.HasPrefix(target, rc+"/") {
			return true
		}
		if targetSuffix != "" && (strings.HasSuffix(rc, targetSuffix) || strings.HasSuffix(rc, "/.gemini")) {
			return true
		}
	}
	return false
}
