// preset.go 定义 Gemini CLI 独立 ACP 插件的预设、版本门禁（>= 0.68.0）、
// 合成默认模型目录（严禁开临时会话）与 stdout OAuth 劫持/429/模型错误分类。
package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	PluginID         = "com.plumeai.gemini"
	PluginVersion    = "0.1.3"
	EngineID         = "gemini"
	SettingsSlotID   = "gemini-settings"
	GeminiMinVersion = "0.68.0"
)

// GeminiDialect 实现 Gemini CLI ACP 方言扩展。
type GeminiDialect struct {
	acpkit.BaseDialect
}

var (
	_ acpkit.Dialect          = GeminiDialect{}
	_ acpkit.ModeHintDialect  = GeminiDialect{}
	_ acpkit.MCPPolicyDialect = GeminiDialect{}
)

// DefaultGeminiDialect 是全局无状态的 Gemini CLI 方言实例。
var DefaultGeminiDialect = GeminiDialect{
	BaseDialect: acpkit.BaseDialect{ProviderName: EngineID},
}

// PlanModeID 返回 Gemini CLI 的只读 Plan 模式标识。
func (GeminiDialect) PlanModeID() string { return "plan" }

// DefaultModeID 返回 Gemini CLI 的默认审批模式标识。
func (GeminiDialect) DefaultModeID() string { return "default" }

// AcceptsUnadvertisedHTTPMCP 返回 false：Gemini CLI 仅在显式宣告时使用 HTTP MCP。
func (GeminiDialect) AcceptsUnadvertisedHTTPMCP() bool { return false }

func geminiEngineSpec() acpruntime.EngineSpec {
	return acpruntime.EngineSpec{
		ID:                EngineID,
		DisplayName:       "Gemini CLI (ACP)",
		Binary:            "gemini",
		Args:              []string{"--acp", "--approval-mode", "default"},
		SearchHints:       acpruntime.CommonUserCLIHints(),
		Env:               map[string]string{"NO_BROWSER": "true"},
		MinVersion:        GeminiMinVersion,
		AuthGuide:         "Run `gemini` in your terminal and execute `/auth` to sign in.",
		AuthGuideZh:       msgGeminiAuthGuideZh,
		AuthGuideEn:       "Run `gemini` in your terminal and execute `/auth` to sign in.",
		LoginCommand:      "gemini",
		Dialect:           DefaultGeminiDialect,
		LinksFileMentions: true,
		SupportsSteer:     false,
		SupportsPlanMode:  true,
		SupportsFork:      false,
		SupportsAutoTitle: false,
		KeepsEverySession: true,
	}
}

// BuildConfig 组装 com.plumeai.gemini 插件交给共享 acpruntime 的完整配置。
func BuildConfig(opts acpruntime.Options) acpruntime.Config {
	spec := geminiEngineSpec()
	return acpruntime.Config{
		Identity: pluginapi.Identity{
			ID:      PluginID,
			Version: PluginVersion,
			API:     pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11},
		},
		ToolConcurrency:    acpruntime.DefaultToolConcurrency,
		SettingsSlotID:     SettingsSlotID,
		SettingsTitleZh:    "Gemini CLI (ACP)",
		SettingsTitleEn:    "Gemini CLI (ACP)",
		SettingsSubtitleZh: msgGeminiSettingsSubtitleZh,
		SettingsSubtitleEn: "Trusted direct-execution Google Gemini CLI via ACP",
		SettingsIcon:       "gemini",
		SettingsPriority:   21,
		Engine:             spec,
		Hooks: acpruntime.EngineHooks{
			CheckVersion: CheckGeminiVersion,
			DiscoverModels: func(_ context.Context, _ string, cli acpruntime.VersionCheckResult, _ acpruntime.SpawnFunc) (acpruntime.DiscoveredCatalog, bool, error) {
				return DefaultGeminiCatalog(cli), true, nil
			},
			FormatError: func(err error, _, _ string) (string, bool, bool) {
				if err == nil {
					return "", false, false
				}
				classified := ClassifyGeminiError(acpruntime.RedactVerificationTokens(err.Error()))
				isAuth := strings.Contains(strings.ToLower(classified), "unauthorized")
				return classified, isAuth, true
			},
		},
		Options: opts,
	}
}

// DetectGeminiStdoutOAuthHijack 检测未登录时 Gemini CLI 向 stdout 输出 OAuth URL 劫持 JSON-RPC 流的特征。
func DetectGeminiStdoutOAuthHijack(rawLine string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawLine))
	if lower == "" || strings.HasPrefix(lower, "{") {
		return false
	}
	return strings.Contains(lower, "accounts.google.com/o/oauth2") ||
		strings.Contains(lower, "please visit the following url") ||
		strings.Contains(lower, "open this url in your browser") ||
		strings.Contains(lower, "authenticate with google")
}

// ClassifyGeminiError 分类 Gemini CLI 常见 401 鉴权、429 限流与未知模型错误，保留 Plume 宿主识别关键字。
func ClassifyGeminiError(raw string) string {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	spec := geminiEngineSpec()
	if DetectGeminiStdoutOAuthHijack(trimmed) ||
		acpruntime.IsUnauthorizedError(trimmed) ||
		strings.Contains(lower, "api_key_invalid") ||
		strings.Contains(lower, "permission_denied") {
		return spec.FormatAuthError(trimmed)
	}
	if strings.Contains(lower, "429") || strings.Contains(lower, "resource_exhausted") || strings.Contains(lower, "rate limit") {
		return fmt.Sprintf("Gemini CLI rate limited (429): %s", trimmed)
	}
	if strings.Contains(lower, "model") && (strings.Contains(lower, "not found") || strings.Contains(lower, "unknown") || strings.Contains(lower, "invalid")) {
		return fmt.Sprintf("model not found: %s", trimmed)
	}
	return trimmed
}

// CheckGeminiVersion 通过 `gemini --version` 校验本机 Gemini CLI 版本 >= 0.68.0（不开设任何持久会话）。
func CheckGeminiVersion(
	ctx context.Context,
	overridePath string,
	resolveFn acpruntime.ResolveFunc,
	spawnFn acpruntime.SpawnFunc,
) (acpruntime.VersionCheckResult, error) {
	spec := geminiEngineSpec()
	if resolveFn == nil {
		resolveFn = enginekit.ResolveBinary
	}
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	resolved, err := resolveFn(ctx, spec.ResolveBinarySpec(overridePath))
	if err != nil {
		return acpruntime.VersionCheckResult{}, err
	}
	res := acpruntime.VersionCheckResult{
		Found:       resolved.Found,
		Path:        resolved.Path,
		Fingerprint: resolved.Fingerprint,
		SSHEnvVar:   resolved.SSHEnvVar,
		Platform:    resolved.Platform,
	}
	if !resolved.Found {
		res.Error = fmt.Sprintf("gemini CLI not found on PATH (requires >= %s)", GeminiMinVersion)
		return res, nil
	}
	outText, errText, err := acpruntime.RunShortCommandOutput(ctx, spawnFn, enginekit.ProcessSpec{
		Binary:       spec.Binary,
		OverridePath: strings.TrimSpace(overridePath),
		SearchHints:  spec.SearchHints,
		Args:         []string{"--version"},
		Env:          map[string]string{"NO_BROWSER": "true"},
	}, 8*time.Second, 32*1024)
	if err != nil {
		res.Error = fmt.Sprintf("failed to check gemini --version: %v", err)
		return res, nil
	}
	ver := acpruntime.ParseVersionOutput(outText)
	if ver == "" {
		ver = acpruntime.ParseVersionOutput(errText)
	}
	if ver == "" {
		res.Error = fmt.Sprintf("unable to parse gemini CLI version (requires >= %s)", GeminiMinVersion)
		return res, nil
	}
	res.Version = ver
	cmp, cmpErr := acpruntime.CompareSemver(ver, GeminiMinVersion)
	if cmpErr != nil || cmp < 0 {
		res.Error = fmt.Sprintf("gemini CLI %s is older than required %s; upgrade gemini-cli and retry", ver, GeminiMinVersion)
		return res, nil
	}
	res.Supported = true
	return res, nil
}

// DefaultGeminiCatalog 返回不触发持久会话创建的 Gemini CLI 合成默认模型条目（ModelID:"default"）。
func DefaultGeminiCatalog(cli acpruntime.VersionCheckResult) acpruntime.DiscoveredCatalog {
	return acpruntime.DiscoveredCatalog{
		SchemaVersion:  acpruntime.CatalogCacheSchemaVersion,
		EngineID:       EngineID,
		Fingerprint:    cli.Fingerprint,
		Version:        cli.Version,
		DefaultModelID: "default",
		Models: []acpruntime.DiscoveredModel{
			{ID: "default", Name: "Default", SupportsVision: true},
		},
		FetchedAtMs: time.Now().UnixMilli(),
	}
}
