// settings.go 实现 5 个固定 ACP 引擎槽位的路径覆盖与自动标题设置读写、强校验、
// 工作区 CWD 与 ExtraRoots 规范化以及按 engineID + 配置指纹隔离的 profileKey 构造。
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/presets"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	SettingKeyOverridePath         = "override_path"
	SettingKeyOverridePathGemini   = "override_path_gemini"
	SettingKeyOverridePathOpenCode = "override_path_opencode"
	SettingKeyOverridePathKiro     = "override_path_kiro"
	SettingKeyOverridePathQwen     = "override_path_qwen"
	SettingKeyAutoTitleMode        = "auto_title_mode"

	StoreKeyUsageSnapshot   = "usage_snapshot"
	SessionKeyACPSession    = "acp_session"
	AutoTitleModeNativeOnly = "native_only"
	AutoTitleModeDedicated  = "dedicated"
	DefaultAutoTitleMode    = AutoTitleModeNativeOnly
)

// NormalizedSettings 描述校验归一化后的 5 槽位插件设置快照（无旧沙箱/权限/黑名单字段）。
type NormalizedSettings struct {
	OverridePath         string `json:"overridePath"`
	OverridePathGemini   string `json:"overridePathGemini,omitempty"`
	OverridePathOpenCode string `json:"overridePathOpenCode,omitempty"`
	OverridePathKiro     string `json:"overridePathKiro,omitempty"`
	OverridePathQwen     string `json:"overridePathQwen,omitempty"`
	AutoTitleMode        string `json:"autoTitleMode"`
}

// OverridePathFor 按固定引擎 ID 返回对应的 CLI 覆盖路径。
func (s NormalizedSettings) OverridePathFor(engineID string) string {
	switch strings.ToLower(strings.TrimSpace(engineID)) {
	case presets.EngineAntigravity, "":
		return strings.TrimSpace(s.OverridePath)
	case presets.EngineGemini:
		return strings.TrimSpace(s.OverridePathGemini)
	case presets.EngineOpenCode:
		return strings.TrimSpace(s.OverridePathOpenCode)
	case presets.EngineKiro:
		return strings.TrimSpace(s.OverridePathKiro)
	case presets.EngineQwen:
		return strings.TrimSpace(s.OverridePathQwen)
	default:
		return ""
	}
}

// SetOverridePathFor 设置指定固定引擎槽位的 CLI 覆盖路径。
func (s *NormalizedSettings) SetOverridePathFor(engineID, pathVal string) {
	v := strings.TrimSpace(pathVal)
	switch strings.ToLower(strings.TrimSpace(engineID)) {
	case presets.EngineAntigravity, "":
		s.OverridePath = v
	case presets.EngineGemini:
		s.OverridePathGemini = v
	case presets.EngineOpenCode:
		s.OverridePathOpenCode = v
	case presets.EngineKiro:
		s.OverridePathKiro = v
	case presets.EngineQwen:
		s.OverridePathQwen = v
	}
}

// ChangedEngineIDs 比较新旧设置快照，返回覆盖路径发生变化的固定引擎 ID 列表（仅退休受影响引擎池）。
func ChangedEngineIDs(prev, next NormalizedSettings) []string {
	var changed []string
	for _, id := range presets.IDs() {
		if prev.OverridePathFor(id) != next.OverridePathFor(id) {
			changed = append(changed, id)
		}
	}
	return changed
}

// ValidateOverridePath 校验可选 CLI 覆盖路径（空串允许，非空须为绝对路径且不含控制字符/相对穿越）。
func ValidateOverridePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", errors.New(msgOverridePathControlChar)
	}
	if !isAbsOrWinPath(trimmed) {
		return "", errors.New(msgOverridePathMustBeAbs)
	}
	for _, seg := range strings.Split(strings.ReplaceAll(trimmed, `\`, "/"), "/") {
		if seg == ".." {
			return "", errors.New(msgOverridePathDotDot)
		}
	}
	return trimmed, nil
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
		return "", errors.New(msgUnsupportedAutoTitleMode(v))
	}
}

func isAbsOrWinPath(p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return true
	}
	if len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return false
}

// CanonicalizeWorkspaceCWD 委托 enginekit.CanonicalizeWorkspacePath 规范化工作区绝对路径。
func CanonicalizeWorkspaceCWD(raw string) string {
	return enginekit.CanonicalizeWorkspacePath(raw)
}

// NormalizeExtraRoots 规范化、去重并排序工作区附加目录，严格过滤含 * / ? 通配符或 NUL 的非法目录（防 OpenCode -32602）。
func NormalizeExtraRoots(canonicalCWD string, raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	if canonicalCWD != "" {
		seen[canonicalCWD] = struct{}{}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || strings.ContainsAny(trimmed, "*?\x00\r\n") {
			continue
		}
		canon := CanonicalizeWorkspaceCWD(trimmed)
		if canon == "" || strings.ContainsAny(canon, "*?\x00") {
			continue
		}
		if _, dup := seen[canon]; dup {
			continue
		}
		seen[canon] = struct{}{}
		out = append(out, canon)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

// BuildProfileKey 按引擎 ID、启动配置指纹、规范化 CWD 与附加根目录生成隔离连接池 profileKey。
func BuildProfileKey(engineID, launchFingerprint, canonicalCWD string, extraRoots []string) string {
	h := sha256.New()
	h.Write([]byte(strings.ToLower(strings.TrimSpace(engineID))))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(launchFingerprint)))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(canonicalCWD)))
	for _, r := range extraRoots {
		h.Write([]byte{0})
		h.Write([]byte(r))
	}
	return strings.ToLower(strings.TrimSpace(engineID)) + ":" + hex.EncodeToString(h.Sum(nil)[:8])
}

func defaultSettings() NormalizedSettings {
	return NormalizedSettings{
		AutoTitleMode: DefaultAutoTitleMode,
	}
}

func readStringSetting(ctx context.Context, host *pluginsdk.Host, key string) string {
	if host == nil {
		return ""
	}
	raw, ok, err := host.Settings().Get(ctx, key)
	if err != nil || !ok || len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	return ""
}

func (p *Plugin) getSettings(ctx context.Context, host *pluginsdk.Host) NormalizedSettings {
	p.mu.Lock()
	if p.cachedSettings != nil {
		cp := *p.cachedSettings
		p.mu.Unlock()
		return cp
	}
	p.mu.Unlock()

	s := defaultSettings()
	if host != nil {
		for _, preset := range presets.All() {
			if raw := readStringSetting(ctx, host, preset.SettingsOverrideKey); raw != "" {
				if v, err := ValidateOverridePath(raw); err == nil {
					s.SetOverridePathFor(preset.ID, v)
				}
			}
		}
		if raw := readStringSetting(ctx, host, SettingKeyAutoTitleMode); raw != "" {
			if v, err := ValidateAutoTitleMode(raw); err == nil {
				s.AutoTitleMode = v
			}
		}
	}
	p.mu.Lock()
	cp := s
	p.cachedSettings = &cp
	p.mu.Unlock()
	return s
}

func (p *Plugin) saveSettings(ctx context.Context, host *pluginsdk.Host, next NormalizedSettings) ([]string, error) {
	prev := p.getSettings(ctx, host)
	if host != nil {
		for _, preset := range presets.All() {
			if err := host.Settings().Set(ctx, preset.SettingsOverrideKey, next.OverridePathFor(preset.ID)); err != nil {
				return nil, err
			}
		}
		if err := host.Settings().Set(ctx, SettingKeyAutoTitleMode, next.AutoTitleMode); err != nil {
			return nil, err
		}
	}
	p.mu.Lock()
	cp := next
	p.cachedSettings = &cp
	p.mu.Unlock()
	return ChangedEngineIDs(prev, next), nil
}

func sessionStoreKeyForEngine(engineID string) string {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" || id == presets.EngineAntigravity {
		return SessionKeyACPSession
	}
	return SessionKeyACPSession + "_" + id
}

func catalogStoreKeyForEngine(engineID string) string {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" || id == presets.EngineAntigravity {
		return "catalog_cache"
	}
	return "catalog_cache_" + id
}
