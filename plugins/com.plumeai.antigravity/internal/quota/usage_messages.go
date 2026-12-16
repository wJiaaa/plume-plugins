// usage_messages.go 集中管理配额查询与错误分类的用户展示文案，确保非词表源码零硬编码中文。
package quota

import "fmt"

const (
	msgUsageCircuitBrokenDefault = "检测到上游 /usage 触发了非零模型回合，已自动熔断保护。"
	msgUsageTimeout              = "配额查询超时（20 秒），请稍后重试。"
	msgUsageSpawnFailed          = "启动 agy 配额查询进程失败，请确认 CLI 已安装且登录状态正常。"
	msgUsageCanceled             = "配额查询已取消。"
	msgUsageUnauth               = "配额查询未认证，请先在终端执行 agy acp --login 登录后重试。"
	msgUsageOverflow             = "配额查询输出超过 64 KiB 上限，已安全终止。"
	msgUsageNoOutput             = "未收到配额输出，请确认 agy 版本支持 /usage 且已完成登录。"
	msgUsageUnparsed             = "未能从 /usage 输出解析出有效配额窗口。"
	msgUsageCircuitNumTurns      = "检测到 /usage 返回了非零 num_turns（疑似触发了模型对话），已熔断禁用后续查询。"
	msgUsageCircuitNumTurnsCamel = "检测到 /usage 返回了非零 numTurns（疑似触发了模型对话），已熔断禁用后续查询。"
	msgUsageCircuitConvID        = "检测到 /usage 创建了会话 conversation_id，已熔断禁用后续查询以防产生额外用量。"
	msgUsageNoSubscription       = "当前账号已登录，但未开通 Antigravity 配额权限。"
	msgUsageRateLimited          = "Antigravity 配额接口当前限流，请稍后手动重试。"
	msgUsageServerError          = "Antigravity 配额服务暂时返回服务端异常，请稍后手动重试。"
	msgWindowFiveHour            = "5 小时配额"
	msgWindowWeekly              = "每周配额"
	msgWindowGeneric             = "模型配额"
)

func msgUsageExitError(code int) string {
	return fmt.Sprintf("配额查询退出异常（code=%d），请确认已完成 agy 登录。", code)
}

func msgUsageNonSuccessStatus(status string) string {
	return fmt.Sprintf("配额查询返回非成功状态（%s），请稍后重试。", status)
}

func msgUsageGroupFallback(idx int) string {
	return fmt.Sprintf("分组 %d", idx)
}
