// kiro.go 定义 Kiro CLI 固定槽位预设与方言扩展：
// `--agent-engine=v3 --auth-method=cli`、whoami 首行 JSON 门控、禁止调 set_mode（改走 autopilot: on/off）、
// effortLevel 思考档位、_kiro/session/compact、_meta.kiro.agentSubtaskId 子代理分流与 usagePercentage 严格真窗口折算。
package presets

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
)

// KiroDialect 实现 Kiro CLI ACP 方言扩展。
type KiroDialect struct {
	acpkit.BaseDialect
}

var (
	_ acpkit.Dialect           = KiroDialect{}
	_ acpkit.AuthPolicyDialect = KiroDialect{}
	_ acpkit.MCPPolicyDialect  = KiroDialect{}
	_ acpkit.CompactionDialect = KiroDialect{}
	_ acpkit.ModePolicyDialect = KiroDialect{}
)

// DefaultKiroDialect 是全局无状态的 Kiro CLI 方言实例。
var DefaultKiroDialect = KiroDialect{
	BaseDialect: acpkit.BaseDialect{ProviderName: EngineKiro},
}

// ForbidsSetMode 返回 true：Kiro 的 mode 为 Agent 选单且切换会重置模型，严禁调用 session/set_mode。
func (KiroDialect) ForbidsSetMode() bool { return true }

// AcceptsUnadvertisedHTTPMCP 返回 false：Kiro 按 initialize 实际宣告能力协商 MCP。
func (KiroDialect) AcceptsUnadvertisedHTTPMCP() bool { return false }

// CompactMethod 返回 Kiro 专属会话压缩 RPC 方法。
func (KiroDialect) CompactMethod() string { return "_kiro/session/compact" }

// CompactSlashCommand 返回空串（Kiro 压缩走专属 RPC）。
func (KiroDialect) CompactSlashCommand() string { return "" }

// DisableAutoAuthenticate 返回 false。
func (KiroDialect) DisableAutoAuthenticate() bool { return false }

// IsAuthRequiredError 过滤 Kiro 模型不可用等非认证 -32000 错误，避免误判为登录失效。
func (KiroDialect) IsAuthRequiredError(err error) (bool, bool) {
	if err == nil {
		return false, false
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "model") &&
		(strings.Contains(lower, "unavailable") || strings.Contains(lower, "not found") ||
			strings.Contains(lower, "not available") || strings.Contains(lower, "invalid") ||
			strings.Contains(lower, "unsupported") || strings.Contains(lower, "not supported")) {
		return false, true
	}
	return false, false
}

// FilterSlashCommands 过滤 Kiro 内部维护命令 fetch_cloud_config 与 logout。
func (KiroDialect) FilterSlashCommands(cmds []acpkit.SlashCommand) []acpkit.SlashCommand {
	if len(cmds) == 0 {
		return []acpkit.SlashCommand{}
	}
	out := make([]acpkit.SlashCommand, 0, len(cmds))
	for _, cmd := range cmds {
		norm := strings.ToLower(strings.TrimLeft(strings.TrimSpace(cmd.Name), "/"))
		if norm == "" || norm == "logout" || norm == "fetch_cloud_config" {
			continue
		}
		out = append(out, cmd)
	}
	return out
}

// KiroAutopilotConfigOption 返回与 Plume 权限档位匹配的 Kiro autopilot 配置更新。
// 非 "auto" 权限时强制下发 configId:"autopilot", value:"off" 防止 Kiro 越权自执行。
func KiroAutopilotConfigOption(permissionMode string) acpkit.ConfigOptionSetValue {
	if strings.EqualFold(strings.TrimSpace(permissionMode), "auto") {
		return acpkit.NewSelectConfigValue("autopilot", "on")
	}
	return acpkit.NewSelectConfigValue("autopilot", "off")
}

// ExtractKiroSubtaskID 从 session/update 的 `_meta.kiro.agentSubtaskId` 提取 Kiro 子代理任务标识。
func ExtractKiroSubtaskID(raw map[string]any) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	meta, _ := raw["_meta"].(map[string]any)
	if len(meta) == 0 {
		return "", false
	}
	if kiroMeta, ok := meta["kiro"].(map[string]any); ok {
		if id := firstStr(kiroMeta, "agentSubtaskId", "subtaskId"); id != "" {
			return id, true
		}
	}
	if id := firstStr(meta, "kiro.agentSubtaskId", "agentSubtaskId"); id != "" {
		return id, true
	}
	return "", false
}

// ExtractKiroUsagePercentage 从 session_info_update._meta 的双路径提取 Kiro 上下文使用百分比（0..100）。
func ExtractKiroUsagePercentage(meta map[string]any) (float64, bool) {
	if len(meta) == 0 {
		return 0, false
	}
	tryExtract := func(m map[string]any) (float64, bool) {
		if m == nil {
			return 0, false
		}
		for _, k := range []string{"usagePercentage", "usage_percentage", "contextUsagePercentage"} {
			if raw, ok := m[k]; ok {
				if pct, valid := parseFinitePercent(raw); valid {
					return pct, true
				}
			}
		}
		return 0, false
	}
	if kiroMeta, ok := meta["kiro"].(map[string]any); ok {
		if pct, found := tryExtract(kiroMeta); found {
			return pct, true
		}
	}
	return tryExtract(meta)
}

// ComputeKiroContextEstimate 仅在已知真实 ContextWindow > 0 时将 usagePercentage 折算为 token 数；
// 当真实窗口未知时返回 ok=false，严禁伪造 WindowTokens=100！
func ComputeKiroContextEstimate(pct float64, knownContextWindow int) (usedTokens int, windowTokens int, ok bool) {
	if knownContextWindow <= 0 || math.IsNaN(pct) || math.IsInf(pct, 0) || pct < 0 {
		return 0, 0, false
	}
	if pct > 100 {
		pct = 100
	}
	used := int(math.Round(float64(knownContextWindow) * pct / 100.0))
	if used < 0 {
		used = 0
	}
	if used > knownContextWindow {
		used = knownContextWindow
	}
	return used, knownContextWindow, true
}

// CheckKiroWhoami 执行 `kiro-cli whoami --format json` 并仅解析首行 JSON，防止未登录时后续命令弹浏览器卡死。
func CheckKiroWhoami(
	ctx context.Context,
	overridePath string,
	spawnFn func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error),
) (loggedIn bool, account string, err error) {
	p := fixedPresets[EngineKiro]
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	outText, errText, runErr := runShortCommandOutput(ctx, spawnFn, enginekit.ProcessSpec{
		Binary:       p.Binary,
		OverridePath: strings.TrimSpace(overridePath),
		SearchHints:  p.SearchHints,
		Args:         []string{"whoami", "--format", "json"},
	}, 6*time.Second, 16*1024)
	firstLine := firstNonEmptyLine(outText)
	if firstLine != "" && strings.HasPrefix(firstLine, "{") {
		var doc map[string]any
		if json.Unmarshal([]byte(firstLine), &doc) == nil {
			if auth, ok := doc["authenticated"].(bool); ok && !auth {
				return false, "", fmt.Errorf("%s", p.FormatAuthError("kiro-cli whoami reported not authenticated"))
			}
			if auth, ok := doc["loggedIn"].(bool); ok && !auth {
				return false, "", fmt.Errorf("%s", p.FormatAuthError("kiro-cli whoami reported logged out"))
			}
			if acct := firstStr(doc, "email", "username", "account", "user", "sub"); acct != "" {
				return true, acct, nil
			}
			if runErr == nil {
				return true, "", nil
			}
		}
	}
	if runErr != nil {
		detail := strings.TrimSpace(errText)
		if detail == "" {
			detail = strings.TrimSpace(outText)
		}
		return false, "", fmt.Errorf("%s", p.FormatAuthError(detail))
	}
	return true, "", nil
}

// DiscoverKiroModelsViaCLI 在执行 `kiro-cli --list-models` 前强制运行 `kiro-cli whoami --format json`
// （仅解析首行 JSON），防止未登录时弹浏览器阻塞；成功时返回解析后的模型目录。
func DiscoverKiroModelsViaCLI(
	ctx context.Context,
	overridePath string,
	cli antigravity.VersionCheckResult,
	spawnFn func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error),
) (antigravity.DiscoveredCatalog, error) {
	if _, _, err := CheckKiroWhoami(ctx, overridePath, spawnFn); err != nil {
		return antigravity.DiscoveredCatalog{}, err
	}
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	p := fixedPresets[EngineKiro]
	outText, errText, err := runShortCommandOutput(ctx, spawnFn, enginekit.ProcessSpec{
		Binary:       p.Binary,
		OverridePath: strings.TrimSpace(overridePath),
		SearchHints:  p.SearchHints,
		Args:         []string{"--list-models"},
	}, 8*time.Second, 64*1024)
	if err != nil {
		detail := strings.TrimSpace(errText)
		if detail == "" {
			detail = err.Error()
		}
		if antigravity.IsUnauthorizedError(detail) {
			return antigravity.DiscoveredCatalog{}, fmt.Errorf("%s", p.FormatAuthError(detail))
		}
		return antigravity.DiscoveredCatalog{}, fmt.Errorf("kiro-cli --list-models failed: %s", detail)
	}
	models := ParseKiroListModels(outText)
	defID := ""
	if len(models) > 0 {
		defID = models[0].ID
	}
	return antigravity.DiscoveredCatalog{
		SchemaVersion:  antigravity.CatalogCacheSchemaVersion,
		EngineID:       EngineKiro,
		Fingerprint:    cli.Fingerprint,
		Version:        cli.Version,
		Models:         models,
		DefaultModelID: defID,
		FetchedAtMs:    time.Now().UnixMilli(),
	}, nil
}

// ParseKiroListModels 解析 `kiro-cli --list-models` 输出（兼容 JSON 与逐行文本列表）。
func ParseKiroListModels(raw string) []antigravity.DiscoveredModel {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		if models := parseModelListJSON(trimmed); len(models) > 0 {
			return models
		}
	}
	return parseModelListLines(trimmed, false)
}

func parseFinitePercent(v any) (float64, bool) {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 100 {
		return 0, false
	}
	return f, true
}

func firstNonEmptyLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

func buildKiroPreset() Preset {
	hints := []enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootHome, Subpath: ".local/bin"},
		{Root: enginekit.SearchHintRootLocalAppData, Subpath: "Kiro-Cli", OS: "windows"},
		{Root: enginekit.SearchHintRootOpt, Subpath: "homebrew/bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "darwin"},
		{Root: enginekit.SearchHintRootUsrLocal, Subpath: "bin", OS: "linux"},
	}
	return Preset{
		ID:                  EngineKiro,
		DisplayName:         "Kiro CLI (ACP)",
		Binary:              "kiro-cli",
		Args:                []string{"acp", "--agent-engine=v3", "--auth-method=cli"},
		SearchHints:         hints,
		AuthGuide:           "Run `kiro-cli login` in your terminal and retry.",
		SettingsOverrideKey: "override_path_kiro",
		Dialect:             DefaultKiroDialect,
		ClientCapabilitiesMeta: map[string]any{
			"kiro": map[string]any{
				"hooks": map[string]any{
					"enabled": true,
					"v2":      true,
				},
			},
		},
		LinksFileMentions: false,
		SupportsSteer:     false,
		SupportsPlanMode:  false,
		SupportsFork:      false,
		DisableSetMode:    true,
		CompactRPCMethod:  "_kiro/session/compact",
	}
}
