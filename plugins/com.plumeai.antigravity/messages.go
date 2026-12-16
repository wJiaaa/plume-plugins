// messages.go 集中管理 com.plumeai.antigravity 面向用户的中文界面与 #3501 验证卡文案。
package main

const (
	msgAntigravitySettingsSubtitleZh = "可信直跑接入 Antigravity CLI（原生工具、Plan/Auto 模式、子代理、SSE 静默恢复与配额表盘）"
	msgAntigravityAuthGuideZh        = "请在终端执行 `agy acp --login` 完成 Google 登录，完成后返回 Plume 重试。"

	msgVerificationPrompt      = "Antigravity 触发了 Google 账号安全验证（#3501）。请点击下方按钮在浏览器完成验证，完成后点击「我已完成浏览器验证，继续任务」自动续跑当前会话。"
	msgVerificationContinueOpt = "我已完成浏览器验证，继续任务"
	msgVerificationCancelOpt   = "取消"
	msgVerificationActionLabel = "打开 Google 验证页面"
)
