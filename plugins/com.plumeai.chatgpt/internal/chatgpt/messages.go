// messages.go 提供 com.plumeai.chatgpt 插件的完整中英双语（zh-Hans / en）界面词表。
package chatgpt

import (
	"fmt"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

type messages struct {
	isEn                         bool
	docTitle                     string
	docSubtitle                  string
	statusLabel                  string
	statusConnected              string
	statusPaused                 string
	statusDisconnected           string
	statusAuthorizing            string
	statusSyncingModels          string
	statusDisconnecting          string
	statusReauthRequired         string
	statusSharingOff             string
	accountLabel                 string
	accountNone                  string
	modelsCountLabel             string
	sectionAccount               string
	sectionModels                string
	connectBtn                   string
	connectingBtn                string
	cancelAuthBtn                string
	reconnectBtn                 string
	enableSharingBtn             string
	useAnotherAccountBtn         string
	switchAccountBtn             string
	switchWorkspaceBtn           string
	switchWorkspaceTip           string
	usageLinkBtn                 string
	disconnectBtn                string
	syncModelsBtn                string
	enableToggleLabel            string
	enableToggleTip              string
	pausedTitle                  string
	pausedDetail                 string
	reauthTitle                  string
	reauthDetail                 string
	sharingOffTitle              string
	sharingOffDetail             string
	errorTitle                   string
	errorSyncTitle               string
	errorDisconnectTitle         string
	disconnectedHintTitle        string
	disconnectedHintDetail       string
	modelsHint                   string
	modelsEmptyHint              string
	toastConnected               string
	toastDisconnected            string
	toastRevokeUnconfirmed       string
	toastSwitchRevokeUnconfirmed string
	toastPaused                  string
	toastAuthFailed              string
	toastAuthCancelled           string
	toastSharingOff              string
	toastDisconnectFailed        string
	toastBusy                    string
	toastModelsSyncFailed        string
}

func messagesFor(locale string) messages {
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		return messages{
			isEn:                         true,
			docTitle:                     "ChatGPT Subscription",
			docSubtitle:                  "Sign in with your ChatGPT subscription via OAuth to access OpenAI Responses models",
			statusLabel:                  "Status",
			statusConnected:              "Connected",
			statusPaused:                 "Paused",
			statusDisconnected:           "Not connected",
			statusAuthorizing:            "Signing in…",
			statusSyncingModels:          "Syncing models…",
			statusDisconnecting:          "Disconnecting…",
			statusReauthRequired:         "Reconnect required",
			statusSharingOff:             "Usage sharing off",
			accountLabel:                 "Account",
			accountNone:                  "Not signed in",
			modelsCountLabel:             "Models",
			sectionAccount:               "Subscription Account",
			sectionModels:                "Exposed Models",
			connectBtn:                   "Connect ChatGPT",
			connectingBtn:                "Waiting for browser sign-in…",
			cancelAuthBtn:                "Cancel sign-in",
			reconnectBtn:                 "Reconnect to ChatGPT",
			enableSharingBtn:             "Enable usage sharing",
			useAnotherAccountBtn:         "Use another account",
			switchAccountBtn:             "Switch account",
			switchWorkspaceBtn:           "Switch workspace",
			switchWorkspaceTip:           "Register a fresh client identity to sign in to a different ChatGPT workspace",
			usageLinkBtn:                 "Manage usage",
			disconnectBtn:                "Disconnect",
			syncModelsBtn:                "Sync models",
			enableToggleLabel:            "Enable ChatGPT subscription provider",
			enableToggleTip:              "Turn off to hide ChatGPT subscription models from the model picker without signing out",
			pausedTitle:                  "Subscription provider is paused",
			pausedDetail:                 "Your quota may be exhausted or credentials expired. Re-enable below or sign in again.",
			reauthTitle:                  "Reconnect to ChatGPT",
			reauthDetail:                 "Your saved connection expired or was revoked. Reconnect below to restore ChatGPT subscription access.",
			sharingOffTitle:              "Signed in, but usage sharing is off",
			sharingOffDetail:             "You signed in with ChatGPT without granting plan usage sharing. Re-authorize with consent to use ChatGPT models in Plume.",
			errorTitle:                   "Authorization failed",
			errorSyncTitle:               "Model sync failed",
			errorDisconnectTitle:         "Disconnect failed",
			disconnectedHintTitle:        "No ChatGPT account connected",
			disconnectedHintDetail:       "Click Connect ChatGPT to authorize in your browser. Credentials are sealed with Plume's isolated plugin vault.",
			modelsHint:                   "Manage or test these models under Settings › Models after signing in.",
			modelsEmptyHint:              "No eligible ChatGPT subscription models are currently available for this account.",
			toastConnected:               "ChatGPT subscription connected",
			toastDisconnected:            "ChatGPT subscription disconnected",
			toastRevokeUnconfirmed:       "Local credentials were removed, but remote disconnection could not be confirmed. Check ChatGPT Settings.",
			toastSwitchRevokeUnconfirmed: "Switched account, but could not confirm revoking the previous session. Check ChatGPT Settings.",
			toastPaused:                  "ChatGPT subscription paused due to plan limit or expired auth",
			toastAuthFailed:              "ChatGPT sign-in failed",
			toastAuthCancelled:           "ChatGPT sign-in cancelled",
			toastSharingOff:              "Signed in to ChatGPT without plan usage sharing",
			toastDisconnectFailed:        "Failed to disconnect ChatGPT",
			toastBusy:                    "An operation is already in progress",
			toastModelsSyncFailed:        "Failed to sync ChatGPT models",
		}
	}
	return messages{
		isEn:                         false,
		docTitle:                     "ChatGPT 订阅",
		docSubtitle:                  "通过 ChatGPT 订阅账号 OAuth 授权接入 OpenAI Responses 模型通道",
		statusLabel:                  "连接状态",
		statusConnected:              "已连接",
		statusPaused:                 "已暂停",
		statusDisconnected:           "未连接",
		statusAuthorizing:            "正在浏览器授权…",
		statusSyncingModels:          "正在同步模型…",
		statusDisconnecting:          "正在断开连接…",
		statusReauthRequired:         "需要重新连接",
		statusSharingOff:             "未开启用量共享",
		accountLabel:                 "当前账号",
		accountNone:                  "尚未登录",
		modelsCountLabel:             "可用模型",
		sectionAccount:               "订阅账号",
		sectionModels:                "暴露模型",
		connectBtn:                   "连接 ChatGPT 订阅",
		connectingBtn:                "正在浏览器授权…",
		cancelAuthBtn:                "取消授权",
		reconnectBtn:                 "重新连接 ChatGPT",
		enableSharingBtn:             "开启用量共享",
		useAnotherAccountBtn:         "使用其他账号",
		switchAccountBtn:             "切换账号",
		switchWorkspaceBtn:           "切换工作区",
		switchWorkspaceTip:           "生成全新客户端注册身份重新授权，用于切换到其他 ChatGPT 工作区",
		usageLinkBtn:                 "管理订阅用量",
		disconnectBtn:                "断开连接",
		syncModelsBtn:                "同步可用模型",
		enableToggleLabel:            "启用 ChatGPT 订阅通道",
		enableToggleTip:              "关闭后从模型选择器隐藏 ChatGPT 订阅模型，不注销本地登录态",
		pausedTitle:                  "订阅通道已暂停",
		pausedDetail:                 "套餐额度可能已用尽或登录态失效，请检查用量、重新开启或重新授权登录。",
		reauthTitle:                  "需要重新连接 ChatGPT",
		reauthDetail:                 "本地登录凭据已失效或被撤销，请重新授权以恢复订阅模型通道。",
		sharingOffTitle:              "已登录，但未开启用量共享",
		sharingOffDetail:             "你已完成 ChatGPT 账号登录，但未授予用量共享权限。点击上方按钮重新同意后即可在模型选择器中使用。",
		errorTitle:                   "授权失败",
		errorSyncTitle:               "同步模型失败",
		errorDisconnectTitle:         "断开连接失败",
		disconnectedHintTitle:        "尚未连接 ChatGPT 订阅账号",
		disconnectedHintDetail:       "点击上方按钮将在系统浏览器中完成 OAuth 授权，令牌经 Plume 隔离密钥库加密保存。",
		modelsHint:                   "登录后可在「设置 › 模型」中对以下订阅模型进行增删、测试连接与默认选择。",
		modelsEmptyHint:              "当前账号暂无可用 ChatGPT 订阅模型。",
		toastConnected:               "ChatGPT 订阅已连接",
		toastDisconnected:            "已断开 ChatGPT 订阅连接",
		toastRevokeUnconfirmed:       "本地凭据已清除，但未能确认远端解绑，请在 ChatGPT 设置中确认已断开。",
		toastSwitchRevokeUnconfirmed: "已切换账号，但未能确认旧账号远端解绑，请在 ChatGPT 设置中检查。",
		toastPaused:                  "ChatGPT 订阅通道已自动暂停，请检查额度或重新授权",
		toastAuthFailed:              "ChatGPT 授权失败",
		toastAuthCancelled:           "已取消 ChatGPT 授权",
		toastSharingOff:              "已登录 ChatGPT，但未开启用量共享权限",
		toastDisconnectFailed:        "断开 ChatGPT 订阅失败",
		toastBusy:                    "当前已有操作正在进行中",
		toastModelsSyncFailed:        "同步 ChatGPT 可用模型失败",
	}
}

func (m messages) modelCountValue(n int) string {
	return fmt.Sprintf("%d", n)
}

func (m messages) modelsSyncedToast(n int) string {
	if m.isEn {
		return fmt.Sprintf("Synced %d ChatGPT subscription models", n)
	}
	return fmt.Sprintf("已同步 %d 个 ChatGPT 订阅模型", n)
}

func (m messages) modelsTruncatedHint(shown, total int) string {
	if m.isEn {
		return fmt.Sprintf("Showing %d of %d models here. View the full list under Settings › Models.", shown, total)
	}
	return fmt.Sprintf("此处仅展示前 %d / %d 个模型，完整清单请在「设置 › 模型」中查看。", shown, total)
}
