// qwen.go 定义 Qwen Code 固定槽位预设与方言扩展：
// 禁调 session/set_model（固定走 set_config_option("model")）、ask 下必发 default 模式、
// user_question 转 AskHuman 顶层回传 answers + proceed_once、放行 craft/drainMidTurnQueue 与 _qwencode/start_turn、
// /compress 压缩与屏蔽命令、_meta.parentToolCallId 子代理路由、忽略 preparing 空占位与 shell_result 解包。
package presets

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/antigravity"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const QwenListModelsMinVersion = "1.0.0"

// QwenDialect 实现 Qwen Code ACP 方言与受控反向请求扩展。
type QwenDialect struct {
	acpkit.BaseDialect
}

var (
	_ acpkit.Dialect                 = QwenDialect{}
	_ acpkit.ModeHintDialect         = QwenDialect{}
	_ acpkit.InboundExtensionDialect = QwenDialect{}
	_ acpkit.AuthPolicyDialect       = QwenDialect{}
	_ acpkit.MCPPolicyDialect        = QwenDialect{}
	_ acpkit.CompactionDialect       = QwenDialect{}
	_ acpkit.ModelPolicyDialect      = QwenDialect{}
)

// DefaultQwenDialect 是全局无状态的 Qwen Code 方言实例。
var DefaultQwenDialect = QwenDialect{
	BaseDialect: acpkit.BaseDialect{ProviderName: EngineQwen},
}

// PlanModeID 返回 Qwen Code 的只读 Plan 模式标识。
func (QwenDialect) PlanModeID() string { return "plan" }

// DefaultModeID 返回 Qwen Code 的默认审批模式标识。
func (QwenDialect) DefaultModeID() string { return "default" }

// SupportsLegacySetModel 永远返回 false：严禁对 Qwen 调用 session/set_model（会写坏 ~/.qwen/settings.json）。
func (QwenDialect) SupportsLegacySetModel(_ *acpkit.InitializeResult) bool { return false }

// ForbidsSetModel 返回 true：双重门控严禁对 Qwen 调用旧版 session/set_model。
func (QwenDialect) ForbidsSetModel() bool { return true }

// AcceptsUnadvertisedHTTPMCP 返回 false：Qwen 按 initialize 实际宣告能力协商 MCP。
func (QwenDialect) AcceptsUnadvertisedHTTPMCP() bool { return false }

// CompactMethod 返回空串（Qwen 走 /compress 斜杠命令）。
func (QwenDialect) CompactMethod() string { return "" }

// CompactSlashCommand 返回 Qwen 上下文压缩斜杠命令。
func (QwenDialect) CompactSlashCommand() string { return "/compress" }

// DisableAutoAuthenticate 返回 false（白名单非终端方式仍由 acpkit 4 道防线守护，绝不误清 Qwen 凭据）。
func (QwenDialect) DisableAutoAuthenticate() bool { return false }

// IsAuthRequiredError 过滤 Qwen workspace_change_in_progress / directory_not_trusted / session_busy 等非认证错误。
func (QwenDialect) IsAuthRequiredError(err error) (bool, bool) {
	if err == nil {
		return false, false
	}
	if acpkit.IsDirectoryNotTrustedError(err) || acpkit.IsSessionBusyError(err) {
		return false, true
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "workspace_change_in_progress") ||
		strings.Contains(lower, "workspace change in progress") ||
		(strings.Contains(lower, "model") && (strings.Contains(lower, "unavailable") || strings.Contains(lower, "not found") || strings.Contains(lower, "invalid"))) {
		return false, true
	}
	return false, false
}

// IsInteractionPermission 识别 Qwen 伪权限 user_question 请求。
func (QwenDialect) IsInteractionPermission(req acpkit.PermissionRequest) bool {
	return IsQwenUserQuestion(req)
}

// FilterSlashCommands 过滤 Qwen 内置生命周期命令 compress/clear/reset/new/logout。
func (QwenDialect) FilterSlashCommands(cmds []acpkit.SlashCommand) []acpkit.SlashCommand {
	if len(cmds) == 0 {
		return []acpkit.SlashCommand{}
	}
	withheld := map[string]bool{
		"compress": true,
		"clear":    true,
		"reset":    true,
		"new":      true,
		"logout":   true,
	}
	out := make([]acpkit.SlashCommand, 0, len(cmds))
	for _, cmd := range cmds {
		norm := strings.ToLower(strings.TrimLeft(strings.TrimSpace(cmd.Name), "/"))
		if norm == "" || withheld[norm] {
			continue
		}
		out = append(out, cmd)
	}
	return out
}

// HandleDialectRequest 在硬拦截 fs/* 与 terminal/* 之后处理 Qwen 专属非危险反向请求。
func (QwenDialect) HandleDialectRequest(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
	switch strings.TrimSpace(method) {
	case "craft/drainMidTurnQueue":
		return map[string]any{
			"messages":        []any{},
			"hasQueuedPrompt": false,
		}, true, nil
	case "_qwencode/start_turn":
		return map[string]any{
			"accepted": true,
		}, true, nil
	default:
		return nil, false, nil
	}
}

// IsQwenUserQuestion 判断入站 session/request_permission 是否属于 Qwen user_question 交互提问。
func IsQwenUserQuestion(req acpkit.PermissionRequest) bool {
	if req.ToolCall == nil || len(req.ToolCall.Meta) == 0 {
		return false
	}
	kind, _ := req.ToolCall.Meta["qwenInteractionKind"].(string)
	return strings.EqualFold(strings.TrimSpace(kind), "user_question")
}

type qwenQuestionItem struct {
	Key         string
	Prompt      string
	Options     []string
	MultiSelect bool
}

// HandleQwenUserQuestion 作为 acpkit.ApprovalBridgeContext.CustomInteractionHandler，
// 将 Qwen user_question 逐题转为 Plume AskHuman 提问卡，并将用户回答回填至 ExtraFields["answers"] + proceed_once。
func HandleQwenUserQuestion(
	ctx context.Context,
	actor acpkit.TurnActor,
	req acpkit.PermissionRequest,
	warningText string,
) (acpkit.PermissionOutcome, bool) {
	if !IsQwenUserQuestion(req) {
		return acpkit.PermissionOutcome{}, false
	}
	if actor == nil {
		return acpkit.PermissionOutcome{Outcome: "cancelled"}, true
	}

	questions := buildQwenQuestionItems(req, warningText)
	if len(questions) == 0 {
		return acpkit.PermissionOutcome{Outcome: "cancelled"}, true
	}

	answers := make(map[string]any, len(questions))
	for _, q := range questions {
		askReq := pluginsdk.AskHumanRequest{
			Question:         q.Prompt,
			Options:          q.Options,
			AllowCustomInput: true,
			AllowSkip:        false,
		}
		if q.MultiSelect && len(q.Options) > 0 {
			askReq.SelectionMode = "multi"
		}
		res, err := actor.AskHuman(ctx, askReq)
		if err != nil || !res.Answered || res.Declined || res.Skipped || res.Expired {
			return acpkit.PermissionOutcome{Outcome: "cancelled"}, true
		}
		var val string
		if len(res.Answers) > 0 {
			cleaned := make([]string, 0, len(res.Answers))
			for _, a := range res.Answers {
				if t := strings.TrimSpace(a); t != "" {
					cleaned = append(cleaned, t)
				}
			}
			val = strings.Join(cleaned, ", ")
		}
		if val == "" {
			val = strings.TrimSpace(res.Answer)
		}
		if val != "" {
			answers[q.Key] = val
		}
	}

	optID := selectQwenProceedOptionID(req.Options)
	if optID == "" {
		optID = "proceed_once"
	}
	return acpkit.PermissionOutcome{
		Outcome:     "selected",
		OptionID:    optID,
		ExtraFields: map[string]any{"answers": answers},
	}, true
}

func buildQwenQuestionItems(req acpkit.PermissionRequest, warningText string) []qwenQuestionItem {
	if req.ToolCall == nil {
		return nil
	}
	var out []qwenQuestionItem
	if rawQs, ok := req.ToolCall.RawInput["questions"].([]any); ok {
		for _, item := range rawQs {
			qm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			rawKey := firstStr(qm, "question", "prompt", "text", "header")
			if rawKey == "" {
				continue
			}
			displayPrompt := rawKey
			if warningText != "" && len(out) == 0 {
				displayPrompt = warningText + "\n\n" + rawKey
			}
			var opts []string
			if rawOpts, ok := qm["options"].([]any); ok {
				for _, ro := range rawOpts {
					switch ov := ro.(type) {
					case string:
						if s := strings.TrimSpace(ov); s != "" {
							opts = append(opts, s)
						}
					case map[string]any:
						if label := firstStr(ov, "label", "name", "value", "text"); label != "" {
							opts = append(opts, label)
						}
					}
				}
			}
			multi, _ := qm["multiSelect"].(bool)
			out = append(out, qwenQuestionItem{
				Key:         rawKey,
				Prompt:      displayPrompt,
				Options:     opts,
				MultiSelect: multi,
			})
		}
	}
	if len(out) > 0 {
		return out
	}
	rawKey := firstStr(req.ToolCall.RawInput, "question", "prompt", "message")
	if rawKey == "" {
		rawKey = firstNonEmpty(req.ToolCall.Title, "Please answer to continue.")
	}
	displayPrompt := rawKey
	if warningText != "" {
		displayPrompt = warningText + "\n\n" + rawKey
	}
	return []qwenQuestionItem{{Key: rawKey, Prompt: displayPrompt}}
}

func selectQwenProceedOptionID(options []acpkit.PermissionOption) string {
	for _, opt := range options {
		if strings.EqualFold(strings.TrimSpace(opt.OptionID), "proceed_once") {
			return opt.OptionID
		}
	}
	for _, opt := range options {
		if opt.OptionID != "" && strings.EqualFold(strings.TrimSpace(opt.Kind), "allow_once") {
			return opt.OptionID
		}
	}
	for _, opt := range options {
		if opt.OptionID != "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(opt.Kind)), "allow") {
			return opt.OptionID
		}
	}
	return ""
}

// IsQwenPreparingPlaceholder 判断工具事件是否为 Qwen `_meta.phase == "preparing"` 且 `rawInput` 为空对象的占位事件。
func IsQwenPreparingPlaceholder(raw map[string]any) bool {
	if len(raw) == 0 {
		return false
	}
	meta, _ := raw["_meta"].(map[string]any)
	phase, _ := meta["phase"].(string)
	if !strings.EqualFold(strings.TrimSpace(phase), "preparing") {
		return false
	}
	for _, k := range []string{"rawInput", "input", "arguments"} {
		if v, exists := raw[k]; exists && v != nil {
			if m, ok := v.(map[string]any); ok && len(m) > 0 {
				return false
			}
		}
	}
	return true
}

// ExtractQwenParentToolCallID 从 Qwen 工具事件的 `_meta.parentToolCallId` 提取父工具调用 ID 供子代理归属。
func ExtractQwenParentToolCallID(raw map[string]any) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	meta, _ := raw["_meta"].(map[string]any)
	if len(meta) == 0 {
		return "", false
	}
	if id := firstStr(meta, "parentToolCallId", "parent_tool_call_id"); id != "" {
		return id, true
	}
	return "", false
}

// DiscoverQwenModelsViaCLI 校验 Qwen CLI 版本并在 >= 1.0.0 时调用 `qwen --list-models`（滤除含 … 的截断 ID），
// 严格遵守 keepsEverySession=true 不开设任何临时 ACP 会话。
func DiscoverQwenModelsViaCLI(
	ctx context.Context,
	overridePath string,
	cli antigravity.VersionCheckResult,
	spawnFn func(context.Context, enginekit.ProcessSpec) (enginekit.Process, error),
) (antigravity.DiscoveredCatalog, string, error) {
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	p := fixedPresets[EngineQwen]
	ver := strings.TrimSpace(cli.Version)
	if ver == "" {
		vOut, vErr, err := runShortCommandOutput(ctx, spawnFn, enginekit.ProcessSpec{
			Binary:       p.Binary,
			OverridePath: strings.TrimSpace(overridePath),
			SearchHints:  p.SearchHints,
			Args:         []string{"--version"},
		}, 6*time.Second, 16*1024)
		if err == nil {
			ver = antigravity.ParseVersionOutput(vOut)
			if ver == "" {
				ver = antigravity.ParseVersionOutput(vErr)
			}
		}
	}
	supportsList := false
	if ver != "" {
		if cmp, err := antigravity.CompareSemver(ver, QwenListModelsMinVersion); err == nil && cmp >= 0 {
			supportsList = true
		}
	}
	var models []antigravity.DiscoveredModel
	if supportsList {
		outText, errText, err := runShortCommandOutput(ctx, spawnFn, enginekit.ProcessSpec{
			Binary:       p.Binary,
			OverridePath: strings.TrimSpace(overridePath),
			SearchHints:  p.SearchHints,
			Args:         []string{"--list-models"},
		}, 8*time.Second, 64*1024)
		if err != nil {
			detail := strings.TrimSpace(errText)
			if detail == "" {
				detail = err.Error()
			}
			if antigravity.IsUnauthorizedError(detail) {
				return antigravity.DiscoveredCatalog{}, ver, fmt.Errorf("%s", p.FormatAuthError(detail))
			}
		} else {
			models = ParseQwenListModels(outText)
		}
	}
	if len(models) == 0 {
		// qwen < 1.0 或 --list-models 无结果时返回合成默认模型，待首轮真实 session/new 热替换真实模型目录。
		models = []antigravity.DiscoveredModel{
			{ID: "default", Name: "Default", SupportsVision: true},
		}
	}
	return antigravity.DiscoveredCatalog{
		SchemaVersion:  antigravity.CatalogCacheSchemaVersion,
		EngineID:       EngineQwen,
		Fingerprint:    cli.Fingerprint,
		Version:        ver,
		Models:         models,
		DefaultModelID: models[0].ID,
		FetchedAtMs:    time.Now().UnixMilli(),
	}, ver, nil
}

// ParseQwenListModels 解析 `qwen --list-models` 输出，并严格过滤含 `…` 或 `...` 的截断模型 ID。
func ParseQwenListModels(raw string) []antigravity.DiscoveredModel {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		parsed := parseModelListJSON(trimmed)
		return filterTruncatedModelIDs(parsed)
	}
	return parseModelListLines(trimmed, true)
}

func parseModelListJSON(raw string) []antigravity.DiscoveredModel {
	var arr []any
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) != nil {
			return nil
		}
		if nested, ok := obj["models"].([]any); ok {
			arr = nested
		}
	}
	seen := map[string]bool{}
	out := make([]antigravity.DiscoveredModel, 0, len(arr))
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			id := strings.TrimSpace(v)
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, antigravity.DiscoveredModel{ID: id, Name: id, SupportsVision: true})
			}
		case map[string]any:
			id := firstStr(v, "id", "modelId", "model_id", "name")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			name := firstNonEmpty(firstStr(v, "displayName", "name"), id)
			desc := firstStr(v, "description")
			out = append(out, antigravity.DiscoveredModel{
				ID: id, Name: name, Description: desc, SupportsVision: true,
			})
		}
	}
	return out
}

func parseModelListLines(raw string, dropEllipsis bool) []antigravity.DiscoveredModel {
	seen := map[string]bool{}
	var out []antigravity.DiscoveredModel
	for _, line := range strings.Split(raw, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "-") || strings.HasPrefix(t, "─") || strings.HasPrefix(t, "=") {
			continue
		}
		fields := strings.Fields(t)
		if len(fields) == 0 {
			continue
		}
		id := strings.Trim(fields[0], "*•,")
		if id == "" || strings.EqualFold(id, "id") || strings.EqualFold(id, "model") || strings.EqualFold(id, "available") {
			continue
		}
		if dropEllipsis && (strings.Contains(id, "…") || strings.Contains(id, "...")) {
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, antigravity.DiscoveredModel{ID: id, Name: id, SupportsVision: true})
	}
	return out
}

func filterTruncatedModelIDs(models []antigravity.DiscoveredModel) []antigravity.DiscoveredModel {
	if len(models) == 0 {
		return nil
	}
	out := make([]antigravity.DiscoveredModel, 0, len(models))
	for _, m := range models {
		if strings.Contains(m.ID, "…") || strings.Contains(m.ID, "...") {
			continue
		}
		out = append(out, m)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func buildQwenPreset() Preset {
	return Preset{
		ID:                        EngineQwen,
		DisplayName:               "Qwen Code (ACP)",
		Binary:                    "qwen",
		Args:                      []string{"--acp"},
		SearchHints:               commonUserCLIHints(),
		AuthGuide:                 "Run `qwen` in your terminal and execute `/auth` to sign in.",
		SettingsOverrideKey:       "override_path_qwen",
		Dialect:                   DefaultQwenDialect,
		LinksFileMentions:         false,
		SupportsSteer:             false,
		SupportsPlanMode:          true,
		SupportsFork:              false,
		KeepsEverySession:         true,
		DisableLegacySetModel:     true,
		ForceExplicitDefaultOnAsk: true,
		CompactCommand:            "/compress",
	}
}
