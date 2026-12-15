// proc_resolve.go 实现直跑插件跨平台外部 CLI 二进制解析、受控 SearchHints 展开、自然版本降序扫描与文件指纹生成。
package enginekit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
)

const (
	maxSearchHints         = 32
	maxExpandedDirsPerHint = 64
)

var (
	wslOnce     sync.Once
	wslDetected bool

	sshDiagEnvKeys     = []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"}
	windowsAllowedExts = []string{".exe", ".cmd", ".bat", ".com"}
)

// ResolveBinarySpec 描述跨平台解析外部 CLI 可执行文件所需的输入。
type ResolveBinarySpec struct {
	Binary       string
	OverridePath string
	SearchHints  []BinarySearchHint
	Env          map[string]string // 可选：为空时默认使用当前进程环境
}

// ResolveBinary 按覆盖路径、PATH 与受控 SearchHints 解析外部 CLI 可执行文件及 mtime:size 指纹。
// 为兼容 nvm/mise/homebrew/scoop 等版本管理垫片，返回路径保留原始软链/垫片路径不展开。
func ResolveBinary(ctx context.Context, spec ResolveBinarySpec) (ResolveResult, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return ResolveResult{}, err
		}
	}
	envMap := spec.Env
	if envMap == nil {
		envMap = currentProcessEnvMap()
	}
	return resolveBinaryForOS(spec, runtime.GOOS, runtime.GOARCH, detectWSL(), envMap)
}

func resolveBinaryForOS(spec ResolveBinarySpec, goos, goarch string, inWSL bool, env map[string]string) (ResolveResult, error) {
	isWin := goos == "windows"
	baseRes := ResolveResult{
		SSHEnvVar: detectSSHEnvVar(env, isWin),
		Platform:  goos + "-" + goarch,
	}

	override := strings.TrimSpace(spec.OverridePath)
	if override != "" {
		return resolveOverrideBinaryPath(override, goos, env, baseRes)
	}

	binary := strings.TrimSpace(spec.Binary)
	if binary == "" {
		return ResolveResult{}, errors.New("enginekit: ResolveBinary requires Binary or OverridePath")
	}
	if strings.ContainsAny(binary, "\x00\r\n") {
		return ResolveResult{}, fmt.Errorf("enginekit: invalid binary name %q", binary)
	}
	if isAbsForOS(binary, goos) || strings.HasPrefix(binary, "~/") || strings.HasPrefix(binary, `~\`) {
		return resolveOverrideBinaryPath(binary, goos, env, baseRes)
	}
	if strings.ContainsAny(binary, `/\`) || binary == "." || binary == ".." {
		return ResolveResult{}, fmt.Errorf("enginekit: bare binary name %q must not contain path separators", binary)
	}

	dirs, err := collectResolveDirs(goos, inWSL, env, spec.SearchHints)
	if err != nil {
		return ResolveResult{}, err
	}
	candidates := candidateBinaryNames(binary, goos, envGetCaseAware(env, "PATHEXT", isWin))
	for _, dir := range dirs {
		for _, name := range candidates {
			full := filepath.Join(dir, name)
			info, ok := statExecutableFile(full, goos)
			if !ok {
				continue
			}
			baseRes.Found = true
			baseRes.Path = full
			baseRes.Fingerprint = formatBinaryFingerprint(info)
			return baseRes, nil
		}
	}
	return baseRes, nil
}

func resolveOverrideBinaryPath(rawOverride, goos string, env map[string]string, baseRes ResolveResult) (ResolveResult, error) {
	if strings.ContainsAny(rawOverride, "\x00\r\n") {
		return ResolveResult{}, errors.New("enginekit: overridePath contains forbidden control character")
	}
	expanded := rawOverride
	if strings.HasPrefix(expanded, "~/") || strings.HasPrefix(expanded, `~\`) {
		home := resolveHomeDirForOS(goos, env)
		if home == "" {
			return ResolveResult{}, errors.New("enginekit: cannot expand ~/ in overridePath without home directory")
		}
		expanded = filepath.Join(home, filepath.FromSlash(strings.ReplaceAll(expanded[2:], `\`, "/")))
	}
	if !isAbsForOS(expanded, goos) {
		return ResolveResult{}, fmt.Errorf("enginekit: overridePath %q must be an absolute path", rawOverride)
	}
	cleaned := filepath.Clean(expanded)
	info, ok := statExecutableFile(cleaned, goos)
	if !ok {
		return baseRes, nil
	}
	baseRes.Found = true
	baseRes.Path = cleaned
	baseRes.Fingerprint = formatBinaryFingerprint(info)
	return baseRes, nil
}

func collectResolveDirs(goos string, inWSL bool, env map[string]string, hints []BinarySearchHint) ([]string, error) {
	if len(hints) > maxSearchHints {
		return nil, fmt.Errorf("enginekit: searchHints exceeds limit %d", maxSearchHints)
	}
	isWin := goos == "windows"
	seen := make(map[string]struct{}, 32)
	var out []string
	addDir := func(dir string) {
		d := normalizeSearchDir(dir, isWin)
		if d == "" {
			return
		}
		if inWSL && isWSLWindowsMountPath(d) {
			return
		}
		key := d
		if isWin {
			key = strings.ToLower(d)
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, d)
	}

	rawPath := envGetCaseAware(env, "PATH", isWin)
	for _, p := range splitPathListForOS(rawPath, goos) {
		addDir(p)
	}
	for _, hint := range hints {
		dirs, err := expandBinarySearchHint(hint, goos, env)
		if err != nil {
			return nil, err
		}
		for _, d := range dirs {
			addDir(d)
		}
	}
	// 追加常规跨平台用户安装目录兜底，覆盖非登录桌面进程 PATH 偏短的情况。
	if home := resolveHomeDirForOS(goos, env); home != "" {
		addDir(filepath.Join(home, ".local", "bin"))
		addDir(filepath.Join(home, "bin"))
	}
	if !isWin {
		if goos == "darwin" {
			addDir("/opt/homebrew/bin")
		}
		addDir("/usr/local/bin")
	}
	return out, nil
}

func expandBinarySearchHint(h BinarySearchHint, goos string, env map[string]string) ([]string, error) {
	if err := validateBinarySearchHint(h); err != nil {
		return nil, err
	}
	if h.OS != "" && h.OS != goos {
		return nil, nil
	}
	isWin := goos == "windows"
	bases := resolveHintRoots(h.Root, goos, env)
	var out []string
	for _, base := range bases {
		cleanBase := filepath.Clean(base)
		startDir := cleanBase
		if h.Subpath != "" {
			joined := filepath.Clean(filepath.Join(cleanBase, filepath.FromSlash(h.Subpath)))
			if !lexicalWithinStrict(cleanBase, joined) {
				return nil, fmt.Errorf("enginekit: searchHint subpath %q escapes root %s", h.Subpath, h.Root)
			}
			startDir = joined
		}
		if h.Glob == "" {
			out = append(out, startDir)
			continue
		}
		matched := expandRelativeHintGlob(cleanBase, startDir, h.Glob, isWin, maxExpandedDirsPerHint-len(out))
		out = append(out, matched...)
		if len(out) >= maxExpandedDirsPerHint {
			break
		}
	}
	return out, nil
}

func validateBinarySearchHint(h BinarySearchHint) error {
	switch h.Root {
	case SearchHintRootHome, SearchHintRootPath, SearchHintRootApplications,
		SearchHintRootLocalAppData, SearchHintRootProgramFiles, SearchHintRootOpt, SearchHintRootUsrLocal:
	default:
		return fmt.Errorf("enginekit: unsupported searchHint root %q", h.Root)
	}
	if h.OS != "" && h.OS != "darwin" && h.OS != "linux" && h.OS != "windows" {
		return fmt.Errorf("enginekit: unsupported searchHint os %q", h.OS)
	}
	if h.Root != SearchHintRootPath && h.Subpath == "" && h.Glob == "" {
		return fmt.Errorf("enginekit: searchHint root %q requires subpath or glob", h.Root)
	}
	if h.Subpath != "" {
		if !isSafeRelativeSeedPath(h.Subpath) || strings.ContainsAny(h.Subpath, "*?[]") {
			return fmt.Errorf("enginekit: invalid searchHint subpath %q", h.Subpath)
		}
	}
	if h.Glob != "" {
		if !isSafeRelativeSeedPath(h.Glob) || strings.Contains(h.Glob, "**") {
			return fmt.Errorf("enginekit: invalid searchHint glob %q", h.Glob)
		}
		wild := 0
		for _, seg := range strings.Split(h.Glob, "/") {
			if strings.ContainsAny(seg, "*?[") {
				wild++
				if wild > 2 {
					return fmt.Errorf("enginekit: searchHint glob %q exceeds wildcard segment limit", h.Glob)
				}
			}
		}
	}
	return nil
}

func resolveHintRoots(root, goos string, env map[string]string) []string {
	isWin := goos == "windows"
	switch root {
	case SearchHintRootHome:
		if home := resolveHomeDirForOS(goos, env); home != "" {
			return []string{home}
		}
	case SearchHintRootPath:
		raw := envGetCaseAware(env, "PATH", isWin)
		var out []string
		for _, p := range splitPathListForOS(raw, goos) {
			if d := normalizeSearchDir(p, isWin); d != "" {
				out = append(out, d)
			}
		}
		return out
	case SearchHintRootApplications:
		if goos == "darwin" {
			return []string{"/Applications"}
		}
	case SearchHintRootLocalAppData:
		if v := normalizeSearchDir(envGetCaseAware(env, "LOCALAPPDATA", true), true); v != "" {
			return []string{v}
		}
	case SearchHintRootProgramFiles:
		if v := normalizeSearchDir(envGetCaseAware(env, "ProgramFiles", true), true); v != "" {
			return []string{v}
		}
	case SearchHintRootOpt:
		if !isWin {
			return []string{"/opt"}
		}
	case SearchHintRootUsrLocal:
		if !isWin {
			return []string{"/usr/local"}
		}
	}
	return nil
}

func expandRelativeHintGlob(anchorBase, startDir, glob string, caseInsensitive bool, limit int) []string {
	if limit <= 0 {
		return nil
	}
	segs := strings.Split(glob, "/")
	current := []string{startDir}
	for _, seg := range segs {
		isWild := strings.ContainsAny(seg, "*?[")
		next := make([]string, 0, len(current))
		for _, dir := range current {
			if !isWild {
				cand := filepath.Clean(filepath.Join(dir, seg))
				if lexicalWithinStrict(anchorBase, cand) && isExistingDir(cand) {
					next = append(next, cand)
				}
				continue
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			var matched []string
			for _, entry := range entries {
				name := entry.Name()
				if !matchGlobSegment(seg, name, caseInsensitive) {
					continue
				}
				if entry.IsDir() || isExistingDir(filepath.Join(dir, name)) {
					matched = append(matched, name)
				}
			}
			slices.SortFunc(matched, compareNaturalVersionDesc)
			for _, name := range matched {
				cand := filepath.Clean(filepath.Join(dir, name))
				if lexicalWithinStrict(anchorBase, cand) {
					next = append(next, cand)
					if len(next) >= limit {
						break
					}
				}
			}
			if len(next) >= limit {
				break
			}
		}
		current = next
		if len(current) == 0 {
			break
		}
	}
	return current
}

func matchGlobSegment(pattern, name string, caseInsensitive bool) bool {
	if caseInsensitive {
		pattern = strings.ToLower(pattern)
		name = strings.ToLower(name)
	}
	ok, err := path.Match(pattern, name)
	return err == nil && ok
}

func candidateBinaryNames(binary, goos, pathExt string) []string {
	if goos != "windows" {
		return []string{binary}
	}
	exts := parseWindowsPathExt(pathExt)
	hasExt := false
	lower := strings.ToLower(binary)
	for _, ext := range windowsAllowedExts {
		if strings.HasSuffix(lower, ext) && len(binary) > len(ext) {
			hasExt = true
			break
		}
	}
	out := make([]string, 0, len(exts)+1)
	if hasExt {
		out = append(out, binary)
	}
	for _, ext := range exts {
		cand := binary + ext
		if hasExt && strings.EqualFold(cand, binary) {
			continue
		}
		out = append(out, cand)
	}
	return out
}

func parseWindowsPathExt(raw string) []string {
	allowed := map[string]bool{".exe": true, ".cmd": true, ".bat": true, ".com": true}
	seen := make(map[string]bool, len(windowsAllowedExts))
	var out []string
	for _, part := range strings.Split(raw, ";") {
		ext := strings.ToLower(strings.TrimSpace(part))
		if allowed[ext] && !seen[ext] {
			seen[ext] = true
			out = append(out, ext)
		}
	}
	for _, ext := range windowsAllowedExts {
		if !seen[ext] {
			out = append(out, ext)
		}
	}
	return out
}

func statExecutableFile(p, goos string) (os.FileInfo, bool) {
	info, err := os.Stat(p)
	if err != nil {
		// Windows Store AppExecLink 重解析点在 os.Stat 下可能报拒绝访问，位于 WindowsApps 下时回退 Lstat。
		if goos == "windows" && !os.IsNotExist(err) && strings.Contains(strings.ToLower(p), `\windowsapps\`) {
			if linfo, lerr := os.Lstat(p); lerr == nil && !linfo.IsDir() {
				return linfo, true
			}
		}
		return nil, false
	}
	if info.IsDir() {
		return nil, false
	}
	if goos != "windows" && info.Mode()&0o111 == 0 {
		return nil, false
	}
	return info, true
}

func formatBinaryFingerprint(info os.FileInfo) string {
	return fmt.Sprintf("%d:%d", info.ModTime().UnixMilli(), info.Size())
}

func currentProcessEnvMap() map[string]string {
	raw := os.Environ()
	out := make(map[string]string, len(raw))
	for _, entry := range raw {
		if k, v, ok := strings.Cut(entry, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

func envGetCaseAware(env map[string]string, key string, caseInsensitive bool) string {
	if len(env) == 0 {
		return ""
	}
	if v, ok := env[key]; ok {
		return v
	}
	if !caseInsensitive {
		return ""
	}
	for k, v := range env {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func detectSSHEnvVar(env map[string]string, caseInsensitive bool) string {
	for _, key := range sshDiagEnvKeys {
		if strings.TrimSpace(envGetCaseAware(env, key, caseInsensitive)) != "" {
			return key
		}
	}
	return ""
}

func resolveHomeDirForOS(goos string, env map[string]string) string {
	if goos == "windows" {
		if v := normalizeSearchDir(envGetCaseAware(env, "USERPROFILE", true), true); v != "" {
			return v
		}
		if v := normalizeSearchDir(envGetCaseAware(env, "HOME", true), true); v != "" {
			return v
		}
	} else {
		if v := normalizeSearchDir(envGetCaseAware(env, "HOME", false), false); v != "" {
			return v
		}
	}
	if h, err := os.UserHomeDir(); err == nil {
		return normalizeSearchDir(h, goos == "windows")
	}
	return ""
}

func normalizeSearchDir(raw string, isWin bool) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return ""
	}
	if isWin {
		if !isWindowsDrivePath(trimmed) && !isUNCPath(trimmed) {
			return ""
		}
		return filepath.Clean(trimmed)
	}
	if !strings.HasPrefix(trimmed, "/") {
		return ""
	}
	return filepath.Clean(trimmed)
}

func isAbsForOS(p, goos string) bool {
	if goos == runtime.GOOS {
		return filepath.IsAbs(p)
	}
	if goos == "windows" {
		return isWindowsDrivePath(p) || isUNCPath(p)
	}
	return strings.HasPrefix(p, "/")
}

func splitPathListForOS(raw, goos string) []string {
	if raw == "" {
		return nil
	}
	if goos == runtime.GOOS {
		return filepath.SplitList(raw)
	}
	sep := ":"
	if goos == "windows" {
		sep = ";"
	}
	return strings.Split(raw, sep)
}

func isWSLWindowsMountPath(dir string) bool {
	cleaned := filepath.ToSlash(filepath.Clean(dir))
	if !strings.HasPrefix(cleaned, "/mnt/") || len(cleaned) < 6 {
		return false
	}
	return isASCIIAlpha(cleaned[5]) && (len(cleaned) == 6 || cleaned[6] == '/')
}

func detectWSL() bool {
	wslOnce.Do(func() {
		if runtime.GOOS != "linux" {
			return
		}
		raw, err := os.ReadFile("/proc/version")
		if err != nil {
			return
		}
		low := strings.ToLower(string(raw))
		wslDetected = strings.Contains(low, "microsoft") || strings.Contains(low, "wsl")
	})
	return wslDetected
}

func isExistingDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// compareNaturalVersionDesc 按自然版本号降序比较目录名（v0.10.2 > v0.9.9，正式版 > 预发布版）。
func compareNaturalVersionDesc(a, b string) int {
	aNorm, aVer := normalizeVersionCandidate(a)
	bNorm, bVer := normalizeVersionCandidate(b)
	if aVer != bVer {
		if aVer {
			return -1
		}
		return 1
	}
	if aVer {
		aMain, aPre, aHasPre := strings.Cut(aNorm, "-")
		bMain, bPre, bHasPre := strings.Cut(bNorm, "-")
		if c := compareNaturalChunksDesc(aMain, bMain); c != 0 {
			return c
		}
		if aHasPre != bHasPre {
			if !aHasPre {
				return -1
			}
			return 1
		}
		if aHasPre {
			if c := compareNaturalChunksDesc(aPre, bPre); c != 0 {
				return c
			}
		}
	} else if c := compareNaturalChunksDesc(a, b); c != 0 {
		return c
	}
	return strings.Compare(b, a)
}

func normalizeVersionCandidate(s string) (string, bool) {
	if len(s) >= 2 && (s[0] == 'v' || s[0] == 'V') && isASCIIDigit(s[1]) {
		return s[1:], true
	}
	if len(s) >= 1 && isASCIIDigit(s[0]) {
		return s, true
	}
	return s, false
}

func compareNaturalChunksDesc(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da, db := isASCIIDigit(a[ia]), isASCIIDigit(b[ib])
		if da && db {
			naStart, nbStart := ia, ib
			for ia < len(a) && isASCIIDigit(a[ia]) {
				ia++
			}
			for ib < len(b) && isASCIIDigit(b[ib]) {
				ib++
			}
			na := strings.TrimLeft(a[naStart:ia], "0")
			nb := strings.TrimLeft(b[nbStart:ib], "0")
			if len(na) != len(nb) {
				if len(na) > len(nb) {
					return -1
				}
				return 1
			}
			if na != nb {
				if na > nb {
					return -1
				}
				return 1
			}
			continue
		}
		if a[ia] != b[ib] {
			if a[ia] > b[ib] {
				return -1
			}
			return 1
		}
		ia++
		ib++
	}
	if len(a)-ia != len(b)-ib {
		if len(a)-ia > len(b)-ib {
			return -1
		}
		return 1
	}
	return 0
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }
