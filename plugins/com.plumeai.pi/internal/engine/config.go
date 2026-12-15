// Package engine 实现 Pi 外部引擎的设置校验、CLI 与模型/命令发现、工具审批评估及多动作回合协调。
//
// config.go 定义设置键常量、表单校验函数以及 Pi `<provider>/<modelId>` 模型标识编解码。
package engine

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.pi/internal/protocol"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// EngineID 是本插件在 manifest.json 中声明的外部引擎标识。
	EngineID = "pi"

	// 插件持久化设置键名。
	SettingsKeyOverridePath       = "overridePath"
	SettingsKeyDefaultThinking    = "defaultThinking"
	SettingsKeySandboxMode        = "sandboxMode"
	SettingsKeyProjectTrust       = "projectTrust"
	SettingsKeyEnableBridge       = "enableBridge"
	SettingsKeyLoadUserExtensions = "loadUserExtensions"
	SettingsKeyExtraArgs          = "extraArgs"

	// ModelCacheStoreKey 是模型目录缓存的持久化键名。
	ModelCacheStoreKey = "pi_model_catalog"
)

var validThinkingLevels = map[string]bool{
	"auto":    true,
	"off":     true,
	"minimal": true,
	"low":     true,
	"medium":  true,
	"high":    true,
	"xhigh":   true,
	"max":     true,
}

// ValidateOverridePath 校验可选自定义 `pi` 可执行文件路径（允许留空，非空须为绝对路径且不含控制字符）。
func ValidateOverridePath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", errors.New("override path contains invalid control characters")
	}
	if !filepath.IsAbs(trimmed) && !isWindowsAbsPath(trimmed) {
		return "", errors.New("override path must be an absolute file path")
	}
	return trimmed, nil
}

// ValidateDefaultThinking 校验默认思考强度设置值。
func ValidateDefaultThinking(raw string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" {
		return "auto", nil
	}
	if !validThinkingLevels[norm] {
		return "", fmt.Errorf("unsupported thinking level %q", raw)
	}
	return norm, nil
}

// ValidateSandboxMode 校验子进程沙箱模式设置值（workspace-write 或 none）。
func ValidateSandboxMode(raw string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" {
		return "workspace-write", nil
	}
	if norm != "workspace-write" && norm != "none" {
		return "", fmt.Errorf("unsupported sandbox mode %q", raw)
	}
	return norm, nil
}

// ValidateProjectTrust 校验项目配置信任策略（no-approve、saved 或 approve）。
func ValidateProjectTrust(raw string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "" {
		return "no-approve", nil
	}
	if norm != "no-approve" && norm != "saved" && norm != "approve" {
		return "", fmt.Errorf("unsupported project trust policy %q", raw)
	}
	return norm, nil
}

// ParseExtraArgsInput 将设置表单中的空白/引号分隔参数文本解析为参数切片。
func ParseExtraArgsInput(raw string) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	var args []string
	var cur strings.Builder
	var quote rune
	escaped := false

	for _, r := range s {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		switch r {
		case '\'', '"':
			quote = r
		case ' ', '\t', '\n', '\r':
			if cur.Len() > 0 {
				args = append(args, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if escaped || quote != 0 {
		return nil, errors.New("unclosed quote or trailing escape in extra args")
	}
	if cur.Len() > 0 {
		args = append(args, cur.String())
	}
	return args, nil
}

// FormatExtraArgsInput 将参数切片格式化回设置表单文本框展示字符串。
func FormatExtraArgsInput(args []string) string {
	if len(args) == 0 {
		return ""
	}
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if strings.ContainsAny(a, " \t\n\"'") {
			escaped := strings.ReplaceAll(a, `"`, `\"`)
			parts = append(parts, `"`+escaped+`"`)
		} else {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
}

// ValidateExtraArgs 校验附加参数数量与非法控制字符约束。
func ValidateExtraArgs(args []string) ([]string, error) {
	if len(args) > 32 {
		return nil, errors.New("extra args exceeds maximum of 32 items")
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.ContainsAny(a, "\x00\r\n") {
			return nil, errors.New("extra args contains invalid control characters")
		}
		if t := strings.TrimSpace(a); t != "" {
			out = append(out, t)
		}
	}
	return out, nil
}

// EncodeModelID 将 Pi 的 (provider, id) 无损编码为 Plume EngineModel.ModelID 字符串 `<provider>/<id>`。
// 即使 id 本身包含斜杠（例如 opencode-go/deepseek-v4.1-flash 或 openrouter/auto），也始终拼接一次 provider 前缀以保证 SplitModelID 按首个斜杠可逆还原。
func EncodeModelID(provider, id string) string {
	p := strings.TrimSpace(provider)
	m := strings.TrimSpace(id)
	if p == "" {
		return m
	}
	if m == "" {
		return p
	}
	return p + "/" + m
}

// SplitModelID 将 `<provider>/<id>` 拆分为 Pi set_model 所需的 (provider, modelId)。
func SplitModelID(encoded string) (provider, modelID string, ok bool) {
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" {
		return "", "", false
	}
	idx := strings.IndexByte(trimmed, '/')
	if idx <= 0 || idx >= len(trimmed)-1 {
		return "", trimmed, false
	}
	return strings.TrimSpace(trimmed[:idx]), strings.TrimSpace(trimmed[idx+1:]), true
}

// FormatModelDisplayName 构造清晰可读的多供应商模型展示名。
func FormatModelDisplayName(m protocol.PiModel) string {
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = strings.TrimSpace(m.ID)
	}
	prov := strings.TrimSpace(m.Provider)
	if prov != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(prov)) {
		name = name + " (" + prov + ")"
	}
	runes := []rune(name)
	if len(runes) > 120 {
		name = strings.TrimSpace(string(runes[:120]))
	}
	return name
}

// BuildThinkingOptions 为支持推理的 Pi 模型生成标准思考强度选项列表。
func BuildThinkingOptions(reasoning bool) []pluginapi.EngineThinkingOption {
	return BuildThinkingOptionsForModel(reasoning, nil)
}

// BuildThinkingOptionsForModel 按 Pi 模型元数据中的 thinkingLevelMap 生成精确思考强度选项；
// 若模型未声明 thinkingLevelMap，则回落至标准 off..max 档位。
func BuildThinkingOptionsForModel(reasoning bool, levelMap map[string]*string) []pluginapi.EngineThinkingOption {
	if !reasoning {
		return nil
	}
	all := []pluginapi.EngineThinkingOption{
		{ID: "off", Label: "Off"},
		{ID: "minimal", Label: "Minimal"},
		{ID: "low", Label: "Low"},
		{ID: "medium", Label: "Medium"},
		{ID: "high", Label: "High"},
		{ID: "xhigh", Label: "XHigh"},
		{ID: "max", Label: "Max"},
	}
	var out []pluginapi.EngineThinkingOption
	if len(levelMap) > 0 {
		for _, opt := range all {
			if ptr := levelMap[opt.ID]; ptr != nil && strings.TrimSpace(*ptr) != "" {
				out = append(out, opt)
			}
		}
	}
	if len(out) == 0 {
		out = all
	}
	defaultIdx := -1
	for i, opt := range out {
		if opt.ID == "medium" {
			defaultIdx = i
			break
		}
	}
	if defaultIdx < 0 {
		for i, opt := range out {
			if opt.ID != "off" {
				defaultIdx = i
				break
			}
		}
	}
	if defaultIdx >= 0 {
		out[defaultIdx].IsDefault = true
	}
	return out
}

// MapPiModel 将单个 PiModel 转换为 Plume v2.2 EngineModel。
func MapPiModel(m protocol.PiModel) (pluginapi.EngineModel, bool) {
	modelID := EncodeModelID(m.Provider, m.ID)
	if modelID == "" {
		return pluginapi.EngineModel{}, false
	}
	supportsImages := false
	for _, in := range m.Input {
		if strings.EqualFold(strings.TrimSpace(in), "image") {
			supportsImages = true
			break
		}
	}
	return pluginapi.EngineModel{
		EngineID:         EngineID,
		ModelID:          modelID,
		Name:             FormatModelDisplayName(m),
		ContextWindow:    max(0, m.ContextWindow),
		MaxOutputTokens:  max(0, m.MaxTokens),
		SupportsThinking: m.Reasoning,
		SupportsImages:   supportsImages,
		SupportsTools:    true,
		ThinkingOptions:  BuildThinkingOptionsForModel(m.Reasoning, m.ThinkingLevelMap),
	}, true
}

// NormalizeThinkingEffort 将 Plume 请求或设置中的思考强度规范化为 Pi 支持的等级（空或 auto 返回 ""）。
func NormalizeThinkingEffort(reqEffort, defaultEffort string) string {
	cand := strings.ToLower(strings.TrimSpace(reqEffort))
	if cand == "" || cand == "auto" {
		cand = strings.ToLower(strings.TrimSpace(defaultEffort))
	}
	switch cand {
	case "none":
		return "off"
	case "off", "minimal", "low", "medium", "high", "xhigh", "max":
		return cand
	default:
		return ""
	}
}

func isWindowsAbsPath(p string) bool {
	if len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return strings.HasPrefix(p, `\\`)
}
