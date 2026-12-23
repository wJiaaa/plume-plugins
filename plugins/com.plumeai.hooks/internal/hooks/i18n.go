// i18n.go 集中管理声明式原生槽位（composer_above 横幅与 reply_action 提示）的中英双语词表。
package hooks

import (
	"fmt"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type slotCopy struct {
	pendingTitle  func(n int) string
	pendingDetail func(shortDir string) string
	pendingReview string
	replyTooltip  string
}

var copyByLocale = map[string]slotCopy{
	pluginapi.LocaleZhHans: {
		pendingTitle: func(n int) string {
			return fmt.Sprintf("该项目有 %d 条待审核钩子", n)
		},
		pendingDetail: func(shortDir string) string {
			if shortDir != "" {
				return fmt.Sprintf("工作树 %s · 需逐条核对命令与指纹后独立信任，不跨工作树共享。", shortDir)
			}
			return "项目配置中的钩子需按当前工作树独立批准后才会执行，未批准前将自动跳过。"
		},
		pendingReview: "逐条审查",
		replyTooltip:  "钩子",
	},
	pluginapi.LocaleEn: {
		pendingTitle: func(n int) string {
			if n == 1 {
				return "1 pending project hook"
			}
			return fmt.Sprintf("%d pending project hooks", n)
		},
		pendingDetail: func(shortDir string) string {
			if shortDir != "" {
				return fmt.Sprintf("Worktree %s · Review commands and fingerprints per worktree before execution.", shortDir)
			}
			return "Project hooks require explicit approval per worktree before running."
		},
		pendingReview: "Review",
		replyTooltip:  "Hooks",
	},
}

func localizedSlotCopy(locale string) slotCopy {
	if c, ok := copyByLocale[pluginapi.NormalizeLocale(locale)]; ok {
		return c
	}
	return copyByLocale[pluginapi.LocaleZhHans]
}
