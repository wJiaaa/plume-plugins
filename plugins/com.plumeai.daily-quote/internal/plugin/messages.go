// messages.go 集中管理每日一句 ui.rpc 校验报错的中英双语词表。
package plugin

import "github.com/wJiaaa/plume-plugins/plugins/com.plumeai.daily-quote/internal/quotes"

type rpcMessages struct {
	errQuoteEmpty    string
	errCustomTooLong string
	errCustomTooMany string
}

var zhMessages = rpcMessages{
	errQuoteEmpty:    "请输入一句非空语录。",
	errCustomTooLong: "自定义语录总长度不能超过 2048 个字符。",
	errCustomTooMany: "自定义语录最多支持 100 条。",
}

var enMessages = rpcMessages{
	errQuoteEmpty:    "Please enter a non-empty quote.",
	errCustomTooLong: "Custom quotes cannot exceed 2048 characters in total.",
	errCustomTooMany: "Custom quotes cannot exceed 100 lines.",
}

func messagesFor(locale string) rpcMessages {
	if quotes.IsChineseLocale(locale) {
		return zhMessages
	}
	return enMessages
}
