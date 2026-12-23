// i18n.go 维护 com.plumeai.gallery 后端全部面向用户的简体中文与英文词条及清单本地化文本。
package gallery

import "strings"

const (
	manifestDisplayNameZH = "画廊"
	manifestDescriptionZH = "浏览全站生成的图片、批注图与截屏，支持按日排版、多词搜索、衍生谱系树、全屏缩放灯箱与原地批注改图。"
	manifestSlotTitleZH   = "画廊"
	manifestSlotDescZH    = "浏览全站图片、衍生谱系与二次编辑"
	manifestSlotTitleEN   = "Gallery"
	manifestSlotDescEN    = "Browse images, lineage trees, and quick edits"
	capReasonMediaRW      = "查询与管理受控共享作用域内的图片资产元数据与衍生血缘谱系"
	capReasonSessionsRead = "补全图片来源会话标题与所属项目名称，并支持按来源会话筛选"
	capReasonClipboard    = "将选中的图片复制到系统剪贴板"
	capReasonFilesExport  = "经用户手势确认后将图片另存为或在系统文件管理器中定位"
	capReasonStoreRead    = "读取持久化的画廊右侧详情栏宽度偏好"
	capReasonStoreWrite   = "持久化保存画廊右侧详情栏宽度偏好"
	capReasonUIPublish    = "在删除资产或状态更新后向已挂载的画廊原生界面推送刷新事件"
	capReasonUIHostAction = "跳转到图片来源会话、将图片附加到输入框或基于当前图片发起改图"
)

type galleryTexts struct {
	msgCopied       string
	msgSaved        string
	msgCanceled     string
	msgRevealed     string
	msgAttached     string
	msgOpened       string
	msgSent         string
	msgDrafted      string
	msgDeleted      string
	errNoSession    string
	errEmptyEdit    string
	errMissingToken string
}

var textsZH = galleryTexts{
	msgCopied:       "已复制图片",
	msgSaved:        "已保存图片",
	msgCanceled:     "已取消保存",
	msgRevealed:     "已在访达中定位",
	msgAttached:     "已附加到对话输入框",
	msgOpened:       "已跳转到来源对话",
	msgSent:         "已发送到对话",
	msgDrafted:      "已载入对话草稿框",
	msgDeleted:      "已从画廊移除",
	errNoSession:    "这张图没有关联的来源对话",
	errEmptyEdit:    "请输入修改说明或先在图上标注",
	errMissingToken: "缺少有效的用户交互手势令牌",
}

var textsEN = galleryTexts{
	msgCopied:       "Image copied",
	msgSaved:        "Image saved",
	msgCanceled:     "Save canceled",
	msgRevealed:     "Revealed in file manager",
	msgAttached:     "Attached to conversation draft",
	msgOpened:       "Opened source conversation",
	msgSent:         "Sent to conversation",
	msgDrafted:      "Loaded into conversation draft",
	msgDeleted:      "Removed from gallery",
	errNoSession:    "This picture has no associated conversation",
	errEmptyEdit:    "Enter edit instructions or annotate the image first",
	errMissingToken: "Valid user gesture token is required",
}

func textsForLocale(locale string) galleryTexts {
	low := strings.ToLower(strings.TrimSpace(locale))
	if strings.HasPrefix(low, "en") {
		return textsEN
	}
	return textsZH
}
