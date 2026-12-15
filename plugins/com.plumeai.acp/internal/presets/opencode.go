// opencode.go 定义 OpenCode CLI 固定槽位预设与方言扩展：
// 注入 OPENCODE_CLIENT=acp 与 OPENCODE_ENABLE_QUESTION_TOOL=false，宣告 opencode/child-session-updates，
// Plan/Build 模式、剥离 "${title}: " 子代理前缀、识 _meta.isReplay、解析 compaction/retry 与跨目录 -32602。
package presets

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

// OpenCodeDialect 实现 OpenCode ACP 方言扩展。
type OpenCodeDialect struct {
	acpkit.BaseDialect
}

var (
	_ acpkit.Dialect                   = OpenCodeDialect{}
	_ acpkit.ModeHintDialect           = OpenCodeDialect{}
	_ acpkit.ClientCapabilitiesDialect = OpenCodeDialect{}
	_ acpkit.AuthPolicyDialect         = OpenCodeDialect{}
	_ acpkit.MCPPolicyDialect          = OpenCodeDialect{}
	_ acpkit.CompactionDialect         = OpenCodeDialect{}
)

// DefaultOpenCodeDialect 是全局无状态的 OpenCode 方言实例。
var DefaultOpenCodeDialect = OpenCodeDialect{
	BaseDialect: acpkit.BaseDialect{ProviderName: EngineOpenCode},
}

// PlanModeID 返回 OpenCode 的只读 Plan 模式标识。
func (OpenCodeDialect) PlanModeID() string { return "plan" }

// DefaultModeID 返回 OpenCode 的默认可写 Build 模式标识。
func (OpenCodeDialect) DefaultModeID() string { return "build" }

// ClientCapabilitiesMeta 宣告 OpenCode 子会话更新订阅扩展能力。
func (OpenCodeDialect) ClientCapabilitiesMeta() map[string]any {
	return map[string]any{"opencode/child-session-updates": true}
}

// DisableAutoAuthenticate 返回 true：OpenCode 协议内 authenticate 为空壳，禁用自动协议登录。
func (OpenCodeDialect) DisableAutoAuthenticate() bool { return true }

// IsAuthRequiredError 未命中特例时交回 acpkit 默认错误分类。
func (OpenCodeDialect) IsAuthRequiredError(_ error) (bool, bool) { return false, false }

// AcceptsUnadvertisedHTTPMCP 返回 false：OpenCode 按 initialize 实际宣告能力协商 MCP。
func (OpenCodeDialect) AcceptsUnadvertisedHTTPMCP() bool { return false }

// CompactMethod 返回空串（OpenCode 走标准 /compact 命令）。
func (OpenCodeDialect) CompactMethod() string { return "" }

// CompactSlashCommand 返回 OpenCode 压缩斜杠命令。
func (OpenCodeDialect) CompactSlashCommand() string { return "/compact" }

// ParseChildUpdate 解析 OpenCode `opencode/session/child_update` 与 `_opencode/session/child_update`，
// 识别 `_meta.isReplay` 回放帧并剥离正文中的 "${title}: " 重复前缀。
func (OpenCodeDialect) ParseChildUpdate(method string, params json.RawMessage) (acpkit.ChildActivity, bool) {
	if (method != "opencode/session/child_update" && method != "_opencode/session/child_update" && method != "session/child_update") || len(params) == 0 {
		return acpkit.ChildActivity{}, false
	}
	var payload map[string]any
	if json.Unmarshal(params, &payload) != nil || len(payload) == 0 {
		return acpkit.ChildActivity{}, false
	}
	if isOpenCodeReplayPayload(payload) {
		return acpkit.ChildActivity{}, false
	}
	act, ok := acpkit.ParseChildActivityPayload(payload)
	if !ok {
		return acpkit.ChildActivity{}, false
	}
	if act.Line == "" {
		act.Line = firstStr(payload, "line", "text", "message", "delta")
	}
	if title := strings.TrimSpace(act.Label); title != "" {
		prefix := title + ": "
		act.Line = strings.TrimPrefix(act.Line, prefix)
	}
	return act, true
}

// OpenCodeChildMeta 提取 OpenCode 子代理更新中用于向 pool.RegisterChildSession 注册路由的 childSessionId 与 title。
func OpenCodeChildMeta(method string, params json.RawMessage) (childSessionID, title string, isReplay bool, ok bool) {
	if (method != "opencode/session/child_update" && method != "_opencode/session/child_update") || len(params) == 0 {
		return "", "", false, false
	}
	var payload map[string]any
	if json.Unmarshal(params, &payload) != nil {
		return "", "", false, false
	}
	if isOpenCodeReplayPayload(payload) {
		return "", "", true, true
	}
	cid := firstStr(payload, "childSessionId", "child_session_id", "sessionId", "childId")
	if cid == "" {
		if sub, ok2 := payload["child"].(map[string]any); ok2 {
			cid = firstStr(sub, "sessionId", "id")
		}
	}
	if cid == "" {
		return "", "", false, false
	}
	title = firstStr(payload, "title", "label", "name")
	if title == "" {
		if sub, ok2 := payload["child"].(map[string]any); ok2 {
			title = firstStr(sub, "title", "label", "name")
		}
	}
	return cid, title, false, true
}

// StripOpenCodeChildTitlePrefix 去除 OpenCode 子会话消息中的 "${title}: " 前缀。
func StripOpenCodeChildTitlePrefix(title, text string) string {
	t := strings.TrimSpace(title)
	if t == "" || text == "" {
		return text
	}
	return strings.TrimPrefix(text, t+": ")
}

// OpenCodeSessionInfoEvent 描述 OpenCode 在 session_info_update._meta 中上报的压缩与重试通知。
type OpenCodeSessionInfoEvent struct {
	CompactionStatus  string
	CompactionSummary string
	RetryMessage      string
	RetryAttempt      int
}

// ParseOpenCodeSessionInfoMeta 解析 session_info_update._meta["opencode/compaction"] 与 ["opencode/retry"]。
func ParseOpenCodeSessionInfoMeta(meta map[string]any) (OpenCodeSessionInfoEvent, bool) {
	if len(meta) == 0 {
		return OpenCodeSessionInfoEvent{}, false
	}
	var ev OpenCodeSessionInfoEvent
	matched := false
	if rawComp, ok := meta["opencode/compaction"]; ok && rawComp != nil {
		matched = true
		switch v := rawComp.(type) {
		case map[string]any:
			ev.CompactionStatus = firstStr(v, "status", "phase", "state")
			ev.CompactionSummary = firstStr(v, "summary", "message", "text")
		case string:
			ev.CompactionSummary = strings.TrimSpace(v)
		case bool:
			if v {
				ev.CompactionStatus = "completed"
			}
		}
	}
	if rawRetry, ok := meta["opencode/retry"]; ok && rawRetry != nil {
		matched = true
		switch v := rawRetry.(type) {
		case map[string]any:
			ev.RetryMessage = firstStr(v, "message", "reason", "error")
			switch att := v["attempt"].(type) {
			case float64:
				if att > 0 {
					ev.RetryAttempt = int(att)
				}
			case int:
				if att > 0 {
					ev.RetryAttempt = att
				}
			case int64:
				if att > 0 {
					ev.RetryAttempt = int(att)
				}
			}
		case string:
			ev.RetryMessage = strings.TrimSpace(v)
		}
	}
	return ev, matched
}

// IsOpenCodeCrossDirLoadError 判断 session/load 错误是否为 OpenCode 跨目录 -32602 拒绝。
func IsOpenCodeCrossDirLoadError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *acpkit.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == -32602 {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "-32602") && (strings.Contains(lower, "directory") || strings.Contains(lower, "cwd") || strings.Contains(lower, "invalid params"))
}

// FormatOpenCodeColdStartError 将 OpenCode 冷启动 -32603 内部错误转为可执行的友好诊断文案。
func FormatOpenCodeColdStartError(err error) string {
	if err == nil {
		return ""
	}
	var rpcErr *acpkit.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == -32603 {
		return fmt.Sprintf("OpenCode ACP cold-start failed (-32603): %s. Verify provider credentials (`opencode auth login`) or run `opencode` once in terminal to initialize its config.", strings.TrimSpace(rpcErr.Message))
	}
	return err.Error()
}

func isOpenCodeReplayPayload(payload map[string]any) bool {
	if payload["isReplay"] == true {
		return true
	}
	if m, ok := payload["_meta"].(map[string]any); ok {
		if m["isReplay"] == true {
			return true
		}
	}
	if u, ok := payload["update"].(map[string]any); ok {
		if m, ok2 := u["_meta"].(map[string]any); ok2 && m["isReplay"] == true {
			return true
		}
	}
	return false
}

func buildOpenCodePreset() Preset {
	hints := append([]enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootHome, Subpath: ".opencode/bin"},
	}, commonUserCLIHints()[1:]...)
	return Preset{
		ID:          EngineOpenCode,
		DisplayName: "OpenCode (ACP)",
		Binary:      "opencode",
		Args:        []string{"acp"},
		SearchHints: hints,
		Env: map[string]string{
			"OPENCODE_CLIENT":               "acp",
			"OPENCODE_ENABLE_QUESTION_TOOL": "false",
		},
		AuthGuide:           "Run `opencode auth login` (or configure a provider in `opencode`) in your terminal and retry.",
		SettingsOverrideKey: "override_path_opencode",
		Dialect:             DefaultOpenCodeDialect,
		ClientCapabilitiesMeta: map[string]any{
			"opencode/child-session-updates": true,
		},
		LinksFileMentions:       true,
		SupportsSteer:           false,
		SupportsPlanMode:        true,
		SupportsFork:            true,
		DeleteProbeSession:      true,
		DisableAutoAuthenticate: true,
		CompactCommand:          "/compact",
	}
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
