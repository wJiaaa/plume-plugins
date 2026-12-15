// Package bridge 负责内嵌 plume-bridge.mjs 扩展脚本的原子落盘，以及 Go 插件与 Pi 进程内桥接扩展之间的控制帧编解码。
package bridge

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

//go:embed bridge.mjs
var embeddedBridgeScript []byte

const (
	// ApprovalTitlePrefix 是桥接扩展通过 ctx.ui.confirm 发往 Go 侧审批决策的结构化标题前缀。
	ApprovalTitlePrefix = "__plume_approve__:"
	// StatusEventKey 是桥接扩展推送文件变更等内部事件的 setStatus 键名。
	StatusEventKey = "__plume_event"
	// StatusAckKey 是桥接扩展回传控制命令执行结果的 setStatus 键名。
	StatusAckKey = "__plume_bridge_ack"
	// SyncCommandName 是每回合动态同步策略与 MCP 配置的内部扩展命令名。
	SyncCommandName = "__plume_sync"
	// RevertCommandName 是通过 ctx.navigateTree 执行原地树回退的内部扩展命令名。
	RevertCommandName = "__plume_revert"
)

// SyncPayload 描述通过 /__plume_sync 实时下发到 Pi 桥接扩展的回合配置与 MCP 服务器列表（不落盘）。
type SyncPayload struct {
	ReqID              string                      `json:"reqId"`
	ReadOnly           bool                        `json:"readOnly"`
	PermissionMode     string                      `json:"permissionMode"`
	CWD                string                      `json:"cwd,omitempty"`
	SystemPromptAppend string                      `json:"systemPromptAppend,omitempty"`
	RequireApproval    bool                        `json:"requireApproval"`
	MCPServers         []pluginapi.EngineMCPServer `json:"mcpServers,omitempty"`
}

// RevertPayload 描述通过 /__plume_revert 发送的原地会话树回退指令。
type RevertPayload struct {
	ReqID    string `json:"reqId"`
	TargetID string `json:"targetId"`
}

// ApprovalRequest 表示桥接扩展从 tool_call 钩子发出的结构化工具审批请求。
type ApprovalRequest struct {
	ToolName   string         `json:"toolName"`
	ToolCallID string         `json:"toolCallId"`
	CWD        string         `json:"cwd,omitempty"`
	Input      map[string]any `json:"input,omitempty"`
}

// FileEvent 表示桥接扩展在 edit/write 写入前后通过 setStatus(__plume_event) 上报的文件快照事件。
type FileEvent struct {
	Kind          string `json:"kind"`
	ToolCallID    string `json:"toolCallId,omitempty"`
	DiffPath      string `json:"diffPath,omitempty"`
	DiffOld       string `json:"diffOld,omitempty"`
	DiffNew       string `json:"diffNew,omitempty"`
	PreImageState string `json:"preImageState,omitempty"`
}

// Ack 表示桥接扩展通过 setStatus(__plume_bridge_ack) 回传的同步/回退命令结果。
type Ack struct {
	Op           string   `json:"op"`
	ReqID        string   `json:"reqId"`
	OK           bool     `json:"ok"`
	MCPSupported bool     `json:"mcpSupported,omitempty"`
	TargetID     string   `json:"targetId,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
	Error        string   `json:"error,omitempty"`
}

var (
	materializeMu   sync.Mutex
	cachedScriptDir string
	cachedPath      string
)

// ScriptHash 返回内嵌 bridge.mjs 的短 SHA-256 摘要（12 位十六进制）。
func ScriptHash() string {
	sum := sha256.Sum256(embeddedBridgeScript)
	return hex.EncodeToString(sum[:6])
}

// MaterializeScript 将无敏感信息的内嵌 bridge.mjs 原子写入 dir（留空时写入插件沙箱 os.TempDir()）并返回绝对路径。
// 写入采用 0644 权限以便宿主 procstdio 子进程在 macOS Seatbelt / Linux bwrap / Windows 下只读加载。
func MaterializeScript(dir string) (string, error) {
	baseDir := strings.TrimSpace(dir)
	if baseDir == "" {
		baseDir = os.TempDir()
	}
	materializeMu.Lock()
	defer materializeMu.Unlock()

	if cachedPath != "" && cachedScriptDir == baseDir {
		if st, err := os.Stat(cachedPath); err == nil && st.Mode().IsRegular() && st.Size() == int64(len(embeddedBridgeScript)) {
			return cachedPath, nil
		}
	}

	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return "", fmt.Errorf("create bridge script dir: %w", err)
	}
	target := filepath.Join(baseDir, "plume-pi-bridge-"+ScriptHash()+".mjs")
	if st, err := os.Stat(target); err == nil && st.Mode().IsRegular() && st.Size() == int64(len(embeddedBridgeScript)) {
		cachedScriptDir = baseDir
		cachedPath = target
		return target, nil
	}

	tmp := target + fmt.Sprintf(".tmp-%d", os.Getpid())
	if err := os.WriteFile(tmp, embeddedBridgeScript, 0o644); err != nil {
		return "", fmt.Errorf("write bridge script: %w", err)
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("publish bridge script: %w", err)
	}
	cachedScriptDir = baseDir
	cachedPath = target
	return target, nil
}

// EncodeSyncCommand 将 SyncPayload 编码为通过 RPC prompt 发送的 `/__plume_sync <base64>` 命令文本。
func EncodeSyncCommand(payload SyncPayload) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return "/" + SyncCommandName + " " + base64.StdEncoding.EncodeToString(raw), nil
}

// EncodeRevertCommand 将 RevertPayload 编码为 `/__plume_revert <base64>` 命令文本。
func EncodeRevertCommand(payload RevertPayload) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return "/" + RevertCommandName + " " + base64.StdEncoding.EncodeToString(raw), nil
}

// IsInternalCommandName 报告斜杠命令名是否为 Plume 桥接内部私有命令（应对用户命令列表隐藏）。
func IsInternalCommandName(name string) bool {
	trimmed := strings.TrimPrefix(strings.TrimSpace(name), "/")
	return trimmed == SyncCommandName || trimmed == RevertCommandName || strings.HasPrefix(trimmed, "__plume_")
}

// ParseApprovalTitle 解析桥接扩展经 ctx.ui.confirm 发出的结构化工具审批标题。
func ParseApprovalTitle(title string) (ApprovalRequest, bool) {
	if !strings.HasPrefix(title, ApprovalTitlePrefix) {
		return ApprovalRequest{}, false
	}
	raw := strings.TrimPrefix(title, ApprovalTitlePrefix)
	var req ApprovalRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil || strings.TrimSpace(req.ToolName) == "" {
		return ApprovalRequest{}, false
	}
	return req, true
}

// ParseFileEvent 解析 setStatus(__plume_event) 中的文件变更快照载荷。
func ParseFileEvent(statusKey, statusText string) (FileEvent, bool) {
	if statusKey != StatusEventKey || strings.TrimSpace(statusText) == "" {
		return FileEvent{}, false
	}
	var ev FileEvent
	if err := json.Unmarshal([]byte(statusText), &ev); err != nil {
		return FileEvent{}, false
	}
	if ev.Kind != "file_will_write" && ev.Kind != "file_changed" {
		return FileEvent{}, false
	}
	return ev, true
}

// ParseAck 解析 setStatus(__plume_bridge_ack) 中的命令回执载荷。
func ParseAck(statusKey, statusText string) (Ack, bool) {
	if statusKey != StatusAckKey || strings.TrimSpace(statusText) == "" {
		return Ack{}, false
	}
	var ack Ack
	if err := json.Unmarshal([]byte(statusText), &ack); err != nil || ack.Op == "" {
		return Ack{}, false
	}
	return ack, true
}
