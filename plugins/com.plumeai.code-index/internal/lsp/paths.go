// paths.go 提供零外部依赖的工作区路径规范化、边界判定、软链逃逸检测、密钥路径拦截与文本脱敏辅助。
package lsp

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var secretTokenPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]{12,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{16,}\b`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9\-]{12,}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{30,}\b`),
}

func redactText(s string) string {
	out := s
	for _, re := range secretTokenPatterns {
		out = re.ReplaceAllString(out, "[REDACTED]")
	}
	return out
}

func expandAndAbs(cwd, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if trimmed == "~" {
				trimmed = home
			} else {
				trimmed = filepath.Join(home, trimmed[2:])
			}
		}
	}
	native := filepath.FromSlash(trimmed)
	if !filepath.IsAbs(native) && strings.TrimSpace(cwd) != "" {
		native = filepath.Join(cwd, native)
	}
	if abs, err := filepath.Abs(native); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(native)
}

func canonicalPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		abs = filepath.Clean(trimmed)
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(realPath)
	}
	parent := filepath.Dir(abs)
	if parent != abs {
		if realParent, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Clean(filepath.Join(realParent, filepath.Base(abs)))
		}
	}
	return filepath.Clean(abs)
}

func sameFilePath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func withinOrIs(root, target string) bool {
	r := canonicalPath(root)
	t := canonicalPath(target)
	if r == "" || t == "" {
		return false
	}
	if sameFilePath(r, t) {
		return true
	}
	rel, err := filepath.Rel(r, t)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func displayPath(root, target string) string {
	r := canonicalPath(root)
	t := canonicalPath(target)
	if r != "" && t != "" && withinOrIs(r, t) {
		if rel, err := filepath.Rel(r, t); err == nil && rel != "" && rel != "." && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	if strings.TrimSpace(target) != "" {
		return filepath.ToSlash(filepath.Clean(target))
	}
	return ""
}

func checkSymlinkEscape(root, rawTarget string) (string, bool) {
	canonRoot := canonicalPath(root)
	if canonRoot == "" {
		return "", false
	}
	abs := expandAndAbs(canonRoot, rawTarget)
	realTarget := canonicalPath(abs)
	if !withinOrIs(canonRoot, realTarget) {
		return realTarget, true
	}
	return realTarget, false
}

func isSecretPath(absPath string) bool {
	clean := filepath.ToSlash(filepath.Clean(strings.TrimSpace(absPath)))
	if clean == "" {
		return false
	}
	low := strings.ToLower(clean)
	base := strings.ToLower(filepath.Base(clean))

	if strings.Contains(low, "/.ssh/") || strings.HasSuffix(low, "/.ssh") ||
		strings.Contains(low, "/.aws/") || strings.Contains(low, "/.gnupg/") {
		return true
	}
	if base == ".env" || (strings.HasPrefix(base, ".env.") &&
		!strings.HasSuffix(base, ".example") &&
		!strings.HasSuffix(base, ".sample") &&
		!strings.HasSuffix(base, ".template")) {
		return true
	}
	switch base {
	case ".npmrc", ".pypirc", ".netrc", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		"credentials.json", "secrets.json", "vault.json":
		return true
	}
	switch strings.ToLower(filepath.Ext(base)) {
	case ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore":
		return true
	}
	return false
}
