// types.go 定义换肤工坊皮肤模型、12 个基础色角色、RGBA 语义色与错误码（纯 Go 标准库，零 UI 依赖）。
package skin

import (
	"errors"
	"fmt"
)

// ColorKeys 固定定义一套 Plume 数据皮肤所需的 12 个基础颜色角色顺序。
var ColorKeys = []string{
	"bgRoot",
	"bgMain",
	"bgSidebar",
	"bgElevated",
	"bgHover",
	"bgActive",
	"textPrimary",
	"textSecondary",
	"textTertiary",
	"accent",
	"accentDim",
	"border",
}

// SkinColors 存储一套皮肤的全部 12 个基础颜色（规范为大写 #RRGGBB）。
type SkinColors struct {
	BgRoot        string `json:"bgRoot"`
	BgMain        string `json:"bgMain"`
	BgSidebar     string `json:"bgSidebar"`
	BgElevated    string `json:"bgElevated"`
	BgHover       string `json:"bgHover"`
	BgActive      string `json:"bgActive"`
	TextPrimary   string `json:"textPrimary"`
	TextSecondary string `json:"textSecondary"`
	TextTertiary  string `json:"textTertiary"`
	Accent        string `json:"accent"`
	AccentDim     string `json:"accentDim"`
	Border        string `json:"border"`
}

// Backdrop 描述窗口外圈与停靠侧栏的 160° 斜向渐变底纹。
type Backdrop struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// MarkdownSuggestion 描述皮肤附带的受控阅读排版建议（仅在用户主动启用跟随皮肤时生效）。
type MarkdownSuggestion struct {
	Preset        string `json:"preset"`
	InlineStyle   string `json:"inlineStyle,omitempty"`
	InlineTintPct *int   `json:"inlineTintPct,omitempty"`
	CodeStyle     string `json:"codeStyle,omitempty"`
	LineHeightPct *int   `json:"lineHeightPct,omitempty"`
}

// Clone 返回 MarkdownSuggestion 的深拷贝。
func (m *MarkdownSuggestion) Clone() *MarkdownSuggestion {
	if m == nil {
		return nil
	}
	cp := *m
	if m.InlineTintPct != nil {
		v := *m.InlineTintPct
		cp.InlineTintPct = &v
	}
	if m.LineHeightPct != nil {
		v := *m.LineHeightPct
		cp.LineHeightPct = &v
	}
	return &cp
}

// Valid 报告阅读排版建议是否满足宿主预设、枚举与区间白名单约束。
func (m MarkdownSuggestion) Valid() bool {
	switch m.Preset {
	case "airy", "codex", "minimal", "compact":
	default:
		return false
	}
	switch m.InlineStyle {
	case "", "none", "tint", "pill", "outline":
	default:
		return false
	}
	if m.InlineTintPct != nil {
		v := *m.InlineTintPct
		if v < 0 || v > 14 {
			return false
		}
		if m.InlineStyle == "none" && v != 0 {
			return false
		}
	}
	switch m.CodeStyle {
	case "", "card", "floating", "borderless", "terminal":
	default:
		return false
	}
	if m.LineHeightPct != nil {
		v := *m.LineHeightPct
		if v < 145 || v > 195 {
			return false
		}
	}
	return true
}

// Skin 是可共享、可导入导出的声明式皮肤数据（不包含内部 ID 与 builtin 标记）。
type Skin struct {
	Name     string              `json:"name"`
	Base     string              `json:"base"`
	Colors   SkinColors          `json:"colors"`
	Backdrop *Backdrop           `json:"backdrop,omitempty"`
	Tokens   map[string]string   `json:"tokens,omitempty"`
	Markdown *MarkdownSuggestion `json:"markdown,omitempty"`
}

// StudioSkin 是皮肤库内保存的完整作品条目（内置预设或用户自定义作品）。
type StudioSkin struct {
	ID       string              `json:"id"`
	Builtin  bool                `json:"builtin"`
	Name     string              `json:"name"`
	Base     string              `json:"base"`
	Colors   SkinColors          `json:"colors"`
	Backdrop *Backdrop           `json:"backdrop,omitempty"`
	Tokens   map[string]string   `json:"tokens,omitempty"`
	Markdown *MarkdownSuggestion `json:"markdown,omitempty"`
}

// ToSkin 剥离内部 id/builtin 字段，导出用于分享或复验的纯数据 Skin 副本。
func (s StudioSkin) ToSkin() Skin {
	out := Skin{
		Name:     s.Name,
		Base:     s.Base,
		Colors:   s.Colors,
		Markdown: s.Markdown.Clone(),
	}
	if s.Backdrop != nil {
		cp := *s.Backdrop
		out.Backdrop = &cp
	}
	if len(s.Tokens) > 0 {
		out.Tokens = make(map[string]string, len(s.Tokens))
		for k, v := range s.Tokens {
			out.Tokens[k] = v
		}
	}
	return out
}

// Clone 返回 StudioSkin 的深拷贝，防止调用方误改内部状态。
func (s StudioSkin) Clone() StudioSkin {
	out := s
	out.Markdown = s.Markdown.Clone()
	if s.Backdrop != nil {
		cp := *s.Backdrop
		out.Backdrop = &cp
	}
	if len(s.Tokens) > 0 {
		out.Tokens = make(map[string]string, len(s.Tokens))
		for k, v := range s.Tokens {
			out.Tokens[k] = v
		}
	}
	return out
}

// RGBA 是零 UI 依赖的规范 sRGB 颜色值（通道 0..255，Alpha 0..1）。
type RGBA struct {
	R uint8
	G uint8
	B uint8
	A float32
}

// ResolvedTokens 是单套皮肤完成 12 色映射与细粒度 tokens 覆写求值后的最终语义色、圆角与代码排版集合。
type ResolvedTokens struct {
	Colors            map[string]RGBA
	HasRadiusBtn      bool
	RadiusBtn         float32
	HasRadiusPan      bool
	RadiusPanel       float32
	HasCodeSize       bool
	CodeSize          float32
	HasCodeLineHeight bool
	CodeLineHeight    float32
	HasCodeTracking   bool
	CodeTrackingEm    float32
}

// ErrorCode 是稳定的皮肤校验错误码，供 UI 层按宿主语言本地化渲染。
type ErrorCode string

const (
	ErrInvalidSkin     ErrorCode = "invalidSkin"
	ErrInvalidName     ErrorCode = "invalidName"
	ErrInvalidBase     ErrorCode = "invalidBase"
	ErrInvalidColors   ErrorCode = "invalidColors"
	ErrInvalidTokens   ErrorCode = "invalidTokens"
	ErrInvalidBackdrop ErrorCode = "invalidBackdrop"
	ErrInvalidMarkdown ErrorCode = "invalidMarkdown"
	ErrLowContrast     ErrorCode = "lowContrast"
	ErrMissingSkin     ErrorCode = "missingSkin"
	ErrNoCurrent       ErrorCode = "noCurrent"
	ErrBuiltinSkin     ErrorCode = "builtinSkin"
)

type codedError struct {
	code ErrorCode
	err  error
}

func (e *codedError) Error() string {
	if e.err != nil {
		return fmt.Sprintf("skin-studio %s: %v", e.code, e.err)
	}
	return fmt.Sprintf("skin-studio %s", e.code)
}

func (e *codedError) Unwrap() error { return e.err }

func newCodeError(code ErrorCode, err error) error {
	return &codedError{code: code, err: err}
}

// ErrorFromCode 构造带稳定错误码的领域错误。
func ErrorFromCode(code ErrorCode) error {
	return &codedError{code: code}
}

// ErrorCodeOf 从错误链中提取稳定 ErrorCode；未命中时返回空串。
func ErrorCodeOf(err error) ErrorCode {
	var ce *codedError
	if errors.As(err, &ce) {
		return ce.code
	}
	return ""
}
