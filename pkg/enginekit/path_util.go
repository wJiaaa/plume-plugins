// path_util.go 提供与权限策略解耦的通用路径规范化工具（支持 file:// URI、Windows 盘符、UNC 与软链解析）。
package enginekit

import (
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// CanonicalizeWorkspacePath 规范化工作区根路径：
// 拒绝空值、NUL 字节与非 file:// URL scheme；解包 file:// URI；
// 在跨平台场景保留 Windows 盘符与 UNC 路径语义，并对本机存在路径（或最近已存在祖先目录）解析软链。
func CanonicalizeWorkspacePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsRune(trimmed, '\x00') {
		return ""
	}
	if stripped, ok := stripFileURL(trimmed); ok {
		trimmed = stripped
	}
	if trimmed == "" || strings.ContainsRune(trimmed, '\x00') || hasNonDriveURLScheme(trimmed) {
		return ""
	}

	if runtime.GOOS != "windows" {
		if isWindowsDrivePath(trimmed) {
			return cleanWindowsDrivePath(trimmed)
		}
		if isUNCPath(trimmed) {
			return cleanWindowsUNCPath(trimmed)
		}
	}

	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return filepath.Clean(trimmed)
	}
	if realPath := evalSymlinksWithAncestor(abs); realPath != "" {
		return realPath
	}
	return abs
}

func stripFileURL(raw string) (string, bool) {
	if len(raw) < len("file://") || !strings.EqualFold(raw[:len("file://")], "file://") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err == nil && strings.EqualFold(u.Scheme, "file") {
		host := strings.TrimSpace(u.Host)
		p := u.Path
		if host != "" && !strings.EqualFold(host, "localhost") {
			// 兼容 file://server/share/dir 形式的 UNC 文件 URI。
			if p == "" {
				return `\\` + host, true
			}
			return `\\` + host + strings.ReplaceAll(p, "/", `\`), true
		}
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
	if len(rest) >= 3 && rest[0] == '/' && isWindowsDrivePath(rest[1:]) {
		rest = rest[1:]
	}
	if rest == "" {
		return "", false
	}
	return rest, true
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isWindowsDrivePath(p string) bool {
	return len(p) >= 3 && isASCIIAlpha(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isUNCPath(p string) bool {
	return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//")
}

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

func cleanWindowsDrivePath(raw string) string {
	drive := strings.ToUpper(raw[:1])
	rest := strings.ReplaceAll(raw[2:], `\`, "/")
	cleaned := path.Clean(rest)
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	if cleaned == "/" {
		return drive + `:\`
	}
	return drive + ":" + strings.ReplaceAll(cleaned, "/", `\`)
}

func cleanWindowsUNCPath(raw string) string {
	slash := strings.ReplaceAll(raw, `\`, "/")
	trimmed := strings.TrimLeft(slash, "/")
	if trimmed == "" {
		return ""
	}
	parts := strings.SplitN(trimmed, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return `\\` + strings.ReplaceAll(trimmed, "/", `\`)
	}
	prefix := `\\` + parts[0] + `\` + parts[1]
	if len(parts) == 2 || parts[2] == "" {
		return prefix
	}
	cleanedTail := path.Clean("/" + parts[2])
	if cleanedTail == "/" {
		return prefix
	}
	return prefix + strings.ReplaceAll(cleanedTail, "/", `\`)
}

func lexicalWithinOrEqual(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func lexicalWithinStrict(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func evalSymlinksWithAncestor(absPath string) string {
	if absPath == "" {
		return ""
	}
	if realPath, err := filepath.EvalSymlinks(absPath); err == nil {
		return realPath
	}
	// 目标目录可能尚未创建时，向上回溯到最近已存在祖先目录解析软链，保持与真实目录一致的规范前缀。
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if realParent, err := filepath.EvalSymlinks(cur); err == nil {
			res := realParent
			for i := len(tail) - 1; i >= 0; i-- {
				res = filepath.Join(res, tail[i])
			}
			return res
		}
	}
}
