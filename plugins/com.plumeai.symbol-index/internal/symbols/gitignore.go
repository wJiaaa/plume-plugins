// gitignore.go 实现纯 Go 分层 `.gitignore` 与默认忽略目录匹配引擎。
package symbols

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

var defaultIgnoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	"target":       true,
	".next":        true,
	".nuxt":        true,
	".cache":       true,
	".venv":        true,
	"venv":         true,
	"__pycache__":  true,
	"out":          true,
	"coverage":     true,
	".idea":        true,
	".vscode":      true,
	".mygo":        true,
	".tox":         true,
	".gradle":      true,
	"Pods":         true,
	"DerivedData":  true,
}

type ignoreRule struct {
	baseRel  string
	negated  bool
	dirOnly  bool
	anchored bool
	re       *regexp.Regexp
}

type ignoreMatcher struct {
	rules []ignoreRule
}

func newIgnoreMatcher(root string) *ignoreMatcher {
	m := &ignoreMatcher{}
	m.loadFile(filepath.Join(root, ".git", "info", "exclude"), "")
	m.loadFile(filepath.Join(root, ".gitignore"), "")
	return m
}

func (m *ignoreMatcher) withDir(absDir, relDir string) *ignoreMatcher {
	gitIgnorePath := filepath.Join(absDir, ".gitignore")
	info, err := os.Lstat(gitIgnorePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxFileBytes {
		return m
	}
	next := &ignoreMatcher{rules: make([]ignoreRule, len(m.rules))}
	copy(next.rules, m.rules)
	next.loadFile(gitIgnorePath, relDir)
	return next
}

func (m *ignoreMatcher) loadFile(filePath, baseRel string) {
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxFileBytes {
		return
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return
	}
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(string(raw), "\uFEFF"), "\r\n", "\n"), "\n")
	for _, line := range lines {
		if r, ok := parseGitignoreLine(line, baseRel); ok {
			m.rules = append(m.rules, r)
		}
	}
}

func (m *ignoreMatcher) isIgnored(relPOSIX string, isDir bool) bool {
	if isDir && defaultIgnoredDirs[path.Base(relPOSIX)] {
		return true
	}
	ignored := false
	for _, r := range m.rules {
		if r.matches(relPOSIX, isDir) {
			ignored = !r.negated
		}
	}
	return ignored
}

func parseGitignoreLine(line, baseRel string) (ignoreRule, bool) {
	s := strings.TrimRight(line, " \t")
	if s == "" || strings.HasPrefix(s, "#") {
		return ignoreRule{}, false
	}
	negated := false
	if strings.HasPrefix(s, `\!`) || strings.HasPrefix(s, `\#`) {
		s = s[1:]
	} else if strings.HasPrefix(s, "!") {
		negated = true
		s = s[1:]
	}
	if s == "" {
		return ignoreRule{}, false
	}

	dirOnly := strings.HasSuffix(s, "/")
	if dirOnly {
		s = strings.TrimRight(s, "/")
	}
	if s == "" {
		return ignoreRule{}, false
	}

	anchored := strings.HasPrefix(s, "/") || strings.Contains(s, "/")
	s = strings.TrimPrefix(s, "/")

	re, err := compileGitignoreGlob(s)
	if err != nil {
		return ignoreRule{}, false
	}
	return ignoreRule{
		baseRel:  baseRel,
		negated:  negated,
		dirOnly:  dirOnly,
		anchored: anchored,
		re:       re,
	}, true
}

func (r ignoreRule) matches(relPOSIX string, isDir bool) bool {
	if r.dirOnly && !isDir {
		return false
	}
	local := relPOSIX
	if r.baseRel != "" {
		prefix := r.baseRel + "/"
		if !strings.HasPrefix(relPOSIX, prefix) {
			return false
		}
		local = strings.TrimPrefix(relPOSIX, prefix)
	}
	if r.anchored {
		return r.re.MatchString(local)
	}
	if r.re.MatchString(path.Base(local)) {
		return true
	}
	return r.re.MatchString(local)
}

func compileGitignoreGlob(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	n := len(pattern)
	for i := 0; i < n; i++ {
		ch := pattern[i]
		if ch == '*' {
			if i+1 < n && pattern[i+1] == '*' {
				if i+2 < n && pattern[i+2] == '/' {
					b.WriteString(`(?:.*/)?`)
					i += 2
				} else {
					b.WriteString(`.*`)
					i++
				}
				continue
			}
			b.WriteString(`[^/]*`)
			continue
		}
		if ch == '?' {
			b.WriteString(`[^/]`)
			continue
		}
		if ch == '[' {
			end := strings.IndexByte(pattern[i+1:], ']')
			if end > 0 {
				cls := pattern[i : i+1+end+1]
				if strings.HasPrefix(cls, "[!") {
					cls = "[^" + cls[2:]
				}
				b.WriteString(cls)
				i += end + 1
				continue
			}
		}
		b.WriteString(regexp.QuoteMeta(string(ch)))
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
