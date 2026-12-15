// messages.go 集中管理 antigravity 包中面向用户的简体中文/英文文案，确保非词表源码零硬编码中文。
package antigravity

import (
	"fmt"
	"strings"
)

// MsgCLINotFound 返回未找到 agy CLI 时的用户提示。
func MsgCLINotFound(minVer string) string {
	return fmt.Sprintf("未在本机找到 agy CLI，请安装 Antigravity CLI (>= %s) 并确认已加入 PATH。", minVer)
}

// MsgCLIVersionSpawnFailed 返回启动 agy --version 失败时的用户提示。
func MsgCLIVersionSpawnFailed(err error) string {
	if err == nil {
		return "启动 agy --version 检测版本失败，请确认二进制权限与运行环境正常。"
	}
	return fmt.Sprintf("启动 agy --version 检测版本失败：%v", err)
}

// MsgCLIVersionCanceled 返回版本检测被取消时的用户提示。
func MsgCLIVersionCanceled() string {
	return "agy 版本检测已取消。"
}

// MsgCLIVersionTimeout 返回版本检测超时时的用户提示。
func MsgCLIVersionTimeout() string {
	return "检测 agy CLI 版本超时，请检查本机 agy 运行状态。"
}

// MsgCLIVersionUnparsed 返回无法解析版本号时的用户提示。
func MsgCLIVersionUnparsed(minVer string) string {
	return fmt.Sprintf("无法解析 agy CLI 版本号，请确认已安装 Antigravity CLI (>= %s)。", minVer)
}

// MsgCLIVersionTooOld 返回版本过低时的用户提示。
func MsgCLIVersionTooOld(ver, minVer string) string {
	return fmt.Sprintf("当前 agy CLI 版本为 %s，低于最低要求 %s，请执行 `agy update` 升级后重试。", ver, minVer)
}

// MsgCLIUnavailable 返回 CLI 不可用时的兜底错误文案。
func MsgCLIUnavailable(minVer string) string {
	return fmt.Sprintf("agy CLI 不可用或版本低于 %s。", minVer)
}

// MsgAuthGuidance 返回带 unauthorized 关键词的脱敏登录指引（供 Plume 宿主快捷配置卡识别）。
func MsgAuthGuidance(sshEnvVar string) string {
	trimmed := strings.TrimSpace(sshEnvVar)
	if trimmed != "" {
		envLabel := ""
		if safeSSHEnvRe.MatchString(trimmed) {
			envLabel = fmt.Sprintf("（%s）", trimmed)
		}
		return fmt.Sprintf("unauthorized: Antigravity 登录态已失效或尚未登录。检测到当前会话处于 SSH 远程环境%s，远程与本机桌面登录凭证相互隔离；请在该 SSH 主机的终端执行 `%s` 完成登录，完成后返回 Plume 重试。", envLabel, AgyLoginCommand)
	}
	return fmt.Sprintf("unauthorized: Antigravity 登录态已失效或尚未登录。请在当前终端执行 `%s` 完成登录，完成后返回 Plume 重试。", AgyLoginCommand)
}
