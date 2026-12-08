// pathguard.go 实现审批路径归一化、工作区越界与软链逃逸检测以及批量审批路径审计。
package enginekit

import (
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// SensitivityResult 汇总路径或命令的敏感目标检测结论。
type SensitivityResult struct {
	Sensitive bool
	Reasons   []string
}

// PathAuditResult 汇总一组审批候选路径的归一化、工作区归属与敏感拦截评估结果。
type PathAuditResult struct {
	AllWithinWorkspace bool
	HasSensitive       bool
	NormalizedPaths    []string
	OutsidePaths       []string
	SensitivePaths     []string
	InvalidPaths       []string
	Reasons            []string
}

// normalizePath 归一化待校验路径：拒绝 NUL、解包 file:// URI、展开 ~ 前缀并统一斜杠与相对折叠。
func normalizePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("path is empty")
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", errors.New("path contains NUL byte")
	}
	if stripped, ok := stripFileURL(trimmed); ok {
		trimmed = stripped
	}
	if hasNonDriveURLScheme(trimmed) {
		return "", errors.New("path contains unsupported URL scheme")
	}
	expanded := expandHome(trimmed)
	slash := normalizeSlashes(expanded)
	cleaned := path.Clean(slash)
	if len(cleaned) > 1 {
		cleaned = strings.TrimRight(cleaned, "/")
	}
	return cleaned, nil
}

// CanonicalizeWorkspacePath 规范化工作区根路径（若目录存在则解析真实软链路径）。
func CanonicalizeWorkspacePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, '\x00') {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return trimmed
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		return realPath
	}
	return abs
}

// MergeBlockedRoots 合并、去重并清理多组额外受保护目录路径。
func MergeBlockedRoots(groups ...[]string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, g := range groups {
		for _, item := range g {
			t := strings.TrimSpace(item)
			if t == "" || strings.ContainsRune(t, '\x00') {
				continue
			}
			key := normalizeRootPrefix(t)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, t)
		}
	}
	return out
}

// IsPathWithinWorkspace 按 fail-closed 校验目标路径是否严格位于工作区内：
// 拒绝 NUL、URL scheme、~ 路径、POSIX 反斜杠、.. 路径穿越、软链逃逸与悬空软链。
func IsPathWithinWorkspace(targetPath, workspaceCWD string) bool {
	trimmedTarget := strings.TrimSpace(targetPath)
	trimmedWS := strings.TrimSpace(workspaceCWD)
	if trimmedTarget == "" || trimmedWS == "" {
		return false
	}
	if strings.ContainsRune(trimmedTarget, '\x00') || strings.ContainsRune(trimmedWS, '\x00') {
		return false
	}
	if hasNonDriveURLScheme(trimmedTarget) {
		return false
	}
	wsIsWin := isWindowsDrivePath(trimmedWS) || isUNCPath(trimmedWS)
	if !filepath.IsAbs(trimmedWS) && !wsIsWin {
		return false
	}
	if trimmedTarget == "~" || strings.HasPrefix(trimmedTarget, "~/") || strings.HasPrefix(trimmedTarget, `~\`) {
		return false
	}
	if !wsIsWin && strings.ContainsRune(trimmedTarget, '\\') {
		return false
	}
	if !filepath.IsAbs(trimmedTarget) && (isWindowsDrivePath(trimmedTarget) || isUNCPath(trimmedTarget)) {
		return false
	}

	normWS, err := filepath.Abs(trimmedWS)
	if err != nil {
		return false
	}
	baseWS := normWS
	wsExists := false
	if realWS, rerr := filepath.EvalSymlinks(normWS); rerr == nil {
		baseWS = realWS
		wsExists = true
	} else if _, lerr := os.Lstat(normWS); lerr == nil {
		// 工作区自身存在但无法解析软链（悬空/循环），按 fail-closed 拒绝。
		return false
	}

	resolved, ok := resolvePreservingSymlinks(trimmedTarget, baseWS, wsExists)
	if !ok {
		return false
	}
	return relWithin(baseWS, resolved)
}

// CheckApprovalPaths 批量归一化并评估审批候选路径是否均在工作区内且未触及敏感目录。
func CheckApprovalPaths(workspaceCWD string, paths []string, extraBlockedRoots []string) PathAuditResult {
	res := PathAuditResult{AllWithinWorkspace: true}
	seenReason := make(map[string]bool)
	addReason := func(r string) {
		if r != "" && !seenReason[r] {
			seenReason[r] = true
			res.Reasons = append(res.Reasons, r)
		}
	}

	normWS := ""
	if ws := strings.TrimSpace(workspaceCWD); ws != "" {
		if abs, err := filepath.Abs(ws); err == nil {
			normWS = abs
		}
	}

	for _, raw := range paths {
		norm, err := normalizePath(raw)
		if err != nil {
			res.AllWithinWorkspace = false
			res.InvalidPaths = append(res.InvalidPaths, raw)
			addReason(err.Error())
			continue
		}
		res.NormalizedPaths = append(res.NormalizedPaths, norm)

		cand := strings.TrimSpace(raw)
		if !filepath.IsAbs(cand) && !isWindowsDrivePath(cand) && !isUNCPath(cand) &&
			cand != "~" && !strings.HasPrefix(cand, "~/") && !strings.HasPrefix(cand, `~\`) && normWS != "" {
			cand = filepath.Join(normWS, cand)
		}
		sensRaw, rs1 := IsSensitivePath(raw, extraBlockedRoots)
		sensCand, rs2 := IsSensitivePath(cand, extraBlockedRoots)
		if sensRaw || sensCand {
			res.HasSensitive = true
			res.SensitivePaths = append(res.SensitivePaths, raw)
			for _, r := range rs1 {
				addReason(r)
			}
			for _, r := range rs2 {
				addReason(r)
			}
		}
		if !IsPathWithinWorkspace(raw, workspaceCWD) {
			res.AllWithinWorkspace = false
			res.OutsidePaths = append(res.OutsidePaths, raw)
		}
	}
	return res
}

func resolvePreservingSymlinks(target, baseWS string, wsExists bool) (string, bool) {
	var cur, rest string
	if filepath.IsAbs(target) {
		vol := filepath.VolumeName(target)
		cur = vol + string(filepath.Separator)
		rest = strings.TrimPrefix(target[len(vol):], string(filepath.Separator))
		rest = strings.TrimLeft(rest, `/\`)
	} else {
		cur = baseWS
		rest = target
	}
	segs := strings.FieldsFunc(rest, func(r rune) bool {
		return r == '/' || (filepath.Separator == '\\' && r == '\\')
	})
	missing := !wsExists && !filepath.IsAbs(target)
	for _, seg := range segs {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			cur = filepath.Dir(cur)
			if missing {
				if _, lerr := os.Lstat(cur); lerr == nil {
					realCur, rerr := filepath.EvalSymlinks(cur)
					if rerr != nil {
						return "", false
					}
					cur = realCur
					missing = false
				}
			}
			continue
		}
		next := filepath.Join(cur, seg)
		if missing {
			cur = next
			continue
		}
		info, lerr := os.Lstat(next)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				missing = true
				cur = next
				continue
			}
			return "", false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			realNext, rerr := filepath.EvalSymlinks(next)
			if rerr != nil {
				return "", false
			}
			cur = realNext
			continue
		}
		cur = next
	}
	return cur, true
}

func relWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func stripFileURL(raw string) (string, bool) {
	if len(raw) < len("file://") || !strings.EqualFold(raw[:len("file://")], "file://") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err == nil && strings.EqualFold(u.Scheme, "file") {
		p := u.Path
		if len(p) >= 3 && p[0] == '/' && isWindowsDrivePath(p[1:]) {
			p = p[1:]
		}
		if p != "" {
			return p, true
		}
	}
	rest := raw[len("file://"):]
	if strings.HasPrefix(strings.ToLower(rest), "localhost/") {
		rest = rest[len("localhost"):]
	}
	if unescaped, uerr := url.PathUnescape(rest); uerr == nil {
		rest = unescaped
	}
	if rest == "" {
		return "", false
	}
	return rest, true
}

func isASCIIAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func isWindowsDrivePath(p string) bool {
	return len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isUNCPath(p string) bool { return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") }

func hasNonDriveURLScheme(p string) bool {
	colon := strings.IndexByte(p, ':')
	if colon <= 0 || (colon == 1 && isWindowsDrivePath(p)) || !isASCIIAlpha(p[0]) {
		return false
	}
	for i := 1; i < colon; i++ {
		c := p[i]
		if !isASCIIAlpha(c) && (c < '0' || c > '9') && c != '+' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func expandHome(raw string) string {
	home := os.Getenv("HOME")
	if home == "" {
		home = os.Getenv("USERPROFILE")
	}
	if home == "" {
		return raw
	}
	if raw == "~" {
		return home
	}
	if strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		return home + "/" + raw[2:]
	}
	return raw
}

func normalizeSlashes(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	for strings.HasPrefix(s, "./") {
		s = s[2:]
	}
	if len(s) > 1 {
		s = strings.TrimRight(s, "/")
		if s == "" {
			return "/"
		}
	}
	return s
}

func normalizeRootPrefix(raw string) string {
	expanded := expandHome(strings.TrimSpace(raw))
	slash := normalizeSlashes(expanded)
	folded := path.Clean(slash)
	if len(folded) > 1 {
		folded = strings.TrimRight(folded, "/")
	}
	return strings.ToLower(folded)
}

func evalSymlinksSafe(p string) string {
	if p == "" {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	// 目标文件可能尚未创建，向上回溯到最近已存在的祖先目录解析软链，防止软链别名绕过敏感目录校验。
	cur := filepath.Clean(p)
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				r = filepath.Join(r, tail[i])
			}
			return r
		}
	}
}
