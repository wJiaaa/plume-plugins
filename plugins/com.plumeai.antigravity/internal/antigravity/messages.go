// messages.go 集中管理 antigravity 包中面向用户的简体中文文案，确保非词表源码零硬编码中文。
package antigravity

import (
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
)

func MsgCLINotFound(minVer string) string {
	return fmt.Sprintf("未在本机找到 agy CLI，请安装 Antigravity CLI (>= %s) 并确认已加入 PATH。", minVer)
}

func MsgCLIVersionSpawnFailed(err error) string {
	if err == nil {
		return "启动 agy --version 检测版本失败，请确认二进制权限与运行环境正常。"
	}
	return fmt.Sprintf("启动 agy --version 检测版本失败：%v", err)
}

func MsgCLIVersionCanceled() string {
	return "agy 版本检测已取消。"
}

func MsgCLIVersionTimeout() string {
	return "检测 agy CLI 版本超时，请检查本机 agy 运行状态。"
}

func MsgCLIVersionUnparsed(minVer string) string {
	return fmt.Sprintf("无法解析 agy CLI 版本号，请确认已安装 Antigravity CLI (>= %s)。", minVer)
}

func MsgCLIVersionTooOld(ver, minVer string) string {
	return fmt.Sprintf("当前 agy CLI 版本为 %s，低于最低要求 %s，请执行 `agy update` 升级后重试。", ver, minVer)
}

func MsgAuthGuidance(sshEnvVar string) string {
	trimmed := strings.TrimSpace(sshEnvVar)
	if trimmed != "" {
		envLabel := ""
		if acpruntime.SafeSSHEnvRe.MatchString(trimmed) {
			envLabel = fmt.Sprintf("（%s）", trimmed)
		}
		return fmt.Sprintf("unauthorized: Antigravity 登录态已失效或尚未登录。检测到当前会话处于 SSH 远程环境%s，远程与本机桌面登录凭证相互隔离；请在该 SSH 主机的终端执行 `%s` 完成登录，完成后返回 Plume 重试。", envLabel, AgyLoginCommand)
	}
	return fmt.Sprintf("unauthorized: Antigravity 登录态已失效或尚未登录。请在当前终端执行 `%s` 完成登录，完成后返回 Plume 重试。", AgyLoginCommand)
}
