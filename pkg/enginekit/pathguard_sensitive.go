// pathguard_sensitive.go 实现敏感凭证目录/私钥文件规则匹配与命令行敏感目标检测。
package enginekit

import (
	"path"
	"strings"
	"unicode"
)

var (
	safeEnvFiles = map[string]bool{
		".env.example":  true,
		".env.sample":   true,
		".env.template": true,
		".env.dist":     true,
	}
	sensitiveExactSegments = map[string]string{
		".ssh":                    "SSH credentials (.ssh)",
		".aws":                    "AWS credentials (.aws)",
		".gnupg":                  "GPG keyring (.gnupg)",
		".kube":                   "Kubernetes config (.kube)",
		".git-credentials":        "Git plaintext credentials (.git-credentials)",
		".netrc":                  "Netrc credentials (.netrc)",
		".npmrc":                  "NPM auth config (.npmrc)",
		".pypirc":                 "PyPI auth config (.pypirc)",
		".plume-mygo":             "Plume runtime data (.plume-mygo)",
		"plume_data":              "Plume local data (plume_data)",
		"chatgpt_auth.json":       "ChatGPT auth token (chatgpt_auth.json)",
		"antigravity-oauth-token": "Antigravity OAuth token",
	}
	sensitiveFileSuffixes = []struct {
		suffix string
		reason string
	}{
		{suffix: ".pem", reason: "Private key/certificate (*.pem)"},
		{suffix: ".key", reason: "Private key (*.key)"},
		{suffix: ".p12", reason: "PKCS12 keystore (*.p12)"},
		{suffix: ".pfx", reason: "PFX keystore (*.pfx)"},
	}
)

// IsSensitivePath 校验目标路径是否命中敏感凭证/配置黑名单或 extraBlockedRoots（含软链真实路径检查）。
func IsSensitivePath(targetPath string, extraBlockedRoots []string) (bool, []string) {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return false, nil
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return true, []string{"Path contains NUL byte"}
	}
	seen := make(map[string]bool)
	var reasons []string
	addReason := func(r string) {
		if r != "" && !seen[r] {
			seen[r] = true
			reasons = append(reasons, r)
		}
	}

	if filePath, ok := stripFileURL(trimmed); ok {
		if okSens, rs := IsSensitivePath(filePath, extraBlockedRoots); okSens {
			for _, r := range rs {
				addReason(r)
			}
		}
	}

	rawSlash := normalizeSlashes(trimmed)
	foldedSlash := normalizeSlashes(path.Clean(rawSlash))
	collectSensitiveSegmentReasons(rawSlash, addReason)
	if foldedSlash != rawSlash {
		collectSensitiveSegmentReasons(foldedSlash, addReason)
	}

	expanded := expandHome(trimmed)
	if expanded != trimmed {
		expSlash := normalizeSlashes(expanded)
		expFolded := normalizeSlashes(path.Clean(expSlash))
		collectSensitiveSegmentReasons(expSlash, addReason)
		if expFolded != expSlash {
			collectSensitiveSegmentReasons(expFolded, addReason)
		}
	}
	if realTarget := evalSymlinksSafe(expanded); realTarget != "" {
		collectSensitiveSegmentReasons(normalizeSlashes(realTarget), addReason)
	}

	if len(extraBlockedRoots) > 0 {
		targetCandidates := []string{normalizeRootPrefix(trimmed)}
		if expanded != trimmed {
			targetCandidates = append(targetCandidates, normalizeRootPrefix(expanded))
		}
		if realTarget := evalSymlinksSafe(expanded); realTarget != "" {
			targetCandidates = append(targetCandidates, normalizeRootPrefix(realTarget))
		}
		for _, root := range extraBlockedRoots {
			rt := strings.TrimSpace(root)
			if rt == "" {
				continue
			}
			rootCandidates := []string{normalizeRootPrefix(rt)}
			if realRoot := evalSymlinksSafe(expandHome(rt)); realRoot != "" {
				rootCandidates = append(rootCandidates, normalizeRootPrefix(realRoot))
			}
			if matchesAnyRootPrefix(targetCandidates, rootCandidates) {
				addReason("Protected directory (" + rt + ")")
			}
		}
	}

	return len(reasons) > 0, reasons
}

// CheckSensitiveCommand 综合检测命令行文本、候选路径与工作目录是否触及敏感凭证或受保护目录。
func CheckSensitiveCommand(command string, paths []string, cwd string, extraBlockedRoots []string) SensitivityResult {
	seen := make(map[string]bool)
	var reasons []string
	addReason := func(r string) {
		if r != "" && !seen[r] {
			seen[r] = true
			reasons = append(reasons, r)
		}
	}

	normCWD := normalizeSlashes(cwd)
	if normCWD != "" {
		if ok, rs := IsSensitivePath(normCWD, extraBlockedRoots); ok {
			for _, r := range rs {
				addReason(r)
			}
		}
	}
	for _, raw := range paths {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if ok, rs := IsSensitivePath(raw, extraBlockedRoots); ok {
			for _, r := range rs {
				addReason(r)
			}
		}
		norm := normalizeSlashes(raw)
		if normCWD != "" && !isAbsoluteLike(norm) {
			joined := strings.TrimRight(normCWD, "/") + "/" + norm
			if ok, rs := IsSensitivePath(joined, extraBlockedRoots); ok {
				for _, r := range rs {
					addReason(r)
				}
			}
		}
	}

	if cmd := normalizeSlashes(command); cmd != "" {
		lower := strings.ToLower(cmd)
		for seg, reason := range sensitiveExactSegments {
			if matchBoundaryNeedle(lower, seg) {
				addReason(reason)
			}
		}
		for _, item := range sensitiveFileSuffixes {
			if matchBoundarySuffix(lower, item.suffix) {
				addReason(item.reason)
			}
		}
		if matchEnvCommandToken(lower) {
			addReason("Environment secret file (.env)")
		}
		if matchBoundaryNeedle(lower, ".codex/auth.json") ||
			(matchBoundaryNeedle(strings.ToLower(normCWD), ".codex") && matchBoundaryNeedle(lower, "auth.json")) {
			addReason("Codex login credentials (~/.codex/auth.json)")
		}
		if matchBoundaryNeedle(lower, ".gemini/antigravity-cli") {
			addReason("Antigravity CLI data directory (.gemini/antigravity-cli)")
		}
		for _, root := range extraBlockedRoots {
			nr := normalizeRootPrefix(root)
			if nr != "" && strings.Contains(lower, nr) {
				addReason("Protected directory (" + strings.TrimSpace(root) + ")")
			}
		}
	}

	return SensitivityResult{Sensitive: len(reasons) > 0, Reasons: reasons}
}

func collectSensitiveSegmentReasons(normSlash string, add func(string)) {
	rawSegs := strings.Split(normSlash, "/")
	segs := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if seg != "" && seg != "." {
			segs = append(segs, strings.ToLower(seg))
		}
	}
	for i, seg := range segs {
		if reason, ok := sensitiveExactSegments[seg]; ok {
			add(reason)
		}
		if strings.HasPrefix(seg, ".env") && !safeEnvFiles[seg] {
			add("Environment secret file (.env)")
		}
		for _, item := range sensitiveFileSuffixes {
			if strings.HasSuffix(seg, item.suffix) && len(seg) > len(item.suffix) {
				add(item.reason)
			}
		}
		if strings.Contains(seg, "antigravity-oauth-token") {
			add("Antigravity OAuth token")
		}
		if seg == ".codex" && i+1 < len(segs) && segs[i+1] == "auth.json" {
			add("Codex login credentials (~/.codex/auth.json)")
		}
		if seg == ".gemini" && i+1 < len(segs) && segs[i+1] == "antigravity-cli" {
			add("Antigravity CLI data directory (.gemini/antigravity-cli)")
		}
	}
}

func matchesAnyRootPrefix(targets, roots []string) bool {
	for _, tc := range targets {
		for _, rc := range roots {
			if rc != "" && (tc == rc || strings.HasPrefix(tc, rc+"/")) {
				return true
			}
		}
	}
	return false
}

func isAbsoluteLike(norm string) bool {
	return strings.HasPrefix(norm, "/") || strings.HasPrefix(norm, "~") || isWindowsDrivePath(norm)
}

func isBoundaryBefore(b byte) bool {
	if unicode.IsSpace(rune(b)) {
		return true
	}
	switch b {
	case '/', '"', '\'', '`', '=', ':', ';', ',', '(', '[', '{':
		return true
	}
	return false
}

func isBoundaryAfter(b byte) bool {
	if unicode.IsSpace(rune(b)) {
		return true
	}
	switch b {
	case '/', '"', '\'', '`', ':', ';', ',', ')', ']', '}':
		return true
	}
	return false
}

func matchBoundaryNeedle(lower, needle string) bool {
	offset := 0
	for offset <= len(lower)-len(needle) {
		idx := strings.Index(lower[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(needle)
		if (pos == 0 || isBoundaryBefore(lower[pos-1])) && (end == len(lower) || isBoundaryAfter(lower[end])) {
			return true
		}
		offset = pos + 1
	}
	return false
}

func matchBoundarySuffix(lower, suffix string) bool {
	offset := 0
	for offset <= len(lower)-len(suffix) {
		idx := strings.Index(lower[offset:], suffix)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		end := pos + len(suffix)
		if (end == len(lower) || isBoundaryAfter(lower[end])) && pos > 0 && !isBoundaryBefore(lower[pos-1]) {
			return true
		}
		offset = pos + 1
	}
	return false
}

func matchEnvCommandToken(lower string) bool {
	const needle = ".env"
	offset := 0
	for offset <= len(lower)-len(needle) {
		idx := strings.Index(lower[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if pos == 0 || isBoundaryBefore(lower[pos-1]) {
			end := pos + len(needle)
			if end == len(lower) || isBoundaryAfter(lower[end]) {
				return true
			}
			if lower[end] == '.' {
				j := end + 1
				for j < len(lower) && ((lower[j] >= 'a' && lower[j] <= 'z') || (lower[j] >= '0' && lower[j] <= '9') || lower[j] == '.' || lower[j] == '_' || lower[j] == '-') {
					j++
				}
				if j > end+1 && (j == len(lower) || isBoundaryAfter(lower[j])) {
					if !safeEnvFiles[lower[pos:j]] {
						return true
					}
				}
			}
		}
		offset = pos + 1
	}
	return false
}
