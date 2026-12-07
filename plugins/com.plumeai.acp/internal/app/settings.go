// settings.go 实现插件设置读写、强校验、工作区 CWD 规范化（含 UNC/驱动器）、
// 安全写白名单目录与 profileKey 构造。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	SettingKeyOverridePath      = "override_path"
	SettingKeySandboxMode       = "sandbox_mode"
	SettingKeyPermissionPolicy  = "permission_policy"
	SettingKeyAutoTitleMode     = "auto_title_mode"
	SettingKeyExtraBlockedRoots = "extra_blocked_roots"

	StoreKeyUsageSnapshot   = "usage_snapshot"
	SessionKeyACPSession    = "acp_session"
	DefaultSandboxMode      = "workspace-write"
	DefaultPermissionPolicy = "follow"
	AutoTitleModeNativeOnly = "native_only"
	AutoTitleModeDedicated  = "dedicated"
	DefaultAutoTitleMode    = AutoTitleModeNativeOnly
)

// NormalizedSettings 描述校验归一化后的插件设置快照。
type NormalizedSettings struct {
	OverridePath      string   `json:"overridePath"`
	SandboxMode       string   `json:"sandboxMode"`
	PermissionPolicy  string   `json:"permissionPolicy"`
	AutoTitleMode     string   `json:"autoTitleMode"`
	ExtraBlockedRoots []string `json:"extraBlockedRoots"`
}

// ValidateOverridePath 校验可选 CLI 覆盖路径（空串允许，非空须为绝对路径且不含控制字符/相对穿越）。
func ValidateOverridePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", errors.New("CLI 覆盖路径不得包含换行或 NUL 控制字符。")
	}
	if !isAbsOrWinPath(trimmed) {
		return "", errors.New("CLI 覆盖路径必须是绝对路径（留空则自动从 PATH 探测）。")
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, `\`, "/"), "/") {
		if seg == ".." {
			return "", errors.New("CLI 覆盖路径不得包含 .. 相对穿越段。")
		}
	}
	return trimmed, nil
}

// ValidateSandboxMode 校验沙箱模式（workspace-write / read-only / none）。
func ValidateSandboxMode(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return DefaultSandboxMode, nil
	}
	switch v {
	case "workspace-write", "read-only", "none":
		return v, nil
	default:
		return "", fmt.Errorf("不支持的沙箱模式 %q（可选 workspace-write / read-only / none）。", v)
	}
}

// ValidatePermissionPolicy 校验权限审批策略（follow / ask / auto）。
func ValidatePermissionPolicy(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return DefaultPermissionPolicy, nil
	}
	switch v {
	case "follow", "ask", "auto":
		return v, nil
	default:
		return "", fmt.Errorf("不支持的权限策略 %q（可选 follow / ask / auto）。", v)
	}
}

// ValidateAutoTitleMode 校验首轮自动标题策略（native_only / dedicated）。
func ValidateAutoTitleMode(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return DefaultAutoTitleMode, nil
	}
	switch v {
	case AutoTitleModeNativeOnly, AutoTitleModeDedicated:
		return v, nil
	default:
		return "", fmt.Errorf("不支持的自动标题模式 %q（可选 native_only / dedicated）。", v)
	}
}

// ParseExtraBlockedRootsInput 支持字符串切片或按换行分隔的文本输入并逐条强校验绝对路径。
func ParseExtraBlockedRootsInput(raw any) ([]string, error) {
	var lines []string
	switch v := raw.(type) {
	case nil:
		return []string{}, nil
	case string:
		lines = strings.Split(v, "\n")
	case []string:
		lines = v
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, errors.New("额外敏感目录黑名单每条必须是字符串路径。")
			}
			lines = append(lines, s)
		}
	default:
		return nil, errors.New("额外敏感目录黑名单格式无效。")
	}

	seen := make(map[string]bool, len(lines))
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.ContainsRune(t, '\x00') {
			return nil, errors.New("敏感目录路径不得包含 NUL 字符。")
		}
		if !isAbsOrWinPath(t) && !strings.HasPrefix(t, "~/") && !strings.HasPrefix(t, `~\`) && t != "~" {
			return nil, fmt.Errorf("敏感目录 %q 必须是绝对路径或以 ~/ 开头。", t)
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out, nil
}

// LoadNormalizedSettings 从宿主 settings 单次读取全部设置（回退逐键读取）并容错归一化五项配置。
func LoadNormalizedSettings(ctx context.Context, host *pluginsdk.Host) NormalizedSettings {
	out := NormalizedSettings{
		SandboxMode:       DefaultSandboxMode,
		PermissionPolicy:  DefaultPermissionPolicy,
		AutoTitleMode:     DefaultAutoTitleMode,
		ExtraBlockedRoots: []string{},
	}
	if host == nil {
		return out
	}
	if all, ok := readAllSettingsMap(ctx, host); ok {
		return normalizeSettingsMap(all)
	}
	sc := host.Settings()
	rawMap := make(map[string]json.RawMessage, 5)
	for _, k := range []string{SettingKeyOverridePath, SettingKeySandboxMode, SettingKeyPermissionPolicy, SettingKeyAutoTitleMode, SettingKeyExtraBlockedRoots} {
		if raw, found, err := sc.Get(ctx, k); err == nil && found && len(raw) > 0 {
			rawMap[k] = raw
		}
	}
	return normalizeSettingsMap(rawMap)
}

func readAllSettingsMap(ctx context.Context, host *pluginsdk.Host) (map[string]json.RawMessage, bool) {
	res, err := host.Capability(ctx, pluginapi.CapSettingsRead, "all", "", "", json.RawMessage(`{}`))
	if err != nil || len(res.Data) == 0 {
		return nil, false
	}
	var parsed struct {
		Values map[string]json.RawMessage `json:"values"`
	}
	if json.Unmarshal(res.Data, &parsed) != nil || parsed.Values == nil {
		return nil, false
	}
	return parsed.Values, true
}

func normalizeSettingsMap(rawMap map[string]json.RawMessage) NormalizedSettings {
	out := NormalizedSettings{
		SandboxMode:       DefaultSandboxMode,
		PermissionPolicy:  DefaultPermissionPolicy,
		AutoTitleMode:     DefaultAutoTitleMode,
		ExtraBlockedRoots: []string{},
	}
	readStr := func(keys ...string) string {
		for _, k := range keys {
			raw := rawMap[k]
			if len(raw) == 0 {
				continue
			}
			var s string
			if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	if v, err := ValidateOverridePath(readStr(SettingKeyOverridePath, "overridePath")); err == nil {
		out.OverridePath = v
	}
	if v, err := ValidateSandboxMode(readStr(SettingKeySandboxMode, "sandboxMode")); err == nil {
		out.SandboxMode = v
	}
	if v, err := ValidatePermissionPolicy(readStr(SettingKeyPermissionPolicy, "permissionPolicy")); err == nil {
		out.PermissionPolicy = v
	}
	if v, err := ValidateAutoTitleMode(readStr(SettingKeyAutoTitleMode, "autoTitleMode")); err == nil {
		out.AutoTitleMode = v
	}
	for _, k := range []string{SettingKeyExtraBlockedRoots, "extraBlockedRoots"} {
		raw := rawMap[k]
		if len(raw) == 0 {
			continue
		}
		var anyVal any
		if json.Unmarshal(raw, &anyVal) == nil {
			if roots, err := ParseExtraBlockedRootsInput(anyVal); err == nil {
				out.ExtraBlockedRoots = roots
				break
			}
		}
	}
	return out
}

func (p *Plugin) getSettings(ctx context.Context, host *pluginsdk.Host) NormalizedSettings {
	p.mu.Lock()
	if p.cachedSettings != nil {
		cp := *p.cachedSettings
		cp.ExtraBlockedRoots = append([]string(nil), cp.ExtraBlockedRoots...)
		p.mu.Unlock()
		return cp
	}
	p.mu.Unlock()

	loaded := LoadNormalizedSettings(ctx, host)
	p.mu.Lock()
	cp := loaded
	cp.ExtraBlockedRoots = append([]string(nil), cp.ExtraBlockedRoots...)
	p.cachedSettings = &cp
	p.mu.Unlock()
	return loaded
}

func (p *Plugin) setCachedSettings(s NormalizedSettings) {
	cp := s
	cp.ExtraBlockedRoots = append([]string(nil), cp.ExtraBlockedRoots...)
	p.mu.Lock()
	p.cachedSettings = &cp
	p.mu.Unlock()
}

// PersistNormalizedSettings 原子写入五项设置到宿主 settings.write。
func PersistNormalizedSettings(ctx context.Context, host *pluginsdk.Host, s NormalizedSettings) error {
	sc := host.Settings()
	if err := sc.Set(ctx, SettingKeyOverridePath, s.OverridePath); err != nil {
		return err
	}
	if err := sc.Set(ctx, SettingKeySandboxMode, s.SandboxMode); err != nil {
		return err
	}
	if err := sc.Set(ctx, SettingKeyPermissionPolicy, s.PermissionPolicy); err != nil {
		return err
	}
	if err := sc.Set(ctx, SettingKeyAutoTitleMode, s.AutoTitleMode); err != nil {
		return err
	}
	return sc.Set(ctx, SettingKeyExtraBlockedRoots, strings.Join(s.ExtraBlockedRoots, "\n"))
}

// EffectivePermissionMode 结合插件 permission_policy 与宿主传入 permissionMode 解析最终模式。
func EffectivePermissionMode(policy, hostMode string) string {
	switch policy {
	case "ask":
		return "ask"
	case "auto":
		return "auto"
	default:
		switch strings.ToLower(strings.TrimSpace(hostMode)) {
		case "auto", "full":
			return "auto"
		default:
			return "ask"
		}
	}
}

// CanonicalizeWorkspaceCWD 规范化工作区路径（统一 Windows 盘符大小写与分隔符、保留 UNC，POSIX 解析符号链接）。
func CanonicalizeWorkspaceCWD(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	if strings.HasPrefix(t, `\\`) || strings.HasPrefix(t, "//") {
		norm := strings.ReplaceAll(t, "/", `\`)
		return strings.TrimRight(norm, `\`)
	}
	if isWinDrivePrefix(t) {
		drive := strings.ToUpper(t[:2])
		rest := strings.ReplaceAll(t[2:], `\`, "/")
		cleaned := path.Clean("/" + rest)
		if cleaned == "/" {
			return drive + `\`
		}
		return drive + strings.ReplaceAll(cleaned, "/", `\`)
	}
	abs, err := filepath.Abs(t)
	if err != nil {
		return t
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		return realPath
	}
	return abs
}

// ComputeSafeAllowWriteDirs 计算可安全授予 workspace-write 沙箱的写白名单目录（排除根目录与敏感目录）。
func ComputeSafeAllowWriteDirs(canonicalCWD string, blockedRoots []string) []string {
	if canonicalCWD == "" || isRootOrHome(canonicalCWD) {
		return nil
	}
	if acp.IsSensitivePath(canonicalCWD, blockedRoots) {
		return nil
	}
	return []string{canonicalCWD}
}

// BuildProfileKey 生成共享进程池隔离键：按 overridePath、sandboxMode 与工作区写边界（含 UNC 隔离）分池。
func BuildProfileKey(settings NormalizedSettings, canonicalCWD string, readOnly bool) string {
	sandbox := settings.SandboxMode
	if readOnly {
		sandbox = "read-only"
	}
	scope := "isolated"
	if sandbox == "workspace-write" && canonicalCWD != "" {
		scope = canonicalCWD
	} else if strings.HasPrefix(canonicalCWD, `\\`) || strings.HasPrefix(canonicalCWD, "//") {
		scope = "unc:" + canonicalCWD
	}
	return fmt.Sprintf("agy|%s|%s|%s", strings.TrimSpace(settings.OverridePath), sandbox, scope)
}

// MergeBlockedRoots 合并用户配置的敏感目录与宿主 resolve 下发的受保护目录。
func MergeBlockedRoots(userRoots, protectedDirs []string) []string {
	if len(userRoots) == 0 && len(protectedDirs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(userRoots)+len(protectedDirs))
	out := make([]string, 0, len(userRoots)+len(protectedDirs))
	for _, list := range [][]string{userRoots, protectedDirs} {
		for _, item := range list {
			t := strings.TrimSpace(item)
			if t != "" && !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	return out
}

func isWinDrivePrefix(p string) bool {
	return len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func isAbsOrWinPath(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) {
		return true
	}
	return isWinDrivePrefix(p)
}

func isRootOrHome(p string) bool {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return true
	}
	if isWinDrivePrefix(trimmed) {
		norm := strings.TrimRight(strings.ReplaceAll(trimmed, "/", `\`), `\`)
		if len(norm) <= 2 {
			return true
		}
		for _, envKey := range []string{"USERPROFILE", "HOME"} {
			if home := strings.TrimSpace(os.Getenv(envKey)); home != "" {
				homeNorm := strings.TrimRight(strings.ReplaceAll(home, "/", `\`), `\`)
				if strings.EqualFold(norm, homeNorm) {
					return true
				}
			}
		}
		return false
	}
	clean := filepath.Clean(trimmed)
	if clean == "/" || clean == "." || clean == `\` {
		return true
	}
	if len(clean) <= 3 && strings.Contains(clean, ":") {
		return true
	}
	for _, envKey := range []string{"HOME", "USERPROFILE"} {
		if home := strings.TrimSpace(os.Getenv(envKey)); home != "" {
			if filepath.Clean(home) == clean {
				return true
			}
		}
	}
	return false
}
