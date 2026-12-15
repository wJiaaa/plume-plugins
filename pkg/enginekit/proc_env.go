// proc_env.go 实现直跑子进程的环境消毒、NO_PROXY 硬化、隔离临时目录与种子文件拷贝、
// 危险 CLI 参数剥离与 UTF-8 尾缓冲辅助。
package enginekit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

var (
	tempDirEnvKeyRe        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	loopbackNoProxyEntries = []string{"127.0.0.1", "localhost", "::1"}

	// forbiddenDirectEnvExact 列出必须从子进程环境中剥离并禁止覆盖的脚本/加载器注入键。
	forbiddenDirectEnvExact = map[string]bool{
		"NODE_OPTIONS": true,
		"BASH_ENV":     true,
		"ENV":          true,
		"IFS":          true,
	}

	protectedSeedSubdirs = []string{
		".ssh", ".aws", ".gnupg",
		filepath.Join(".config", "git"),
		filepath.Join(".config", "fish"),
		filepath.Join("Library", "LaunchAgents"),
	}
	protectedSeedRCFiles = []string{
		".gitconfig", ".zshrc", ".bashrc", ".bash_profile",
		".zprofile", ".zshenv", ".profile", ".cshrc", ".tcshrc", ".kshrc",
	}

	dangerousApprovalModes = map[string]bool{
		"yolo":      true,
		"auto_edit": true,
		"auto-edit": true,
		"never":     true,
	}
	dangerousSandboxModes = map[string]bool{
		"danger-full-access": true,
	}
)

func validateProcessSpec(spec ProcessSpec) error {
	for _, arg := range spec.Args {
		if strings.ContainsRune(arg, '\x00') {
			return errors.New("enginekit: process arg contains NUL byte")
		}
	}
	if spec.TempDirEnvKey != "" {
		if !tempDirEnvKeyRe.MatchString(spec.TempDirEnvKey) || isForbiddenDirectEnvKey(spec.TempDirEnvKey) {
			return fmt.Errorf("enginekit: invalid or forbidden tempDirEnvKey %q", spec.TempDirEnvKey)
		}
	}
	if len(spec.TempDirSeedFiles) > 0 && !spec.IsolatedTempDir {
		return errors.New("enginekit: TempDirSeedFiles requires IsolatedTempDir=true")
	}
	if len(spec.TempDirSeedFiles) > maxTempDirSeedFiles {
		return fmt.Errorf("enginekit: TempDirSeedFiles exceeds limit %d", maxTempDirSeedFiles)
	}
	if !spec.IsolatedTempDir {
		for _, arg := range spec.Args {
			if strings.Contains(arg, TempDirArgPlaceholder) {
				return errors.New("enginekit: args reference ${PLUME_TEMP_DIR} without IsolatedTempDir=true")
			}
		}
	}
	return nil
}

func isForbiddenDirectEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	return upper == "" ||
		strings.HasPrefix(upper, "DYLD_") ||
		strings.HasPrefix(upper, "LD_") ||
		forbiddenDirectEnvExact[upper]
}

// isInheritedSessionMarkerEnvKey 识别仅应从父进程继承环境中剥离的外部代理会话印记变量
// （不禁止插件经 spec.Env 显式注入自身合法变量，如 CODEX_INTERNAL_ORIGINATOR_OVERRIDE）。
func isInheritedSessionMarkerEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	return upper == "CLAUDECODE" || strings.HasPrefix(upper, "CODEX_")
}

func buildDirectEnv(
	inherited []string,
	stripPatterns []string,
	extra map[string]string,
	tempDir, tempDirEnvKey string,
	caseInsensitive bool,
) ([]string, error) {
	env := make(map[string]string, len(inherited)+len(extra)+2)
	for _, entry := range inherited {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" || isForbiddenDirectEnvKey(k) || isInheritedSessionMarkerEnvKey(k) {
			continue
		}
		setEnvCaseAware(env, k, v, caseInsensitive)
	}
	if err := applyStripEnvPatterns(env, stripPatterns, caseInsensitive); err != nil {
		return nil, err
	}
	for k, v := range extra {
		if k == "" || strings.TrimSpace(k) != k || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, '\x00') {
			return nil, fmt.Errorf("enginekit: invalid environment variable %q", k)
		}
		if isForbiddenDirectEnvKey(k) {
			return nil, fmt.Errorf("enginekit: forbidden environment variable %q", k)
		}
		setEnvCaseAware(env, k, v, caseInsensitive)
	}
	if tempDir != "" && tempDirEnvKey != "" {
		setEnvCaseAware(env, tempDirEnvKey, tempDir, caseInsensitive)
	}
	hardenLoopbackNoProxy(env)

	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out, nil
}

func applyStripEnvPatterns(env map[string]string, patterns []string, caseInsensitive bool) error {
	for _, pat := range patterns {
		if pat == "" || strings.ContainsAny(pat, "=\x00") {
			return fmt.Errorf("enginekit: invalid stripEnv pattern %q", pat)
		}
		isWildcard := strings.HasSuffix(pat, "*")
		prefix := strings.TrimSuffix(pat, "*")
		if (isWildcard && prefix == "") || strings.Contains(prefix, "*") {
			return fmt.Errorf("enginekit: invalid stripEnv pattern %q", pat)
		}
		for k := range env {
			matched := (!isWildcard && ((caseInsensitive && strings.EqualFold(k, pat)) || (!caseInsensitive && k == pat))) ||
				(isWildcard && ((caseInsensitive && len(k) >= len(prefix) && strings.EqualFold(k[:len(prefix)], prefix)) ||
					(!caseInsensitive && strings.HasPrefix(k, prefix))))
			if matched {
				delete(env, k)
			}
		}
	}
	return nil
}

// hardenLoopbackNoProxy 合并全部大小写形态的 NO_PROXY/no_proxy，确保回环地址直通且不留小写副本。
func hardenLoopbackNoProxy(env map[string]string) {
	var rawKeys []string
	for k := range env {
		if strings.EqualFold(k, "NO_PROXY") {
			rawKeys = append(rawKeys, k)
		}
	}
	sort.Strings(rawKeys)
	seen := make(map[string]struct{}, 8)
	items := make([]string, 0, 8)
	add := func(entry string) {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			return
		}
		norm := strings.ToLower(trimmed)
		if _, dup := seen[norm]; !dup {
			seen[norm] = struct{}{}
			items = append(items, trimmed)
		}
	}
	for _, k := range rawKeys {
		for _, part := range strings.Split(env[k], ",") {
			add(part)
		}
		delete(env, k)
	}
	for _, host := range loopbackNoProxyEntries {
		add(host)
	}
	env["NO_PROXY"] = strings.Join(items, ",")
}

func setEnvCaseAware(env map[string]string, key, val string, caseInsensitive bool) {
	if caseInsensitive {
		for existing := range env {
			if existing != key && strings.EqualFold(existing, key) {
				delete(env, existing)
			}
		}
	}
	env[key] = val
}

func prepareDirectCWD(rawCWD string) (resolved, created string, err error) {
	trimmed := strings.TrimSpace(rawCWD)
	if trimmed == "" {
		dir, mkErr := createPrivateTempDir("plume-enginekit-cwd-*")
		if mkErr != nil {
			return "", "", fmt.Errorf("enginekit: create isolated cwd: %w", mkErr)
		}
		return dir, dir, nil
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", "", errors.New("enginekit: cwd contains NUL byte")
	}
	info, statErr := os.Stat(trimmed)
	if statErr != nil || !info.IsDir() {
		return "", "", fmt.Errorf("enginekit: cwd %q must be an existing directory", trimmed)
	}
	return CanonicalizeWorkspacePath(trimmed), "", nil
}

func createPrivateTempDir(pattern string) (string, error) {
	dir, err := os.MkdirTemp(os.TempDir(), pattern)
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
	}
	return CanonicalizeWorkspacePath(dir), nil
}

func removeDirsBestEffort(dirs []string) {
	for i := len(dirs) - 1; i >= 0; i-- {
		if dirs[i] != "" {
			_ = os.RemoveAll(dirs[i])
		}
	}
}

func expandTempDirArgs(args []string, tempDir string) ([]string, error) {
	if len(args) == 0 {
		return nil, nil
	}
	out := make([]string, len(args))
	for i, arg := range args {
		if strings.Contains(arg, TempDirArgPlaceholder) {
			if tempDir == "" {
				return nil, errors.New("enginekit: args reference ${PLUME_TEMP_DIR} without IsolatedTempDir=true")
			}
			out[i] = strings.ReplaceAll(arg, TempDirArgPlaceholder, tempDir)
		} else {
			out[i] = arg
		}
	}
	return out, nil
}

func seedIsolatedTempDir(tempDir string, seeds []TempDirSeedFile) error {
	if len(seeds) == 0 {
		return nil
	}
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return errors.New("enginekit: resolve user home directory for TempDirSeedFiles failed")
	}
	hc := CanonicalizeWorkspacePath(homeDir)
	protected := make([]string, 0, len(protectedSeedSubdirs)+len(protectedSeedRCFiles))
	for _, sub := range protectedSeedSubdirs {
		protected = append(protected, filepath.Join(hc, sub))
	}
	for _, rc := range protectedSeedRCFiles {
		protected = append(protected, filepath.Join(hc, rc))
	}

	for _, seed := range seeds {
		if !isSafeRelativeSeedPath(seed.Target) {
			return fmt.Errorf("enginekit: unsafe TempDirSeedFiles target %q", seed.Target)
		}
		srcLex, rerr := resolveSeedSourceUnderHome(seed.Source, hc)
		if rerr != nil {
			return rerr
		}
		for _, guard := range protected {
			if lexicalWithinOrEqual(guard, srcLex) || lexicalWithinOrEqual(srcLex, guard) {
				return fmt.Errorf("enginekit: TempDirSeedFiles source %q overlaps protected path", seed.Source)
			}
		}
		copySeedFileNoSymlink(hc, srcLex, filepath.Join(tempDir, filepath.FromSlash(seed.Target)))
	}
	return nil
}

func isSafeRelativeSeedPath(rel string) bool {
	if rel == "" || strings.TrimSpace(rel) != rel || strings.ContainsAny(rel, "\x00\r\n\\") || strings.HasPrefix(rel, "/") {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func resolveSeedSourceUnderHome(raw, homeCanon string) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("enginekit: invalid TempDirSeedFiles source %q", raw)
	}
	if !strings.HasPrefix(raw, "~/") && !strings.HasPrefix(raw, `~\`) {
		return "", fmt.Errorf("enginekit: TempDirSeedFiles source %q must use ~/ subpath", raw)
	}
	rel := strings.ReplaceAll(raw[2:], `\`, "/")
	if rel == "" {
		return "", fmt.Errorf("enginekit: TempDirSeedFiles source %q must name a file under home", raw)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", fmt.Errorf("enginekit: TempDirSeedFiles source %q must not contain ..", raw)
		}
	}
	joined := filepath.Clean(filepath.Join(homeCanon, filepath.FromSlash(rel)))
	if !lexicalWithinStrict(homeCanon, joined) {
		return "", fmt.Errorf("enginekit: TempDirSeedFiles source %q escapes user home", raw)
	}
	return joined, nil
}

// copySeedFileNoSymlink 逐段检查无符号链接后将不超过上限的普通文件复制到隔离目录，缺失或超限时静默跳过。
func copySeedFileNoSymlink(homeRoot, srcPath, dstPath string) {
	rel, err := filepath.Rel(homeRoot, srcPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return
	}
	cur := homeRoot
	parts := strings.Split(filepath.ToSlash(rel), "/")
	var srcModTime time.Time
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return
		}
		cur = filepath.Join(cur, part)
		info, lerr := os.Lstat(cur)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 {
			return
		}
		if i < len(parts)-1 {
			if !info.IsDir() {
				return
			}
			continue
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxTempDirSeedBytes {
			return
		}
		srcModTime = info.ModTime()
	}

	in, err := os.Open(srcPath)
	if err != nil {
		return
	}
	defer in.Close()
	data, err := io.ReadAll(io.LimitReader(in, maxTempDirSeedBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxTempDirSeedBytes {
		return
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return
	}
	if err := os.WriteFile(dstPath, data, 0o600); err != nil {
		return
	}
	if !srcModTime.IsZero() {
		// 保留源 mtime，供外部 CLI 依据标记文件时效判断。
		_ = os.Chtimes(dstPath, srcModTime, srcModTime)
	}
}

func matchFlagWithBlockedValue(lower string, args []string, idx int, flags []string, blocked map[string]bool) (skip bool, consumedNext bool) {
	for _, flag := range flags {
		if strings.HasPrefix(lower, flag+"=") {
			val := strings.TrimSpace(strings.TrimPrefix(lower, flag+"="))
			return blocked[val], false
		}
		if lower == flag && idx+1 < len(args) {
			if blocked[strings.ToLower(strings.TrimSpace(args[idx+1]))] {
				return true, true
			}
		}
	}
	return false, false
}

// StripDangerousCLIArgs 剥离绕过审批/沙箱门控的高危 CLI 参数及含 NUL 的非法参数，返回新切片不修改入参。
func StripDangerousCLIArgs(args []string) []string {
	if len(args) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		if raw == "" || strings.ContainsRune(raw, '\x00') {
			continue
		}
		lower := strings.ToLower(raw)
		if lower == "--dangerously-skip-permissions" || strings.HasPrefix(lower, "--dangerously-skip-permissions=") ||
			lower == "--dangerously-bypass-approvals-and-sandbox" || strings.HasPrefix(lower, "--dangerously-bypass-approvals-and-sandbox=") ||
			lower == "--yolo" || strings.HasPrefix(lower, "--yolo=") {
			continue
		}
		if skip, next := matchFlagWithBlockedValue(lower, args, i, []string{"--approval-mode", "--ask-for-approval", "-a"}, dangerousApprovalModes); skip {
			if next {
				i++
			}
			continue
		}
		if skip, next := matchFlagWithBlockedValue(lower, args, i, []string{"--sandbox", "-s"}, dangerousSandboxModes); skip {
			if next {
				i++
			}
			continue
		}
		out = append(out, raw)
	}
	return out
}

// AppendValidUTF8Tail 追加字节并保留尾部不超过 maxBytes 的有效 UTF-8 切片（常用于 stderr 尾缓冲）。
func AppendValidUTF8Tail(buf, chunk []byte, maxBytes int) []byte {
	if maxBytes <= 0 {
		return nil
	}
	combined := append(buf, chunk...)
	if len(combined) <= maxBytes {
		return combined
	}
	start := len(combined) - maxBytes
	for start < len(combined) && (combined[start]&0xc0) == 0x80 {
		start++
	}
	out := make([]byte, len(combined)-start)
	copy(out, combined[start:])
	return out
}
