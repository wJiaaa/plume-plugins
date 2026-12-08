// ui_messages.go 提供 enginekit 原生设置页与手动配额表盘的简体中文/英文双语词表。
package enginekit

import "github.com/wJiaaa/plume/pkg/pluginapi"

type uiMessages struct {
	tabPrefs              string
	tabQuotaModels        string
	tabDiagnostics        string
	btnSaveSettings       string
	btnQueryQuota         string
	btnRefreshQuota       string
	btnQuerying           string
	btnRefreshModels      string
	btnProbing            string
	quotaManualStatus     string
	quotaUpdatedStatusFmt string
	quotaEmptyText        string
	quotaCircuitTitle     string
	quotaCircuitFallback  string
	quotaErrTitle         string
	quotaManualTitle      string
	quotaManualText       string
	modelsBadgeUnloaded   string
	modelsBadgeCacheFmt   string
	modelsBadgeLiveFmt    string
	modelsEmptyText       string
	modelsErrTitle        string
	modelsMoreFmt         string
	thinkingPrefix        string
	updatedAtPrefix       string
	resetSoon             string
	resetMinsFmt          string
	resetHoursFmt         string
	resetHoursMinsFmt     string
	resetDaysFmt          string
	resetDaysHoursFmt     string
	retryLater            string
	formErrTitle          string
	formOKTitle           string
	windowFallback        string
}

var zhHansUIMessages = uiMessages{
	tabPrefs:              "偏好与安全",
	tabQuotaModels:        "配额与模型",
	tabDiagnostics:        "运行诊断",
	btnSaveSettings:       "保存设置",
	btnQueryQuota:         "手动查询配额",
	btnRefreshQuota:       "手动刷新配额",
	btnQuerying:           "查询中…",
	btnRefreshModels:      "刷新模型列表",
	btnProbing:            "探测中…",
	quotaManualStatus:     "仅在点击按钮时按需查询，不在对话后台自动轮询",
	quotaUpdatedStatusFmt: "手动查询 · 更新于 %s",
	quotaEmptyText:        "尚未查询配额，可点击右侧按钮手动获取。",
	quotaCircuitTitle:     "配额查询已暂停",
	quotaCircuitFallback:  "请先确认 CLI 登录状态与网络连接后重试。",
	quotaErrTitle:         "配额查询失败",
	quotaManualTitle:      "按需查询配额",
	quotaManualText:       "点击下方按钮手动刷新当前账号配额。",
	modelsBadgeUnloaded:   "未加载模型",
	modelsBadgeCacheFmt:   "%d 个模型 · 缓存",
	modelsBadgeLiveFmt:    "%d 个模型 · 实时",
	modelsEmptyText:       "暂无可用模型，请点击右侧按钮重新探测。",
	modelsErrTitle:        "模型目录探测失败",
	modelsMoreFmt:         "其余 %d 个模型未展开显示",
	thinkingPrefix:        "思考：",
	updatedAtPrefix:       "更新于 ",
	resetSoon:             "即将重置",
	resetMinsFmt:          "%d 分钟后重置",
	resetHoursFmt:         "%d 小时后重置",
	resetHoursMinsFmt:     "%d 小时 %d 分钟后重置",
	resetDaysFmt:          "%d 天后重置",
	resetDaysHoursFmt:     "%d 天 %d 小时后重置",
	retryLater:            "请稍后重试。",
	formErrTitle:          "配置校验失败",
	formOKTitle:           "已保存",
	windowFallback:        "当前配额",
}

var enUIMessages = uiMessages{
	tabPrefs:              "Preferences & Security",
	tabQuotaModels:        "Quota & Models",
	tabDiagnostics:        "Diagnostics",
	btnSaveSettings:       "Save Settings",
	btnQueryQuota:         "Query Quota",
	btnRefreshQuota:       "Refresh Quota",
	btnQuerying:           "Querying…",
	btnRefreshModels:      "Refresh Models",
	btnProbing:            "Probing…",
	quotaManualStatus:     "On-demand only; never polls automatically in the background",
	quotaUpdatedStatusFmt: "Manual query · Updated %s",
	quotaEmptyText:        "Quota has not been queried yet. Click the button to fetch manually.",
	quotaCircuitTitle:     "Quota Query Paused",
	quotaCircuitFallback:  "Verify CLI authentication and network connectivity, then retry.",
	quotaErrTitle:         "Quota Query Failed",
	quotaManualTitle:      "On-Demand Quota",
	quotaManualText:       "Click below to manually refresh current account quota.",
	modelsBadgeUnloaded:   "No Models Loaded",
	modelsBadgeCacheFmt:   "%d models · cached",
	modelsBadgeLiveFmt:    "%d models · live",
	modelsEmptyText:       "No models available yet. Click Refresh Models to probe.",
	modelsErrTitle:        "Model Discovery Failed",
	modelsMoreFmt:         "%d additional models hidden",
	thinkingPrefix:        "Thinking: ",
	updatedAtPrefix:       "Updated ",
	resetSoon:             "Resets soon",
	resetMinsFmt:          "Resets in %dm",
	resetHoursFmt:         "Resets in %dh",
	resetHoursMinsFmt:     "Resets in %dh %dm",
	resetDaysFmt:          "Resets in %dd",
	resetDaysHoursFmt:     "Resets in %dd %dh",
	retryLater:            "Please try again later.",
	formErrTitle:          "Validation Error",
	formOKTitle:           "Saved",
	windowFallback:        "Current Quota",
}

func messagesFor(locale string) uiMessages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return enUIMessages
	}
	return zhHansUIMessages
}
