// policy_paths.go 实现路径安全边界校验：
// 敏感凭证黑名单、额外禁止根目录匹配、工作区范围约束与软链逃逸检测。
package acp

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	safeEnvFilenames = map[string]bool{
		".env.example":  true,
		".env.sample":   true,
		".env.template": true,
		".env.dist":     true,
	}
	sensitiveSegmentExact = map[string]bool{
		".ssh":                    true,
		".aws":                    true,
		".gnupg":                  true,
		".kube":                   true,
		".git-credentials":        true,
		".netrc":                  true,
		".npmrc":                  true,
		".pypirc":                 true,
		".plume-mygo":             true,
		"antigravity-oauth-token": true,
	}
	sensitiveFileSuffixes = []string{".pem", ".key", ".p12", ".pfx"}
)

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isWindowsDrivePath(p string) bool {
	if len(p) < 3 {
		return false
	}
	return isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isUNCPath(p string) bool {
	return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//")
}

// hasURLScheme 识别形如 file:///etc/passwd、http://... 等 URL 协议前缀（排除合法 Windows 盘符 C:\ 或 C:/）。
func hasURLScheme(p string) bool {
	colon := strings.IndexByte(p, ':')
	if colon <= 0 {
		return false
	}
	if colon == 1 && isWindowsDrivePath(p) {
		return false
	}
	if !isASCIIAlpha(p[0]) {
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

// stripFileURLPath 将 file:// URI 还原为本地文件系统路径，避免绕过敏感路径与 extraBlockedRoots 检查。
func stripFileURLPath(raw string) (string, bool) {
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

func expandHomePrefix(raw string) string {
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

func normalizeSlashPath(raw string) string {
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

func hasSensitiveSegments(normSlash string) bool {
	rawSegs := strings.Split(normSlash, "/")
	lowerSegs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if seg != "" && seg != "." {
			lowerSegs = append(lowerSegs, strings.ToLower(seg))
		}
	}
	for i, seg := range lowerSegs {
		if sensitiveSegmentExact[seg] {
			return true
		}
		if strings.HasPrefix(seg, ".env") && !safeEnvFilenames[seg] {
			return true
		}
		for _, suffix := range sensitiveFileSuffixes {
			if strings.HasSuffix(seg, suffix) && len(seg) > len(suffix) {
				return true
			}
		}
		if strings.Contains(seg, "antigravity-oauth-token") {
			return true
		}
		if seg == ".gemini" && i+1 < len(lowerSegs) && lowerSegs[i+1] == "antigravity-cli" {
			return true
		}
	}
	return false
}

func normalizeRootForPrefix(raw string) string {
	expanded := expandHomePrefix(strings.TrimSpace(raw))
	slash := normalizeSlashPath(expanded)
	folded := path.Clean(slash)
	if len(folded) > 1 {
		folded = strings.TrimRight(folded, "/")
	}
	return strings.ToLower(folded)
}

func tryRealpath(p string) string {
	if p == "" {
		return ""
	}
	realPath, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	return realPath
}

// IsSensitivePath 检查目标路径是否命中敏感凭证黑名单或额外禁止根目录。
func IsSensitivePath(targetPath string, extraBlockedRoots []string) bool {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return false
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return true
	}
	if filePath, ok := stripFileURLPath(trimmed); ok {
		if IsSensitivePath(filePath, extraBlockedRoots) {
			return true
		}
	}
	rawSlash := normalizeSlashPath(trimmed)
	foldedSlash := normalizeSlashPath(path.Clean(rawSlash))
	if hasSensitiveSegments(rawSlash) || hasSensitiveSegments(foldedSlash) {
		return true
	}
	expanded := expandHomePrefix(trimmed)
	if expanded != trimmed {
		expSlash := normalizeSlashPath(expanded)
		expFolded := normalizeSlashPath(path.Clean(expSlash))
		if hasSensitiveSegments(expSlash) || hasSensitiveSegments(expFolded) {
			return true
		}
	}
	if len(extraBlockedRoots) > 0 {
		targetCandidates := []string{normalizeRootForPrefix(trimmed)}
		if realTarget := tryRealpath(expanded); realTarget != "" {
			targetCandidates = append(targetCandidates, normalizeRootForPrefix(realTarget))
		}
		for _, root := range extraBlockedRoots {
			rt := strings.TrimSpace(root)
			if rt == "" {
				continue
			}
			rootCandidates := []string{normalizeRootForPrefix(rt)}
			if realRoot := tryRealpath(expandHomePrefix(rt)); realRoot != "" {
				rootCandidates = append(rootCandidates, normalizeRootForPrefix(realRoot))
			}
			for _, tc := range targetCandidates {
				for _, rc := range rootCandidates {
					if rc != "" && (tc == rc || strings.HasPrefix(tc, rc+"/")) {
						return true
					}
				}
			}
		}
	}
	return false
}

// IsPathWithinWorkspace 校验目标路径是否严格位于工作区内：
// 拒绝 URL scheme、POSIX 相对反斜杠、~ 路径、.. 穿越、软链逃逸及悬空软链（fail-closed）。
func IsPathWithinWorkspace(targetPath, workspaceCWD string) bool {
	trimmedTarget := strings.TrimSpace(targetPath)
	trimmedWS := strings.TrimSpace(workspaceCWD)
	if trimmedTarget == "" || trimmedWS == "" {
		return false
	}
	if strings.ContainsRune(trimmedTarget, '\x00') || strings.ContainsRune(trimmedWS, '\x00') {
		return false
	}
	if hasURLScheme(trimmedTarget) {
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
	// 先校验工作区自身是否为悬空软链；若存在则获取真实路径作为基准。
	baseWS := normWS
	wsExists := false
	if realWS, rerr := filepath.EvalSymlinks(normWS); rerr == nil {
		baseWS = realWS
		wsExists = true
	} else if _, lerr := os.Lstat(normWS); lerr == nil {
		// 工作区路径 Lstat 成功但 EvalSymlinks 失败（例如悬空软链或不可达），按 fail-closed 拒绝。
		return false
	}

	// 逐段展开符号链接，严禁在展开前通过 filepath.Clean 折叠 link/.. 导致软链逃逸。
	resolved, ok := resolvePathPreservingSymlinkOrder(trimmedTarget, baseWS, wsExists)
	if !ok {
		return false
	}
	return relWithin(baseWS, resolved)
}

func resolvePathPreservingSymlinkOrder(target, baseWS string, wsExists bool) (string, bool) {
	var cur string
	var rest string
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
				// 悬空软链或循环软链按 fail-closed 拒绝，防止经未创建目标写入工作区外。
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
