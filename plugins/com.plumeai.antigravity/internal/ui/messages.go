// messages.go 集中管理 com.plumeai.antigravity 配额侧栏表盘与设置页配额区的双语词表。
package ui

import "github.com/wJiaaa/plume/pkg/pluginapi"

type quotaMessages struct {
	en bool

	weeklyQuota            string
	fiveHourQuota          string
	dailyQuota             string
	hoursQuotaFmt          string
	currentQuota           string
	quotaWindowFallback    string
	modelGroupFallback     string
	remainingFmt           string
	kpiRemainingGroupFmt   string
	kpiRemainingFmt        string
	groupModelsSuffix      string
	resetSoonText          string
	resetApproxPrefix      string
	kpiQuotaLabel          string
	kpiQuotaUnqueried      string
	kpiQuotaAutoTip        string
	kpiQuotaBroken         string
	circuitTitle           string
	circuitSettingsDefault string
}

var zhHansQuotaMessages = quotaMessages{
	en:                     false,
	weeklyQuota:            "每周配额",
	fiveHourQuota:          "5 小时配额",
	dailyQuota:             "每日配额",
	hoursQuotaFmt:          "%d 小时配额",
	currentQuota:           "当前配额",
	quotaWindowFallback:    "配额窗口",
	modelGroupFallback:     "模型组",
	remainingFmt:           "剩余 %.0f%%",
	kpiRemainingGroupFmt:   "%s 剩 %.0f%%",
	kpiRemainingFmt:        "剩 %.0f%%",
	groupModelsSuffix:      " 模型",
	resetSoonText:          "即将重置",
	resetApproxPrefix:      "约 ",
	kpiQuotaLabel:          "Antigravity 配额",
	kpiQuotaUnqueried:      "未查询",
	kpiQuotaAutoTip:        "启动与回合末按 5 分钟冷却自动刷新，也可手动立即查询",
	kpiQuotaBroken:         "已熔断",
	circuitTitle:           "配额查询已熔断",
	circuitSettingsDefault: "检测到 /usage 返回异常回合信息，已自动熔断禁用查询。",
}

var enQuotaMessages = quotaMessages{
	en:                     true,
	weeklyQuota:            "Weekly limit",
	fiveHourQuota:          "5-hour limit",
	dailyQuota:             "Daily limit",
	hoursQuotaFmt:          "%dh limit",
	currentQuota:           "Current limit",
	quotaWindowFallback:    "Quota window",
	modelGroupFallback:     "Model group",
	remainingFmt:           "%.0f%% left",
	kpiRemainingGroupFmt:   "%s %.0f%% left",
	kpiRemainingFmt:        "%.0f%% left",
	groupModelsSuffix:      " models",
	resetSoonText:          "Resets soon",
	resetApproxPrefix:      "",
	kpiQuotaLabel:          "Antigravity quota",
	kpiQuotaUnqueried:      "Not checked",
	kpiQuotaAutoTip:        "Auto-refreshes on mount and after turns (5m cooldown); manual refresh runs immediately",
	kpiQuotaBroken:         "Paused",
	circuitTitle:           "Quota check paused",
	circuitSettingsDefault: "Detected unexpected turn metadata from /usage; automatic circuit breaker tripped.",
}

func quotaMessagesFor(locale string) quotaMessages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return enQuotaMessages
	}
	return zhHansQuotaMessages
}
