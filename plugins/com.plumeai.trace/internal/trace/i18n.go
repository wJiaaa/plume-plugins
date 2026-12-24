// i18n.go 集中维护 com.plumeai.trace 插件标识常量与后端受控双语文案词表。
package trace

import "strings"

// PluginID 等常量定义调用轨迹插件的身份标识、默认版本号与槽位 ID。
const (
	PluginID       = "com.plumeai.trace"
	DefaultVersion = "0.2.2"
	PanelSlotID    = "trace"
)

func isEnglishLocale(locale string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en")
}

// ExportDialogTitle 返回系统「另存为」导出对话框标题。
func ExportDialogTitle(locale string) string {
	if isEnglishLocale(locale) {
		return "Export Call Trace"
	}
	return "导出调用轨迹"
}

// DefaultExportHeading 返回 Markdown 导出文档在会话标题为空时的兜底标题。
func DefaultExportHeading(locale string) string {
	if isEnglishLocale(locale) {
		return "Call Trace"
	}
	return "调用轨迹"
}
