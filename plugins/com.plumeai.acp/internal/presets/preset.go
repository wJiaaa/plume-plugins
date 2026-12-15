// Package presets 定义 com.plumeai.acp 严格锁定的 5 个固定 ACP 引擎槽位预设与对应协议方言：
// antigravity、gemini、opencode、kiro、qwen（零 custom / Copilot / Cursor 槽位）。
package presets

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
)

const (
	EngineAntigravity = antigravity.EngineID
	EngineGemini      = "gemini"
	EngineOpenCode    = "opencode"
	EngineKiro        = "kiro"
	EngineQwen        = "qwen"
)

// Preset 描述单个固定 ACP 引擎槽位的声明式启动参数、搜索路径、能力边界与协议方言。
type Preset struct {
	ID                          string
	DisplayName                 string
	Binary                      string
	Args                        []string
	SearchHints                 []enginekit.BinarySearchHint
	Env                         map[string]string
	StripEnv                    []string
	MinVersion                  string
	AuthGuide                   string
	SettingsOverrideKey         string
	Dialect                     acpkit.Dialect
	ClientCapabilitiesMeta      map[string]any
	LinksFileMentions           bool
	SupportsSteer               bool
	SupportsPlanMode            bool
	SupportsFork                bool
	KeepsEverySession           bool
	DeleteProbeSession          bool
	DisableAutoAuthenticate     bool
	DisableSetMode              bool
	DisableLegacySetModel       bool
	AcceptsUnadvertisedHTTPMCP  bool
	ApplyAntigravityPromptRules bool
	ForceExplicitDefaultOnAsk   bool
	CompactCommand              string
	CompactRPCMethod            string
	HasQuotaMeter               bool
}

var fixedOrder = []string{
	EngineAntigravity,
	EngineGemini,
	EngineOpenCode,
	EngineKiro,
	EngineQwen,
}

var fixedPresets = map[string]Preset{
	EngineAntigravity: buildAntigravityPreset(),
	EngineGemini:      buildGeminiPreset(),
	EngineOpenCode:    buildOpenCodePreset(),
	EngineKiro:        buildKiroPreset(),
	EngineQwen:        buildQwenPreset(),
}

// All 按固定顺序返回全部 5 个 ACP 引擎预设副本。
func All() []Preset {
	out := make([]Preset, 0, len(fixedOrder))
	for _, id := range fixedOrder {
		out = append(out, fixedPresets[id])
	}
	return out
}

// IDs 返回全部 5 个固定 ACP 引擎 ID 的有序副本。
func IDs() []string {
	return append([]string(nil), fixedOrder...)
}

// ByID 按引擎 ID 精确查找固定预设（空 ID 不自动回退，调用方显式决策）。
func ByID(id string) (Preset, bool) {
	p, ok := fixedPresets[strings.ToLower(strings.TrimSpace(id))]
	return p, ok
}

// Default 返回默认主引擎预设（antigravity）。
func Default() Preset {
	return fixedPresets[EngineAntigravity]
}

// ResolveBinarySpec 构造该预设对应的零子进程二进制解析规格。
func (p Preset) ResolveBinarySpec(overridePath string) enginekit.ResolveBinarySpec {
	return enginekit.ResolveBinarySpec{
		Binary:       p.Binary,
		OverridePath: strings.TrimSpace(overridePath),
		SearchHints:  append([]enginekit.BinarySearchHint(nil), p.SearchHints...),
	}
}

// BuildProcessSpec 构造该预设用于常规对话回合的直跑进程启动规格。
func (p Preset) BuildProcessSpec(overridePath, cwd string) enginekit.ProcessSpec {
	if p.ID == EngineAntigravity {
		return antigravity.BuildProcessSpec(antigravity.LaunchOptions{
			OverridePath: overridePath,
			CWD:          cwd,
		})
	}
	env := make(map[string]string, len(p.Env))
	for k, v := range p.Env {
		env[k] = v
	}
	return enginekit.ProcessSpec{
		Binary:       p.Binary,
		OverridePath: strings.TrimSpace(overridePath),
		SearchHints:  append([]enginekit.BinarySearchHint(nil), p.SearchHints...),
		Args:         append([]string(nil), p.Args...),
		CWD:          strings.TrimSpace(cwd),
		Env:          env,
		StripEnv:     append([]string(nil), p.StripEnv...),
	}
}

// BuildProbeProcessSpec 构造用于模型探测/单轮推理的隔离进程启动规格。
func (p Preset) BuildProbeProcessSpec(overridePath string) enginekit.ProcessSpec {
	if p.ID == EngineAntigravity {
		return antigravity.BuildIsolatedProbeProcessSpec(overridePath)
	}
	spec := p.BuildProcessSpec(overridePath, "")
	spec.IsolatedTempDir = true
	return spec
}

// BuildClientCapabilities 构造该预设的 initialize ClientCapabilities（合并方言专属 _meta）。
func (p Preset) BuildClientCapabilities() *acpkit.ClientCapabilities {
	caps := acpkit.DefaultClientCapabilities()
	if len(p.ClientCapabilitiesMeta) > 0 {
		if caps.Meta == nil {
			caps.Meta = make(map[string]any, len(p.ClientCapabilitiesMeta))
		}
		for k, v := range p.ClientCapabilitiesMeta {
			caps.Meta[k] = v
		}
	}
	return &caps
}

// LaunchConfigFingerprint 生成包含引擎 ID、二进制指纹、路径覆盖与启动参数的零凭据配置指纹。
func (p Preset) LaunchConfigFingerprint(binaryFingerprint, overridePath string) string {
	h := sha256.New()
	h.Write([]byte(p.ID))
	h.Write([]byte{0})
	h.Write([]byte(p.Binary))
	h.Write([]byte{0})
	h.Write([]byte(strings.Join(p.Args, "\x1f")))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(overridePath)))
	h.Write([]byte{0})
	h.Write([]byte(strings.TrimSpace(binaryFingerprint)))
	return p.ID + ":" + hex.EncodeToString(h.Sum(nil)[:8])
}

// FormatAuthError 返回始终携带 unauthorized 关键词与引擎专属登录引导的脱敏错误文本，供 Plume 快捷设置卡识别。
func (p Preset) FormatAuthError(detail string) string {
	guide := strings.TrimSpace(p.AuthGuide)
	clean := strings.TrimSpace(antigravity.RedactVerificationTokens(detail))
	if guide == "" {
		guide = fmt.Sprintf("Authenticate %s CLI in your terminal and retry.", p.DisplayName)
	}
	if clean != "" {
		if strings.Contains(strings.ToLower(clean), "unauthorized") {
			return fmt.Sprintf("%s (%s)", clean, guide)
		}
		return fmt.Sprintf("unauthorized (%s): %s. %s", p.DisplayName, clean, guide)
	}
	return fmt.Sprintf("unauthorized (%s): %s", p.DisplayName, guide)
}
