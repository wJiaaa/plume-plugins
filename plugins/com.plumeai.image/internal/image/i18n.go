// i18n.go 维护 com.plumeai.image 后端全部面向用户的简体中文与英文词条及清单本地化文本。
package image

import (
	"fmt"
	"strings"
)

const (
	manifestDisplayNameZH = "AI 生图"
	manifestDescriptionZH = "在对话内通过 image_generate 生成图片，并支持基于对话历史图或工作区参考图的轻量改图、实时点阵画布与多图灯箱。"
	manifestCardTitleZH   = "AI 生图"
	manifestCardTitleEN   = "Image Generation"
	manifestLineTitleZH   = "生成图片"
	manifestLineTitleEN   = "Generate image"

	capReasonModelImage    = "调用宿主图像生成管线，插件不接触原始 API 密钥"
	capReasonMediaRW       = "读写与列举会话媒体元数据，并写入成图资产元数据与衍生血缘"
	capReasonWorkspaceRead = "读取工作区参考图并执行严格的图片魔数与尺寸校验"
	capReasonApproval      = "访问工作区外或敏感参考图路径前请求用户显式审批"
	capReasonSessionsRead  = "读取会话所属项目名称与用户原话作为成图资产标题元数据"
	capReasonClipboard     = "将对话卡片中的图片复制到系统剪贴板"
	capReasonFilesExport   = "经用户手势确认后将图片另存为或在系统文件管理器中定位"
	capReasonUIHostAction  = "将图片附加到对话草稿框或在宿主文件预览标签页中打开图片"
)

var imageGenerateToolLineJSON = []byte(`{
	"tool": "image_generate",
	"verb": "Generate image",
	"verbByLang": {
		"zh": "生成图片"
	},
	"targetExpr": "args.prompt"
}`)

type imageTexts struct {
	pluginName      string
	cardTitle       string
	generatingStage string
	editingStage    string
	savingStage     string
	completedStage  string
	failedSummary   string
	deniedSummary   string
	msgCopied       string
	msgSaved        string
	msgCanceled     string
	msgRevealed     string
	msgAttached     string
	msgOpenedTab    string
	errMissingToken string
	english         bool
}

var textsZH = imageTexts{
	pluginName:      "AI 生图",
	cardTitle:       "AI 生图",
	generatingStage: "正在生成图片…",
	editingStage:    "正在基于参考图改图…",
	savingStage:     "正在保存生成图片…",
	completedStage:  "生图已完成",
	failedSummary:   "图片生成失败",
	deniedSummary:   "已拒绝访问工作区外图片",
	msgCopied:       "已复制图片到剪贴板",
	msgSaved:        "已保存图片",
	msgCanceled:     "已取消保存",
	msgRevealed:     "已在文件管理器中显示",
	msgAttached:     "已添加到对话输入框",
	msgOpenedTab:    "已在新标签页中打开图片",
	errMissingToken: "缺少有效的用户交互手势令牌",
	english:         false,
}

var textsEN = imageTexts{
	pluginName:      "Image Generation",
	cardTitle:       "Image Generation",
	generatingStage: "Generating image...",
	editingStage:    "Editing reference image...",
	savingStage:     "Saving generated images...",
	completedStage:  "Generation completed",
	failedSummary:   "Image generation failed",
	deniedSummary:   "Denied outside-workspace image access",
	msgCopied:       "Image copied to clipboard",
	msgSaved:        "Image saved",
	msgCanceled:     "Save canceled",
	msgRevealed:     "Shown in file manager",
	msgAttached:     "Added to chat composer",
	msgOpenedTab:    "Opened image in a new tab",
	errMissingToken: "Valid user gesture token is required",
	english:         true,
}

func textsForLocale(locale string) imageTexts {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return textsEN
	}
	return textsZH
}

func generatedSummaryText(txt imageTexts, count int, model string) string {
	if txt.english {
		if model != "" {
			if count == 1 {
				return fmt.Sprintf("Generated 1 image with %s", model)
			}
			return fmt.Sprintf("Generated %d images with %s", count, model)
		}
		if count == 1 {
			return "Generated 1 image"
		}
		return fmt.Sprintf("Generated %d images", count)
	}
	if model != "" {
		return fmt.Sprintf("已使用 %s 生成 %d 张图片", model, count)
	}
	return fmt.Sprintf("已生成 %d 张图片", count)
}

// StripAttachmentMarkers 从用户原话中去除【图片 1】等与附件对应的标记，保留普通中文方括号。
func StripAttachmentMarkers(text string, attachmentNames []string) string {
	const (
		openBracket  = "【"
		closeBracket = "】"
	)
	s := strings.TrimSpace(text)
	if s == "" || len(attachmentNames) == 0 || !strings.Contains(s, openBracket) {
		return s
	}
	taken := make([]bool, len(attachmentNames))
	var out strings.Builder
	at := 0
	for at < len(s) {
		openRel := strings.Index(s[at:], openBracket)
		if openRel < 0 {
			break
		}
		open := at + openRel
		closeRel := strings.Index(s[open+len(openBracket):], closeBracket)
		if closeRel < 0 {
			break
		}
		closeIdx := open + len(openBracket) + closeRel
		name := s[open+len(openBracket) : closeIdx]
		matched := -1
		for i, cand := range attachmentNames {
			if !taken[i] && cand != "" && cand == name {
				matched = i
				break
			}
		}
		if matched < 0 {
			out.WriteString(s[at : open+len(openBracket)])
			at = open + len(openBracket)
			continue
		}
		taken[matched] = true
		out.WriteString(s[at:open])
		at = closeIdx + len(closeBracket)
	}
	out.WriteString(s[at:])
	cleaned := strings.TrimSpace(out.String())
	for strings.Contains(cleaned, "  ") {
		cleaned = strings.ReplaceAll(cleaned, "  ", " ")
	}
	for strings.Contains(cleaned, "\n\n\n") {
		cleaned = strings.ReplaceAll(cleaned, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(cleaned)
}
