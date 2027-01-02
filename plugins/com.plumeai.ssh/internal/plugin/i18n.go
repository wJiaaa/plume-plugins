// i18n.go 集中管理 com.plumeai.ssh 插件服务端面向用户的中英双语文案词表。
package sshplugin

import "strings"

type copyBundle struct {
	english             bool
	assistantTitle      string
	approvalTitle       string
	approvalNotifTitle  string
	approvalNotifStatus string
	msgDisconnected     string
	msgHostRemoved      string
	msgHostKeyTrusted   string
	msgRenamed          string
	msgDeleted          string
	msgTransferCanceled string
	msgSettingsSaved    string
	msgSettingsReset    string
	errInvalidTimeout   string
}

func copyForLocale(locale string) copyBundle {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return copyBundle{
			english:             true,
			assistantTitle:      "SSH Ops Assistant",
			approvalTitle:       "Approve remote SSH command",
			approvalNotifTitle:  "SSH command awaiting approval",
			approvalNotifStatus: "Review or edit before execution",
			msgDisconnected:     "SSH session disconnected.",
			msgHostRemoved:      "SSH host removed.",
			msgHostKeyTrusted:   "Host key fingerprint trusted.",
			msgRenamed:          "Remote path renamed.",
			msgDeleted:          "Remote path deleted.",
			msgTransferCanceled: "SFTP transfer cancelled.",
			msgSettingsSaved:    "SSH settings saved.",
			msgSettingsReset:    "SSH settings reset to defaults.",
			errInvalidTimeout:   "Timeout must be an integer between 5 and 1800 seconds.",
		}
	}
	return copyBundle{
		assistantTitle:      "SSH 运维助手",
		approvalTitle:       "确认执行远端 SSH 命令",
		approvalNotifTitle:  "SSH 命令等待人工审批",
		approvalNotifStatus: "请在执行前核对或编辑命令",
		msgDisconnected:     "已断开 SSH 会话。",
		msgHostRemoved:      "已删除主机配置。",
		msgHostKeyTrusted:   "已信任主机公钥指纹。",
		msgRenamed:          "已完成远端重命名。",
		msgDeleted:          "已删除远端路径。",
		msgTransferCanceled: "已取消 SFTP 传输任务。",
		msgSettingsSaved:    "SSH 设置已保存。",
		msgSettingsReset:    "已恢复默认 SSH 设置。",
		errInvalidTimeout:   "默认命令超时须为 5 至 1800 之间的整数秒。",
	}
}
