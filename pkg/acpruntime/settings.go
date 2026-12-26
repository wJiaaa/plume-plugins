// settings.go 实现单引擎 ACP 插件的路径覆盖、自动标题与可选 SSE 静默恢复设置读写、强校验、
// 工作区 CWD 与 ExtraRoots 规范化以及按配置指纹隔离的 profileKey 构造。
package acpruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	SettingKeyOverridePath              = "override_path"
	SettingKeyAutoTitleMode             = "auto_title_mode"
	SettingKeyDisconnectRecoveryEnabled = "disconnect_recovery_enabled"
	SettingKeyDisconnectMaxRetries      = "disconnect_max_retries"
	SettingKeySSEStallRecoveryEnabled   = "sse_stall_recovery_enabled"
	SettingKeySSEStallThresholdSec      = "sse_stall_threshold_sec"
	SettingKeySSEStallMaxRetries        = "sse_stall_max_retries"
	SettingKeyAutoCompactEnabled        = "auto_compact_enabled"
	SettingKeyAutoCompactThresholdPct   = "auto_compact_threshold_pct"

	DefaultDisconnectRecoveryEnabled = true
	DefaultDisconnectMaxRetries      = 2
	MinDisconnectMaxRetries          = 1
	MaxDisconnectMaxRetries          = 5

	DefaultSSEStallRecoveryEnabled = false
	DefaultSSEStallThresholdSec    = 180
	MinSSEStallThresholdSec        = 60
	MaxSSEStallThresholdSec        = 600
	DefaultSSEStallMaxRetries      = 2
	MinSSEStallMaxRetries          = 1
	MaxSSEStallMaxRetries          = 5

	DefaultAutoCompactEnabled      = false
	DefaultAutoCompactThresholdPct = 90
	MinAutoCompactThresholdPct     = 70
	MaxAutoCompactThresholdPct     = 95

	SessionKeyACPSession    = "acp_session"
	AutoTitleModeNativeOnly = "native_only"
	AutoTitleModeDedicated  = "dedicated"
	DefaultAutoTitleMode    = AutoTitleModeNativeOnly
)

// NormalizedSettings 描述校验归一化后的单引擎 ACP 插件设置快照。
type NormalizedSettings struct {
	OverridePath              string `json:"overridePath"`
	AutoTitleMode             string `json:"autoTitleMode"`
	DisconnectRecoveryEnabled bool   `json:"disconnectRecoveryEnabled"`
	DisconnectMaxRetries      int    `json:"disconnectMaxRetries"`
	SSEStallRecoveryEnabled   bool   `json:"sseStallRecoveryEnabled"`
	SSEStallThresholdSec      int    `json:"sseStallThresholdSec"`
	SSEStallMaxRetries        int    `json:"sseStallMaxRetries"`
	AutoCompactEnabled        bool   `json:"autoCompactEnabled"`
	AutoCompactThresholdPct   int    `json:"autoCompactThresholdPct"`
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

// ValidateDisconnectMaxRetries 校验单回合最大断连自动续连次数（0 归为默认值 2 次，允许 1–5 次）。
func ValidateDisconnectMaxRetries(n int) (int, error) {
	if n == 0 {
		return DefaultDisconnectMaxRetries, nil
	}
	if n < MinDisconnectMaxRetries || n > MaxDisconnectMaxRetries {
		return 0, errors.New(msgInvalidDisconnectMaxRetries(n))
	}
	return n, nil
}

// ValidateSSEStallThresholdSec 校验 SSE 静默自动恢复阈值（0 归为默认值 180 秒，允许 60–600 秒）。
func ValidateSSEStallThresholdSec(sec int) (int, error) {
	if sec == 0 {
		return DefaultSSEStallThresholdSec, nil
	}
	if sec < MinSSEStallThresholdSec || sec > MaxSSEStallThresholdSec {
		return 0, errors.New(msgInvalidSSEStallThreshold(sec))
	}
	return sec, nil
}

// ValidateSSEStallMaxRetries 校验单回合最大 SSE 静默自动恢复次数（0 归为默认值 2 次，允许 1–5 次）。
func ValidateSSEStallMaxRetries(n int) (int, error) {
	if n == 0 {
		return DefaultSSEStallMaxRetries, nil
	}
	if n < MinSSEStallMaxRetries || n > MaxSSEStallMaxRetries {
		return 0, errors.New(msgInvalidSSEStallMaxRetries(n))
	}
	return n, nil
}

// ValidateAutoCompactThresholdPct 校验主动代压上下文占用阈值百分比（0 归为默认值 90%，允许 70–95%）。
func ValidateAutoCompactThresholdPct(pct int) (int, error) {
	if pct == 0 {
		return DefaultAutoCompactThresholdPct, nil
	}
	if pct < MinAutoCompactThresholdPct || pct > MaxAutoCompactThresholdPct {
		return 0, errors.New(msgInvalidAutoCompactThreshold(pct))
	}
	return pct, nil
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

// NormalizeExtraRoots 规范化、去重并排序工作区附加目录，严格过滤含 * / ? 通配符或 NUL 的非法目录。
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
		AutoTitleMode:             DefaultAutoTitleMode,
		DisconnectRecoveryEnabled: DefaultDisconnectRecoveryEnabled,
		DisconnectMaxRetries:      DefaultDisconnectMaxRetries,
		SSEStallRecoveryEnabled:   DefaultSSEStallRecoveryEnabled,
		SSEStallThresholdSec:      DefaultSSEStallThresholdSec,
		SSEStallMaxRetries:        DefaultSSEStallMaxRetries,
		AutoCompactEnabled:        DefaultAutoCompactEnabled,
		AutoCompactThresholdPct:   DefaultAutoCompactThresholdPct,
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

func readBoolSetting(ctx context.Context, host *pluginsdk.Host, key string) (bool, bool) {
	if host == nil {
		return false, false
	}
	raw, ok, err := host.Settings().Get(ctx, key)
	if err != nil || !ok || len(raw) == 0 {
		return false, false
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, true
	}
	return false, false
}

func readIntSetting(ctx context.Context, host *pluginsdk.Host, key string) (int, bool) {
	if host == nil {
		return 0, false
	}
	raw, ok, err := host.Settings().Get(ctx, key)
	if err != nil || !ok || len(raw) == 0 {
		return 0, false
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n, true
	}
	return 0, false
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
		if raw := readStringSetting(ctx, host, SettingKeyOverridePath); raw != "" {
			if v, err := ValidateOverridePath(raw); err == nil {
				s.OverridePath = v
			}
		}
		if p.cfg.Engine.SupportsAutoTitle {
			if raw := readStringSetting(ctx, host, SettingKeyAutoTitleMode); raw != "" {
				if v, err := ValidateAutoTitleMode(raw); err == nil {
					s.AutoTitleMode = v
				}
			}
		}
		if enabled, ok := readBoolSetting(ctx, host, SettingKeyDisconnectRecoveryEnabled); ok {
			s.DisconnectRecoveryEnabled = enabled
		}
		if retries, ok := readIntSetting(ctx, host, SettingKeyDisconnectMaxRetries); ok {
			if v, err := ValidateDisconnectMaxRetries(retries); err == nil {
				s.DisconnectMaxRetries = v
			}
		}
		if p.cfg.Engine.SupportsSSEStallRecovery {
			if enabled, ok := readBoolSetting(ctx, host, SettingKeySSEStallRecoveryEnabled); ok {
				s.SSEStallRecoveryEnabled = enabled
			}
			if sec, ok := readIntSetting(ctx, host, SettingKeySSEStallThresholdSec); ok {
				if v, err := ValidateSSEStallThresholdSec(sec); err == nil {
					s.SSEStallThresholdSec = v
				}
			}
			if retries, ok := readIntSetting(ctx, host, SettingKeySSEStallMaxRetries); ok {
				if v, err := ValidateSSEStallMaxRetries(retries); err == nil {
					s.SSEStallMaxRetries = v
				}
			}
		}
		if _, _, canCompact := supportsCompactionDialect(p.cfg.Engine.Dialect); canCompact {
			if enabled, ok := readBoolSetting(ctx, host, SettingKeyAutoCompactEnabled); ok {
				s.AutoCompactEnabled = enabled
			}
			if pct, ok := readIntSetting(ctx, host, SettingKeyAutoCompactThresholdPct); ok {
				if v, err := ValidateAutoCompactThresholdPct(pct); err == nil {
					s.AutoCompactThresholdPct = v
				}
			}
		}
	}
	p.mu.Lock()
	cp := s
	p.cachedSettings = &cp
	p.mu.Unlock()
	return s
}

func (p *Plugin) saveSettings(ctx context.Context, host *pluginsdk.Host, next NormalizedSettings) (pathChanged bool, err error) {
	prev := p.getSettings(ctx, host)
	if host != nil {
		if err := host.Settings().Set(ctx, SettingKeyOverridePath, next.OverridePath); err != nil {
			return false, err
		}
		if p.cfg.Engine.SupportsAutoTitle {
			if err := host.Settings().Set(ctx, SettingKeyAutoTitleMode, next.AutoTitleMode); err != nil {
				return false, err
			}
		}
		if err := host.Settings().Set(ctx, SettingKeyDisconnectRecoveryEnabled, next.DisconnectRecoveryEnabled); err != nil {
			return false, err
		}
		if err := host.Settings().Set(ctx, SettingKeyDisconnectMaxRetries, next.DisconnectMaxRetries); err != nil {
			return false, err
		}
		if p.cfg.Engine.SupportsSSEStallRecovery {
			if err := host.Settings().Set(ctx, SettingKeySSEStallRecoveryEnabled, next.SSEStallRecoveryEnabled); err != nil {
				return false, err
			}
			if err := host.Settings().Set(ctx, SettingKeySSEStallThresholdSec, next.SSEStallThresholdSec); err != nil {
				return false, err
			}
			if err := host.Settings().Set(ctx, SettingKeySSEStallMaxRetries, next.SSEStallMaxRetries); err != nil {
				return false, err
			}
		}
		if _, _, canCompact := supportsCompactionDialect(p.cfg.Engine.Dialect); canCompact {
			if err := host.Settings().Set(ctx, SettingKeyAutoCompactEnabled, next.AutoCompactEnabled); err != nil {
				return false, err
			}
			if err := host.Settings().Set(ctx, SettingKeyAutoCompactThresholdPct, next.AutoCompactThresholdPct); err != nil {
				return false, err
			}
		}
	}
	p.mu.Lock()
	cp := next
	p.cachedSettings = &cp
	p.mu.Unlock()
	return prev.OverridePath != next.OverridePath, nil
}
