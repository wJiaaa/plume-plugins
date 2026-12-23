// preset.go 定义 OpenCode CLI 独立 ACP 插件的预设与方言扩展：
// 注入 OPENCODE_CLIENT=acp 与 OPENCODE_ENABLE_QUESTION_TOOL=false，宣告 opencode/child-session-updates，
// Plan/Build 模式、剥离 "${title}: " 子代理前缀、识 _meta.isReplay、解析 compaction/retry 与冷启动 -32603。
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/acpruntime"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	PluginID       = "com.plumeai.opencode"
	PluginVersion  = "0.1.3"
	EngineID       = "opencode"
	SettingsSlotID = "opencode-settings"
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
	BaseDialect: acpkit.BaseDialect{ProviderName: EngineID},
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

// ParseChildUpdate 解析 OpenCode `opencode/session/child_update` 与 `_opencode/session/child_update`。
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
		act.Line = acpruntime.FirstStr(payload, "line", "text", "message", "delta")
	}
	if title := strings.TrimSpace(act.Label); title != "" {
		act.Line = strings.TrimPrefix(act.Line, title+": ")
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
	cid := acpruntime.FirstStr(payload, "childSessionId", "child_session_id", "sessionId", "childId")
	if cid == "" {
		if sub, ok2 := payload["child"].(map[string]any); ok2 {
			cid = acpruntime.FirstStr(sub, "sessionId", "id")
		}
	}
	if cid == "" {
		return "", "", false, false
	}
	title = acpruntime.FirstStr(payload, "title", "label", "name")
	if title == "" {
		if sub, ok2 := payload["child"].(map[string]any); ok2 {
			title = acpruntime.FirstStr(sub, "title", "label", "name")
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
			ev.CompactionStatus = acpruntime.FirstStr(v, "status", "phase", "state")
			ev.CompactionSummary = acpruntime.FirstStr(v, "summary", "message", "text")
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
			ev.RetryMessage = acpruntime.FirstStr(v, "message", "reason", "error")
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

// BuildConfig 组装 com.plumeai.opencode 插件交给共享 acpruntime 的完整配置。
func BuildConfig(opts acpruntime.Options) acpruntime.Config {
	hints := append([]enginekit.BinarySearchHint{
		{Root: enginekit.SearchHintRootPath},
		{Root: enginekit.SearchHintRootHome, Subpath: ".opencode/bin"},
	}, acpruntime.CommonUserCLIHints()[1:]...)

	spec := acpruntime.EngineSpec{
		ID:          EngineID,
		DisplayName: "OpenCode (ACP)",
		Binary:      "opencode",
		Args:        []string{"acp"},
		SearchHints: hints,
		Env: map[string]string{
			"OPENCODE_CLIENT":               "acp",
			"OPENCODE_ENABLE_QUESTION_TOOL": "false",
		},
		AuthGuide:          "Run `opencode auth login` (or configure a provider in `opencode`) in your terminal and retry.",
		AuthGuideZh:        msgOpenCodeAuthGuideZh,
		AuthGuideEn:        "Run `opencode auth login` (or configure a provider in `opencode`) in your terminal and retry.",
		LoginCommand:       "opencode auth login",
		Dialect:            DefaultOpenCodeDialect,
		LinksFileMentions:  true,
		SupportsSteer:      false,
		SupportsPlanMode:   true,
		SupportsFork:       true,
		SupportsAutoTitle:  true,
		DeleteProbeSession: true,
	}

	return acpruntime.Config{
		Identity: pluginapi.Identity{
			ID:      PluginID,
			Version: PluginVersion,
			API:     pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11},
		},
		ToolConcurrency:    acpruntime.DefaultToolConcurrency,
		SettingsSlotID:     SettingsSlotID,
		SettingsTitleZh:    "OpenCode (ACP)",
		SettingsTitleEn:    "OpenCode (ACP)",
		SettingsSubtitleZh: msgOpenCodeSettingsSubtitleZh,
		SettingsSubtitleEn: "Trusted direct-execution OpenCode CLI via ACP",
		SettingsIcon:       "code",
		SettingsPriority:   22,
		Engine:             spec,
		Hooks: acpruntime.EngineHooks{
			FormatError: func(err error, _, _ string) (string, bool, bool) {
				var rpcErr *acpkit.RPCError
				if errors.As(err, &rpcErr) && rpcErr.Code == -32603 {
					return FormatOpenCodeColdStartError(err), false, true
				}
				return "", false, false
			},
			TransformChildSessionUpdate: func(_, label string, upd acpkit.RawSessionUpdate) acpkit.RawSessionUpdate {
				if label == "" {
					return upd
				}
				c, ok := upd["content"].(map[string]any)
				if !ok {
					return upd
				}
				t, ok2 := c["text"].(string)
				if !ok2 || !strings.HasPrefix(t, label+": ") {
					return upd
				}
				cp := make(map[string]any, len(c))
				for k, v := range c {
					cp[k] = v
				}
				cp["text"] = StripOpenCodeChildTitlePrefix(label, t)
				updCopy := make(acpkit.RawSessionUpdate, len(upd))
				for k, v := range upd {
					updCopy[k] = v
				}
				updCopy["content"] = cp
				return updCopy
			},
			ExtractChildSessionRegistration: OpenCodeChildMeta,
			HandleSessionInfoMeta: func(meta map[string]any, _ int) acpruntime.SessionInfoMetaResult {
				ocEv, matched := ParseOpenCodeSessionInfoMeta(meta)
				if !matched {
					return acpruntime.SessionInfoMetaResult{}
				}
				return acpruntime.SessionInfoMetaResult{
					RetryMessage:      ocEv.RetryMessage,
					RetryAttempt:      ocEv.RetryAttempt,
					HasCompaction:     ocEv.CompactionStatus != "" || ocEv.CompactionSummary != "",
					CompactionStatus:  ocEv.CompactionStatus,
					CompactionSummary: ocEv.CompactionSummary,
				}
			},
		},
		Options: opts,
	}
}
