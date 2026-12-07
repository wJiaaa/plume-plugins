// messages.go 集中管理每日一句原生设置页与通知的中英双语词表。
package plugin

import "github.com/wJiaaa/plume-plugins/plugins/com.plumeai.daily-quote/internal/quotes"

type uiMessages struct {
	title    string
	subtitle string

	badgeToday   string
	badgeShifted string
	badgeHidden  string

	btnNextQuote  string
	btnNextTip    string
	btnResetToday string
	btnResetTip   string

	previewTitle  string
	previewHidden string
	fallbackNote  string

	fieldEnabled string
	tipEnabled   string

	fieldSource      string
	tipSource        string
	optSourceBuiltin string
	optSourceCustom  string
	optSourceMixed   string

	fieldCustomQuotes string
	phCustomQuotes    string
	tipCustomQuotes   string

	btnSave string

	errCustomTooLong string
	errCustomTooMany string
	errSavePrefix    string
	errValidation    string

	msgSaved         string
	msgSavedHidden   string
	msgSavedFallback string
	msgSwitchedQuote string
	msgRestoredToday string
}

var zhMessages = uiMessages{
	title:    "每日一句",
	subtitle: "在新对话欢迎页问候下方展示温和的每日灵感语录。",

	badgeToday:   "今日默认",
	badgeShifted: "已手动切换",
	badgeHidden:  "已隐藏",

	btnNextQuote:  "换一句",
	btnNextTip:    "立即切换到下一条语录并刷新欢迎页",
	btnResetToday: "恢复今日",
	btnResetTip:   "恢复按今日日期自动挑选的默认语录",

	previewTitle:  "当前欢迎页展示",
	previewHidden: "当前已关闭欢迎页展示，新对话欢迎页将保持空白。",
	fallbackNote:  "自定义语录列表为空，当前自动回退为内置双语精选语录。",

	fieldEnabled: "在欢迎页显示语录",
	tipEnabled:   "关闭后立即隐藏欢迎页副标题，无需停用或卸载插件。",

	fieldSource:      "语录来源",
	tipSource:        "按本机日期自动轮换，跨零点后自动切换至次日语录。",
	optSourceBuiltin: "内置精选",
	optSourceCustom:  "自定义",
	optSourceMixed:   "混合轮换",

	fieldCustomQuotes: "自定义语录",
	phCustomQuotes:    "每行输入一条语录，空白行会自动忽略",
	tipCustomQuotes:   "最多 100 条、总计 2048 字以内",

	btnSave: "保存设置",

	errCustomTooLong: "自定义语录总长度不能超过 2048 个字符。",
	errCustomTooMany: "自定义语录最多支持 100 条。",
	errSavePrefix:    "保存设置失败：",
	errValidation:    "配置校验未通过，请修正提示项后再保存。",

	msgSaved:         "设置已保存并同步至欢迎页。",
	msgSavedHidden:   "设置已保存，欢迎页语录已隐藏。",
	msgSavedFallback: "设置已保存；自定义语录为空，当前暂用内置精选语录。",
	msgSwitchedQuote: "已切换至下一条语录。",
	msgRestoredToday: "已恢复今日默认语录。",
}

var enMessages = uiMessages{
	title:    "Daily Quote",
	subtitle: "Show a subtle daily quote beneath the greeting on new chats.",

	badgeToday:   "Today",
	badgeShifted: "Shuffled",
	badgeHidden:  "Hidden",

	btnNextQuote:  "Next Quote",
	btnNextTip:    "Switch to the next quote and update the welcome screen",
	btnResetToday: "Reset Today",
	btnResetTip:   "Restore today's default scheduled quote",

	previewTitle:  "Current Welcome Line",
	previewHidden: "Hidden on the welcome screen. New chats stay clean.",
	fallbackNote:  "Custom quote list is empty; falling back to curated built-in quotes.",

	fieldEnabled: "Show on welcome screen",
	tipEnabled:   "Turn off to hide the welcome line without disabling the plugin.",

	fieldSource:      "Quote source",
	tipSource:        "Rotates deterministically each local day and refreshes after midnight.",
	optSourceBuiltin: "Built-in",
	optSourceCustom:  "Custom",
	optSourceMixed:   "Mixed",

	fieldCustomQuotes: "Custom quotes",
	phCustomQuotes:    "Enter one quote per line; empty lines are ignored",
	tipCustomQuotes:   "Up to 100 quotes, 2048 characters max",

	btnSave: "Save Settings",

	errCustomTooLong: "Custom quotes cannot exceed 2048 characters in total.",
	errCustomTooMany: "Custom quotes cannot exceed 100 lines.",
	errSavePrefix:    "Failed to save settings: ",
	errValidation:    "Please fix the highlighted issue before saving.",

	msgSaved:         "Settings saved and applied to the welcome screen.",
	msgSavedHidden:   "Settings saved. Welcome line is now hidden.",
	msgSavedFallback: "Settings saved. Custom list is empty, so built-in quotes are active.",
	msgSwitchedQuote: "Switched to the next quote.",
	msgRestoredToday: "Restored today's default quote.",
}

func messagesFor(locale string) uiMessages {
	if quotes.IsChineseLocale(locale) {
		return zhMessages
	}
	return enMessages
}
