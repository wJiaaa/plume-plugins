// messages.go 集中管理 pkg/acpruntime 面向用户的简体中文文案，确保非词表源码零硬编码中文。
package acpruntime

import "fmt"

const (
	msgOverridePathControlChar = "CLI 覆盖路径不得包含换行或 NUL 控制字符。"
	msgOverridePathMustBeAbs   = "CLI 覆盖路径必须是绝对路径（留空则自动从 PATH 探测）。"
	msgOverridePathDotDot      = "CLI 覆盖路径不得包含 .. 相对穿越段。"

	msgSteerTurnNotFound           = "未找到进行中的回合"
	msgSteerUnsupported            = "当前 ACP 引擎不支持回合内并发引导，将排队在下一轮发送"
	msgSteerEmpty                  = "引导指令为空"
	msgSteerTurnClosed             = "当前回合已结束或取消"
	msgSteerTurnNotReady           = "回合尚未就绪"
	msgSteerAlreadyInFlight        = "已有运行中引导指令尚未承接，请稍后再试"
	msgFormSettingsSaved           = "设置已保存"
	msgFormSettingsSavedRetire     = "设置已保存，并已退休受影响的空闲常驻进程。"
	msgFormSaveFailedPrefix        = "保存设置失败："
	msgToolInterruptedByDisconnect = "底层 ACP 进程意外断开，工具调用未收到终态回执；自动重连后将先核查状态再继续。"
	msgToolInterruptedByStall      = "上游响应静默触发自动恢复，未完成的工具调用已收口。"
)

func msgUnsupportedAutoTitleMode(v string) string {
	return fmt.Sprintf("不支持的自动标题模式 %q（可选 native_only / dedicated）。", v)
}

func msgInvalidDisconnectMaxRetries(n int) string {
	return fmt.Sprintf("断连自动续连最大次数 %d 超出允许范围（1–5 次）。", n)
}

func msgInvalidSSEStallThreshold(sec int) string {
	return fmt.Sprintf("静默自动恢复阈值 %d 秒超出允许范围（60–600 秒）。", sec)
}

func msgInvalidSSEStallMaxRetries(n int) string {
	return fmt.Sprintf("静默自动恢复最大次数 %d 超出允许范围（1–5 次）。", n)
}

func msgInvalidAutoCompactThreshold(pct int) string {
	return fmt.Sprintf("主动代压触发阈值 %d%% 超出允许范围（70%%–95%%）。", pct)
}

func msgAutoCompactFailed(displayName, detail string) string {
	return fmt.Sprintf("已达上下文压缩阈值，但 %s 主动预压缩失败（%s），继续直接发送本轮消息。", displayName, detail)
}

func msgDisconnectRecovering(displayName string, attempt, maxRetries int) string {
	return fmt.Sprintf("检测到 %s 进程或连接意外断开，正在自动重连原会话并继续（第 %d/%d 次）…", displayName, attempt, maxRetries)
}

func msgDisconnectReloadFailed(displayName string) string {
	return fmt.Sprintf("检测到 %s 进程或连接意外断开，重连后未能恢复原原生会话上下文，已安全中止自动续跑，请手动点击「继续」或重发消息。", displayName)
}

func msgDisconnectSharedProcSkip(displayName string) string {
	return fmt.Sprintf("检测到 %s 进程或连接意外断开，但当前共享进程上存在其他进行中的会话，为避免影响其他会话未自动重启，请手动点击「继续」或重试。", displayName)
}

func msgDisconnectPendingInteractSkip(displayName string) string {
	return fmt.Sprintf("检测到 %s 进程或连接意外断开，但当前存在待处理的审批或提问，未自动续跑，请确认后点击「继续」。", displayName)
}

func msgDisconnectUnsupportedSkip(displayName string) string {
	return fmt.Sprintf("检测到 %s 进程或连接意外断开，当前服务端未宣告原生会话恢复能力（session/resume 或 session/load），已安全中止自动续跑以避免新开空会话。", displayName)
}

func msgDisconnectExhausted(displayName string, maxRetries int) string {
	return fmt.Sprintf("%s 进程或连接反复断开，已达到单回合最大自动续连次数（%d 次），本轮已保留已输出内容并停止，可点击「继续」重试。", displayName, maxRetries)
}

func msgSessionFallbackRebuilt(displayName string, withBriefing bool) string {
	if withBriefing {
		return fmt.Sprintf("原 %s 会话已失效无法恢复，已携带对话历史摘要重建新会话继续。", displayName)
	}
	return fmt.Sprintf("原 %s 会话已失效无法恢复，已重建新会话继续。", displayName)
}

func msgSSEStallSharedProcSkip(displayName string) string {
	return fmt.Sprintf("检测到 %s 上游长时间无输出，但当前共享进程上存在其他进行中的会话，为避免误杀其他会话未自动重启，请手动停止后重试。", displayName)
}

func msgSSEStallReloadFailed(displayName string) string {
	return fmt.Sprintf("检测到 %s 上游长时间无输出，重启后未能恢复原原生会话上下文，已安全中止自动续跑。", displayName)
}

func msgSSEStallRecovering(displayName string, attempt, maxRetries int) string {
	return fmt.Sprintf("检测到 %s 上游响应长时间无输出，正在自动恢复并继续（第 %d/%d 次）…", displayName, attempt, maxRetries)
}

func msgSSEStallExhausted(displayName string, maxRetries int) string {
	return fmt.Sprintf("%s 上游响应持续静默，已达到最大自动恢复次数（%d 次），本轮已安全停止并保留已生成内容。", displayName, maxRetries)
}

func msgWithheldSlashCommand(cmdName, authGuide string) string {
	if authGuide != "" {
		return fmt.Sprintf("命令 /%s 在 Plume 内不可用（%s）。", cmdName, authGuide)
	}
	return fmt.Sprintf("命令 /%s 在 Plume 内不可用。", cmdName)
}

func msgEngineRefusal(displayName string) string {
	return fmt.Sprintf("%s 配额已耗尽或模型拒绝了本次请求，请稍后重试或切换模型。", displayName)
}

func msgEngineTurnFailed(displayName string) string {
	return fmt.Sprintf("%s 执行失败并中止了本轮回复。", displayName)
}

func msgCompactMissingSession(displayName string) string {
	return fmt.Sprintf("当前会话尚未建立可压缩的 %s 原生上下文。", displayName)
}

func msgForkMissingSession(displayName string) string {
	return fmt.Sprintf("源会话尚未建立可分叉的有效 %s 原生会话。", displayName)
}

func msgForkMidTurnUnsupported(displayName string, have, keep int) string {
	return fmt.Sprintf("%s 原生 session/fork 不支持从中间轮次截断（have=%d keep=%d），请交由宿主首轮 Briefing 交接。", displayName, have, keep)
}

func msgForkNotAdvertised(displayName string) string {
	return fmt.Sprintf("当前 %s ACP 服务端未宣告 sessionCapabilities.fork 能力。", displayName)
}

func msgAttachMediaUnavailable(label string) string {
	return fmt.Sprintf("[附件 %s：媒体能力未就绪，已降级忽略]", label)
}

func msgAttachImageUnsupported(label string) string {
	return fmt.Sprintf("[附件 %s：当前模型不支持图像输入，已降级忽略]", label)
}

func msgAttachMimeUnsupported(label, mime string) string {
	return fmt.Sprintf("[附件 %s：不支持的媒体类型 %s，已忽略]", label, mime)
}

func msgAttachTooLarge(label string) string {
	return fmt.Sprintf("[附件 %s：体积超过 10 MiB 上限，已跳过发送]", label)
}

func msgAttachReadFailed(label string) string {
	return fmt.Sprintf("[附件 %s：读取失败，已安全降级忽略]", label)
}

func msgAttachEmpty(label string) string {
	return fmt.Sprintf("[附件 %s：内容为空，已跳过]", label)
}

func msgAttachBudgetExceeded(label string) string {
	return fmt.Sprintf("[附件 %s：总附件体积超出 20 MiB 帧预算，已跳过发送]", label)
}

func msgAttachTextInvalid(label string) string {
	return fmt.Sprintf("[附件 %s：文本超出 1 MiB 或含二进制字节，已跳过内嵌]", label)
}

func msgAttachNotWhitelisted(label, mime string) string {
	return fmt.Sprintf("[附件 %s：媒体类型 %s 不在支持白名单内，已忽略]", label, mime)
}
