// manifest_consts.go 定义 com.plumeai.ssh 插件身份、偏好模型、工具 Schema、Sealer 适配与双语文案。
package sshplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// PluginID 为官方市场 SSH 插件标识。
	PluginID = "com.plumeai.ssh"
	// PluginVersion 与 manifest.json 严格一致。
	PluginVersion = "0.1.0"
	// RailPageID 为独立管理页槽位 ID。
	RailPageID = "ssh"
	// SidebarSlotID 为独立页侧栏槽位 ID。
	SidebarSlotID = "ssh-hosts"
	// SettingsSlotID 为插件设置槽位 ID。
	SettingsSlotID = "settings"
	// ApprovalCardSlotID 为 ssh_run 精准审批卡槽位 ID。
	ApprovalCardSlotID = "ssh-run-card"

	ToolNameSessions = "ssh_sessions"
	ToolNameConnect  = "ssh_connect"
	ToolNameRun      = "ssh_run"

	SettingsKVKey = "ssh.settings.v1"
	UIPrefsKVKey  = "ssh.ui_prefs.v1"

	DefaultCommandTimeoutSec = 60
	MinCommandTimeoutSec     = 5
	MaxCommandTimeoutSec     = 1800

	DefaultTerminalFontSize = 13
	MinTerminalFontSize     = 10
	MaxTerminalFontSize     = 24
	DefaultTerminalTheme    = "termius"

	maxPinnedHosts     = 500
	maxCollapsedGroups = 200
)

// PluginIdentity 返回编译期固化的插件身份（API 2.8）。
func PluginIdentity() pluginapi.Identity {
	return pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 8, MaxMinor: 8},
	}
}

// Settings 保存零敏感字段的 SSH 运行偏好。
type Settings struct {
	DefaultTimeoutSec      int    `json:"defaultTimeoutSec"`
	AutoPauseMetricsOnBlur bool   `json:"autoPauseMetricsOnBlur"`
	TerminalFontSize       int    `json:"terminalFontSize"`
	TerminalTheme          string `json:"terminalTheme"`
	TerminalHighlight      bool   `json:"terminalHighlight"`
}

// DefaultSettings 返回默认偏好配置。
func DefaultSettings() Settings {
	return Settings{
		DefaultTimeoutSec:      DefaultCommandTimeoutSec,
		AutoPauseMetricsOnBlur: true,
		TerminalFontSize:       DefaultTerminalFontSize,
		TerminalTheme:          DefaultTerminalTheme,
		TerminalHighlight:      true,
	}
}

// NormalizeTerminalTheme 规范化终端配色预设 ID，未识别值回退默认 Termius 主题。
func NormalizeTerminalTheme(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "termius", "auto", "dracula", "tokyo-night", "catppuccin", "one-dark", "nord", "matrix":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return DefaultTerminalTheme
	}
}

// Normalize 将设置字段钳制到合法区间。
func (c Settings) Normalize() Settings {
	if c.DefaultTimeoutSec < MinCommandTimeoutSec || c.DefaultTimeoutSec > MaxCommandTimeoutSec {
		c.DefaultTimeoutSec = DefaultCommandTimeoutSec
	}
	if c.TerminalFontSize < MinTerminalFontSize || c.TerminalFontSize > MaxTerminalFontSize {
		c.TerminalFontSize = DefaultTerminalFontSize
	}
	c.TerminalTheme = NormalizeTerminalTheme(c.TerminalTheme)
	return c
}

const (
	DefaultAssistantWidth = 340
	MinAssistantWidth     = 260
	MaxAssistantWidth     = 720
	DefaultSFTPHeight     = 244
	MinSFTPHeight         = 140
	MaxSFTPHeight         = 560
)

type uiPrefs struct {
	PinnedHostIDs   []string `json:"pinnedHostIds"`
	CollapsedGroups []string `json:"collapsedGroups"`
	AssistantWidth  int      `json:"assistantWidth,omitempty"`
	SFTPHeight      int      `json:"sftpHeight,omitempty"`
}

func normalizeAssistantWidth(v int) int {
	if v <= 0 {
		return DefaultAssistantWidth
	}
	if v < MinAssistantWidth {
		return MinAssistantWidth
	}
	if v > MaxAssistantWidth {
		return MaxAssistantWidth
	}
	return v
}

func normalizeSFTPHeight(v int) int {
	if v <= 0 {
		return DefaultSFTPHeight
	}
	if v < MinSFTPHeight {
		return MinSFTPHeight
	}
	if v > MaxSFTPHeight {
		return MaxSFTPHeight
	}
	return v
}

func cloneUIPrefs(in uiPrefs) uiPrefs {
	return uiPrefs{
		PinnedHostIDs:   slices.Clone(normalizePrefKeys(in.PinnedHostIDs, maxPinnedHosts)),
		CollapsedGroups: slices.Clone(normalizePrefKeys(in.CollapsedGroups, maxCollapsedGroups)),
		AssistantWidth:  normalizeAssistantWidth(in.AssistantWidth),
		SFTPHeight:      normalizeSFTPHeight(in.SFTPHeight),
	}
}

func normalizePrefKeys(vals []string, maxLen int) []string {
	out := make([]string, 0, min(len(vals), maxLen))
	seen := make(map[string]bool, len(vals))
	for _, raw := range vals {
		key := strings.TrimSpace(raw)
		if !isValidPrefKey(key) || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
		if len(out) >= maxLen {
			break
		}
	}
	return out
}

func isValidPrefKey(s string) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > 260 {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func setPrefKey(list *[]string, key string, present bool) bool {
	idx := slices.Index(*list, key)
	if present {
		if idx >= 0 {
			return false
		}
		*list = append(*list, key)
		return true
	}
	if idx < 0 {
		return false
	}
	*list = slices.Delete(*list, idx, idx+1)
	return true
}

type hostSealer struct {
	host *pluginsdk.Host
}

func (s hostSealer) Seal(ctx context.Context, plaintext string) (string, error) {
	if s.host == nil {
		return "", pluginapi.NewError(pluginapi.CodeProcessExited, "host transport unavailable")
	}
	return s.host.Secrets().Seal(ctx, plaintext)
}

func (s hostSealer) Unseal(ctx context.Context, sealed string) (string, error) {
	if s.host == nil {
		return "", pluginapi.NewError(pluginapi.CodeProcessExited, "host transport unavailable")
	}
	return s.host.Secrets().Unseal(ctx, sealed)
}

func loadSettings(ctx context.Context, host *pluginsdk.Host) Settings {
	def := DefaultSettings()
	if host == nil {
		return def
	}
	raw, found, err := host.Store().Get(ctx, SettingsKVKey)
	if err != nil || !found || len(bytes.TrimSpace(raw)) == 0 {
		return def
	}
	cfg := def
	if json.Unmarshal(raw, &cfg) != nil {
		return def
	}
	return cfg.Normalize()
}

func saveSettings(ctx context.Context, host *pluginsdk.Host, cfg Settings) error {
	if host == nil {
		return pluginapi.NewError(pluginapi.CodeProcessExited, "host transport unavailable")
	}
	return host.Store().Set(ctx, SettingsKVKey, cfg.Normalize())
}

var sshSessionsInputSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"group": {"type": "string", "description": "Optional host group name filter."},
		"query": {"type": "string", "description": "Optional search keyword to filter saved hosts."},
		"offset": {"type": "integer", "minimum": 0, "description": "Optional pagination offset for saved hosts."},
		"limit": {"type": "integer", "minimum": 1, "maximum": 200, "description": "Optional maximum saved hosts to return (default 50, max 200)."}
	}
}`)

var sshConnectInputSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"host_id": {"type": "string", "description": "Saved SSH host ID returned by ssh_sessions."},
		"name": {"type": "string", "description": "Saved host name or address keyword to match and connect."},
		"config_alias": {"type": "string", "description": "Alias from local ~/.ssh/config to import and connect."}
	}
}`)

var sshRunInputSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"session_id": {"type": "string", "description": "Active SSH session/connection ID returned by ssh_sessions."},
		"connection_id": {"type": "string", "description": "Alias for session_id: active SSH connection ID."},
		"command": {"type": "string", "description": "Shell command proposed for remote execution (always requires human approval)."},
		"timeout_sec": {"type": "integer", "minimum": 1, "maximum": 1800, "description": "Optional timeout in seconds (1-1800)."}
	},
	"required": ["command"]
}`)

type copyBundle struct {
	english             bool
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

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func sanitizeMultiline(s string, maxBytes int) string {
	var b strings.Builder
	for _, r := range s {
		if r == 0x7f || (r >= 0x80 && r <= 0x9f) || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
