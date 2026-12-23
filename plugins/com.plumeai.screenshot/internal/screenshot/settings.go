// settings.go 定义截屏插件的持久化配置模型、热键规范化、平台展示格式化与导出文件名生成。
package screenshot

import (
	"fmt"
	"strings"
	"time"
)

const (
	// PluginID 是官方独立截屏插件的唯一标识。
	PluginID = "com.plumeai.screenshot"
	// PluginVersion 是本插件的编译期语义版本（必须与 manifest.json 中 version 一致）。
	PluginVersion = "0.2.0"
	// SettingsSlotID 是 TSX 设置页的槽位 ID。
	SettingsSlotID = "settings"
	// ComposerSlotID 是输入框圆形截屏按钮的槽位文档 ID。
	ComposerSlotID = "capture"
	// ShortcutID 是向宿主注册全局截屏热键的稳定 ID。
	ShortcutID = "capture"
	// DefaultShortcut 是出厂默认的全局截屏快捷键。
	DefaultShortcut = "Alt+A"

	settingsStorageKey = "config"
)

// Settings 持久化全局截屏插件的快捷键、目录与截后动作开关。
// 指针布尔字段为 nil 时取默认开启态，便于兼容字段扩展与平滑升级。
type Settings struct {
	Enabled            *bool  `json:"enabled,omitempty"`
	Shortcut           string `json:"shortcut,omitempty"`
	ShortcutDisabled   bool   `json:"shortcutDisabled,omitempty"`
	SaveDir            string `json:"saveDir,omitempty"`
	DownloadDir        string `json:"downloadDir,omitempty"`
	AutoSave           bool   `json:"autoSave,omitempty"`
	OpenEditor         *bool  `json:"openEditor,omitempty"`
	InsertIntoComposer bool   `json:"insertIntoComposer,omitempty"`
	CopyToClipboard    *bool  `json:"copyToClipboard,omitempty"`
	ShowInComposer     *bool  `json:"showInComposer,omitempty"`
	ConflictNotified   bool   `json:"conflictNotified,omitempty"`
}

// DefaultSettings 返回出厂默认截屏配置。
func DefaultSettings() Settings {
	return Settings{
		Enabled:         BoolPtr(true),
		Shortcut:        DefaultShortcut,
		OpenEditor:      BoolPtr(true),
		CopyToClipboard: BoolPtr(true),
		ShowInComposer:  BoolPtr(true),
	}
}

// BoolPtr 返回布尔值指针。
func BoolPtr(v bool) *bool { return &v }

// EffectiveEnabled 返回截屏总开关状态（缺省开启）。
func (s Settings) EffectiveEnabled() bool { return s.Enabled == nil || *s.Enabled }

// EffectiveOpenEditor 返回选区后是否展示标注工具栏（缺省开启）。
func (s Settings) EffectiveOpenEditor() bool { return s.OpenEditor == nil || *s.OpenEditor }

// EffectiveCopyToClipboard 返回完成或保存时是否写入系统剪贴板（缺省开启）。
func (s Settings) EffectiveCopyToClipboard() bool {
	return s.CopyToClipboard == nil || *s.CopyToClipboard
}

// EffectiveShowInComposer 返回是否在对话输入框左下角显示圆形截屏按钮（缺省开启）。
func (s Settings) EffectiveShowInComposer() bool {
	return s.ShowInComposer == nil || *s.ShowInComposer
}

// ActiveShortcut 返回应向宿主注册的规范全局热键（关闭或已清空时返回空串）。
func (s Settings) ActiveShortcut() string {
	if !s.EffectiveEnabled() || s.ShortcutDisabled {
		return ""
	}
	return NormalizeShortcut(s.Shortcut)
}

// ShouldAutoSaveOnFinish 报告完成截屏时是否应自动导出 PNG 到 SaveDir。
func (s Settings) ShouldAutoSaveOnFinish() bool {
	return strings.TrimSpace(s.SaveDir) != "" || s.AutoSave
}

// Normalized 返回规范化后的设置副本。
func (s Settings) Normalized() Settings {
	out := s
	if out.ShortcutDisabled {
		out.Shortcut = ""
	} else {
		out.Shortcut = NormalizeShortcut(s.Shortcut)
	}
	out.SaveDir = strings.TrimSpace(s.SaveDir)
	out.DownloadDir = strings.TrimSpace(s.DownloadDir)
	return out
}

// NormalizeShortcut 规范化快捷键字符串；空串回落 DefaultShortcut。
func NormalizeShortcut(raw string) string {
	if norm := NormalizeOptionalShortcut(raw); norm != "" {
		return norm
	}
	return DefaultShortcut
}

// NormalizeOptionalShortcut 规范化可选快捷键字符串；允许空串表示清空热键。
func NormalizeOptionalShortcut(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parts := strings.Split(trimmed, "+")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		tok := strings.TrimSpace(p)
		if tok == "" {
			continue
		}
		switch strings.ToLower(tok) {
		case "cmdorctrl", "commandorcontrol":
			out = append(out, "CmdOrCtrl")
		case "cmd", "command", "meta", "super":
			out = append(out, "Cmd")
		case "ctrl", "control":
			out = append(out, "Ctrl")
		case "alt", "option", "opt":
			out = append(out, "Alt")
		case "shift":
			out = append(out, "Shift")
		default:
			if len(tok) == 1 {
				out = append(out, strings.ToUpper(tok))
			} else {
				out = append(out, strings.ToUpper(tok[:1])+tok[1:])
			}
		}
	}
	return strings.Join(out, "+")
}

// FormatShortcutLabel 将规范热键格式化为面向对应操作系统的可读展示文案。
func FormatShortcutLabel(acc, goos string) string {
	norm := NormalizeOptionalShortcut(acc)
	if norm == "" {
		return ""
	}
	parts := strings.Split(norm, "+")
	if goos == "darwin" {
		mapped := make([]string, 0, len(parts))
		for _, tok := range parts {
			switch tok {
			case "CmdOrCtrl", "Cmd":
				mapped = append(mapped, "⌘")
			case "Ctrl":
				mapped = append(mapped, "⌃")
			case "Alt":
				mapped = append(mapped, "⌥")
			case "Shift":
				mapped = append(mapped, "⇧")
			default:
				mapped = append(mapped, tok)
			}
		}
		return strings.Join(mapped, " ")
	}
	mapped := make([]string, 0, len(parts))
	for _, tok := range parts {
		if tok == "CmdOrCtrl" {
			mapped = append(mapped, "Ctrl")
		} else {
			mapped = append(mapped, tok)
		}
	}
	return strings.Join(mapped, "+")
}

// BuildExportFilename 生成带时间戳的标准截屏 PNG 文件名。
func BuildExportFilename(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	return fmt.Sprintf("Plume-Screenshot-%s.png", now.Format("20060102-150405"))
}
