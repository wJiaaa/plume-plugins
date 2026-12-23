// messages.go 提供 com.plumeai.screenshot 后端运行时通知、钉图标题与输入框快捷入口的中英双语（zh-Hans / en）词表。
// 设置页界面文案已归口至前端 TSX 词表 ui/i18n.ts，后端零重复冗余字段。
package screenshot

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type messages struct {
	shortcutConflictTitle string
	shortcutInvalid       string
	shortcutTaken         string
	permRequiredToast     string
	resetDoneToast        string
	toastCopied           string
	toastSaved            string
	toastColorCopied      string
	toastInserted         string
	toastErrorPrefix      string
	pinTitle              string
	composerTitle         string
}

func messagesFor(locale string) messages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return messages{
			shortcutConflictTitle: "Shortcut unavailable",
			shortcutInvalid:       "Invalid shortcut format, please record again",
			shortcutTaken:         "Shortcut is already in use by another app or plugin",
			permRequiredToast:     "Screen Recording permission is required before capturing",
			resetDoneToast:        "Screenshot settings reset to defaults",
			toastCopied:           "Copied to clipboard",
			toastSaved:            "Screenshot saved",
			toastColorCopied:      "Color copied",
			toastInserted:         "Inserted into composer",
			toastErrorPrefix:      "Screenshot failed",
			pinTitle:              "Pinned Screenshot",
			composerTitle:         "Take Screenshot",
		}
	}
	return messages{
		shortcutConflictTitle: "快捷键不可用",
		shortcutInvalid:       "快捷键格式无效，请重新录制",
		shortcutTaken:         "快捷键已被其他应用或插件占用，请更换组合键",
		permRequiredToast:     "需要先授予屏幕录制权限才能截屏",
		resetDoneToast:        "已恢复默认截屏设置",
		toastCopied:           "已复制到剪贴板",
		toastSaved:            "已保存截屏",
		toastColorCopied:      "已复制色值",
		toastInserted:         "已插入输入框",
		toastErrorPrefix:      "截屏操作失败",
		pinTitle:              "截屏钉图",
		composerTitle:         "截屏",
	}
}

func (m messages) shortcutConflictNotice(detail string) string {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return m.shortcutTaken
	}
	return fmt.Sprintf("%s (%s)", m.shortcutTaken, detail)
}

func (m messages) composerTooltip(shortcutLabel string) string {
	shortcutLabel = strings.TrimSpace(shortcutLabel)
	if shortcutLabel == "" {
		return m.composerTitle
	}
	return fmt.Sprintf("%s (%s)", m.composerTitle, shortcutLabel)
}
