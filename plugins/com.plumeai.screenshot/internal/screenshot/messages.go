// messages.go 提供 com.plumeai.screenshot 插件的完整中英双语（zh-Hans / en）词表。
package screenshot

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type messages struct {
	docTitle              string
	docSubtitle           string
	sectionShortcut       string
	sectionSave           string
	triggerNow            string
	enableTitle           string
	enableDetail          string
	shortcutTitle         string
	shortcutDetail        string
	shortcutPlaceholder   string
	shortcutConflictTitle string
	shortcutInvalid       string
	shortcutTaken         string
	composerBtnTitle      string
	composerBtnDetail     string
	permTitle             string
	permGranted           string
	permDenied            string
	permCheck             string
	permGuide             string
	permRequiredToast     string
	saveDirTitle          string
	saveDirEmpty          string
	saveDirPick           string
	saveDirChange         string
	saveDirClear          string
	downloadDirTitle      string
	downloadDirDesktop    string
	downloadDirPick       string
	downloadDirReset      string
	openEditorTitle       string
	openEditorDetail      string
	autoInsertTitle       string
	autoInsertDetail      string
	copyOnDoneTitle       string
	copyOnDoneDetail      string
	resetTitle            string
	resetDetail           string
	resetButton           string
	resetDoneToast        string
	toastCopied           string
	toastSaved            string
	toastColorCopied      string
	toastInserted         string
	toastErrorPrefix      string
	pinTitle              string
	chooseDirTitleSave    string
	chooseDirTitleDL      string
	composerTitle         string
}

func messagesFor(locale string) messages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return messages{
			docTitle:              "Screenshot",
			docSubtitle:           "Global hotkey capture, color loupe, inline annotation, and desktop pins",
			sectionShortcut:       "Shortcut & Entry",
			sectionSave:           "Save & Actions",
			triggerNow:            "Take Screenshot",
			enableTitle:           "Enable screenshot",
			enableDetail:          "Turn off to release the global shortcut",
			shortcutTitle:         "Global shortcut",
			shortcutDetail:        "Press any modifier combo or F1–F12; Backspace clears",
			shortcutPlaceholder:   "Click to record",
			shortcutConflictTitle: "Shortcut unavailable",
			shortcutInvalid:       "Invalid shortcut format, please record again",
			shortcutTaken:         "Shortcut is already in use by another app or plugin",
			composerBtnTitle:      "Show screenshot button in composer",
			composerBtnDetail:     "Show a camera quick button on the left of the input toolbar",
			permTitle:             "Screen Recording permission",
			permGranted:           "Granted — ready for fullscreen freeze capture",
			permDenied:            "Not granted — enable Plume in macOS Privacy & Security › Screen Recording",
			permCheck:             "Re-check",
			permGuide:             "Open Settings",
			permRequiredToast:     "Screen Recording permission is required before capturing",
			saveDirTitle:          "Auto-save folder",
			saveDirEmpty:          "Off — do not write PNG files automatically on finish",
			saveDirPick:           "Choose folder",
			saveDirChange:         "Change",
			saveDirClear:          "Clear",
			downloadDirTitle:      "Download folder",
			downloadDirDesktop:    "Default: Desktop",
			downloadDirPick:       "Choose folder",
			downloadDirReset:      "Use Desktop",
			openEditorTitle:       "Open annotation toolbar after selection",
			openEditorDetail:      "Show inline editing tools immediately after dragging a region",
			autoInsertTitle:       "Auto-insert into chat composer",
			autoInsertDetail:      "Attach finished screenshots directly to the active chat input",
			copyOnDoneTitle:       "Copy to clipboard on finish",
			copyOnDoneDetail:      "Write PNG image to the system clipboard when done or saved",
			resetTitle:            "Reset defaults",
			resetDetail:           "Restore default shortcut (Alt+A) and capture preferences",
			resetButton:           "Reset",
			resetDoneToast:        "Screenshot settings reset to defaults",
			toastCopied:           "Copied to clipboard",
			toastSaved:            "Screenshot saved",
			toastColorCopied:      "Color copied",
			toastInserted:         "Inserted into composer",
			toastErrorPrefix:      "Screenshot failed",
			pinTitle:              "Pinned Screenshot",
			chooseDirTitleSave:    "Choose auto-save folder",
			chooseDirTitleDL:      "Choose download folder",
			composerTitle:         "Take Screenshot",
		}
	}
	return messages{
		docTitle:              "截屏",
		docSubtitle:           "全局快捷键定格截屏、取色放大镜、原地标注与桌面钉图",
		sectionShortcut:       "快捷键与入口",
		sectionSave:           "保存与动作",
		triggerNow:            "立即截屏",
		enableTitle:           "启用屏幕截图",
		enableDetail:          "关闭后释放全局截屏快捷键并隐藏输入框快捷按钮",
		shortcutTitle:         "截屏全局快捷键",
		shortcutDetail:        "点击录制含修饰键的组合键或 F1–F12，按退格键可清空",
		shortcutPlaceholder:   "点击录制快捷键",
		shortcutConflictTitle: "快捷键不可用",
		shortcutInvalid:       "快捷键格式无效，请重新录制",
		shortcutTaken:         "快捷键已被其他应用或插件占用，请更换组合键",
		composerBtnTitle:      "在对话输入框显示截屏按钮",
		composerBtnDetail:     "在输入框左下角展示圆形相机快捷入口",
		permTitle:             "屏幕录制权限",
		permGranted:           "已授权，可正常定格全屏截屏",
		permDenied:            "未授权，请在「系统设置 › 隐私与安全性 › 屏幕录制」中勾选 Plume",
		permCheck:             "重新检测",
		permGuide:             "前往授权",
		permRequiredToast:     "需要先授予屏幕录制权限才能截屏",
		saveDirTitle:          "自动保存位置",
		saveDirEmpty:          "未开启，完成截屏时不自动落盘",
		saveDirPick:           "选择文件夹",
		saveDirChange:         "更改",
		saveDirClear:          "清除",
		downloadDirTitle:      "下载保存位置",
		downloadDirDesktop:    "默认保存到系统桌面",
		downloadDirPick:       "选择文件夹",
		downloadDirReset:      "恢复桌面",
		openEditorTitle:       "截屏后打开图片编辑/标注",
		openEditorDetail:      "拉出选区后展示箭头、马赛克、文字等标注工具栏",
		autoInsertTitle:       "自动插入到对话框",
		autoInsertDetail:      "完成截屏后直接将图片附件插入当前会话输入框并唤醒窗口",
		copyOnDoneTitle:       "完成编辑后复制到剪贴板",
		copyOnDoneDetail:      "点击完成或下载时将截屏 PNG 写入系统剪贴板",
		resetTitle:            "恢复默认设置",
		resetDetail:           "还原默认快捷键（Alt+A）及截后动作开关",
		resetButton:           "恢复默认",
		resetDoneToast:        "已恢复默认截屏设置",
		toastCopied:           "已复制到剪贴板",
		toastSaved:            "已保存截屏",
		toastColorCopied:      "已复制色值",
		toastInserted:         "已插入输入框",
		toastErrorPrefix:      "截屏操作失败",
		pinTitle:              "截屏钉图",
		chooseDirTitleSave:    "选择截屏自动保存文件夹",
		chooseDirTitleDL:      "选择截屏下载文件夹",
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
