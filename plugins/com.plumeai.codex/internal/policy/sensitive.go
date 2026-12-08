// sensitive.go 复用 enginekit 路径归一化与敏感目录检测，用于审批卡片高风险警示与敏感路径拦截。
package policy

import (
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

// SensitivityResult 直接复用 enginekit.SensitivityResult 描述敏感目标检测结论与命中原因。
type SensitivityResult = enginekit.SensitivityResult

// IsSensitiveTarget 检测命令文本、目标路径集合或工作目录是否涉及常见凭证、私钥或本地隐私目录。
func IsSensitiveTarget(command string, paths []string, cwd string) SensitivityResult {
	return IsSensitiveTargetWithProtected(command, paths, cwd, nil)
}

// IsSensitiveTargetWithProtected 在默认凭证/私钥黑名单基础上叠加宿主下发的 ProtectedDirs 进行敏感目标检测。
func IsSensitiveTargetWithProtected(command string, paths []string, cwd string, protectedDirs []string) SensitivityResult {
	roots := enginekit.MergeBlockedRoots(protectedDirs)
	res := enginekit.CheckSensitiveCommand(command, paths, cwd, roots)
	if len(paths) == 0 {
		return res
	}
	audit := enginekit.CheckApprovalPaths(cwd, paths, roots)
	if !audit.HasSensitive && len(audit.InvalidPaths) == 0 {
		return res
	}
	seen := make(map[string]bool, len(res.Reasons)+len(audit.Reasons))
	out := make([]string, 0, len(res.Reasons)+len(audit.Reasons))
	for _, r := range res.Reasons {
		if r != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for _, r := range audit.Reasons {
		if r != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return SensitivityResult{
		Sensitive: len(out) > 0,
		Reasons:   out,
	}
}
