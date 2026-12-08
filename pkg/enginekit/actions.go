// actions.go 实现 v2.2 外部引擎回合动作统一路由（"" | oneshot | title | compact | revert | fork）
// 及自动会话标题提取与清洗辅助。
package enginekit

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// ActionDefault 表示常规对话回合（空 action）。
	ActionDefault = ""
	// ActionOneshot 表示只读隔离单轮文本生成（不污染常规会话状态）。
	ActionOneshot = "oneshot"
	// ActionTitle 表示自动会话标题生成动作。
	ActionTitle = "title"
	// ActionCompact 表示原生上下文压缩动作。
	ActionCompact = "compact"
	// ActionRevert 表示原生会话回合原地回退动作。
	ActionRevert = "revert"
	// ActionFork 表示从源会话分叉出新会话动作。
	ActionFork = "fork"

	defaultMaxTitleRunes = 30
	maxTitleInputRunes   = 500
)

// TurnActionFunc 处理某一类引擎回合动作的回调函数签名。
type TurnActionFunc func(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error)

// ActionRouter 将 engine.turn_start 请求按 req.Action 路由至对应处理器，
// 统一校验合法动作枚举、ctx 取消与分叉前置参数，未实现的显式动作返回 CodeUnsupported。
type ActionRouter struct {
	Default TurnActionFunc
	Oneshot TurnActionFunc
	Title   TurnActionFunc
	Compact TurnActionFunc
	Revert  TurnActionFunc
	Fork    TurnActionFunc
}

// Dispatch 按 req.Action 校验并分派单次引擎回合请求。
func (r ActionRouter) Dispatch(ctx context.Context, run pluginsdk.EngineTurnRun) (pluginapi.EngineTurnResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return pluginapi.EngineTurnResult{StopReason: "aborted"}, nil
	}
	action := strings.TrimSpace(run.Request.Action)
	if !pluginapi.ValidEngineTurnAction(action) {
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(
			pluginapi.CodeInvalidArgument,
			fmt.Sprintf("invalid engine turn action %q", action),
		)
	}
	if action == ActionFork {
		srcID := strings.TrimSpace(run.Request.SourceSessionID)
		dstID := strings.TrimSpace(run.Request.SessionID)
		if srcID == "" || srcID == dstID {
			return pluginapi.EngineTurnResult{}, pluginapi.NewError(
				pluginapi.CodeInvalidArgument,
				"action=fork requires a distinct non-empty sourceSessionId",
			)
		}
	}

	var fn TurnActionFunc
	switch action {
	case ActionDefault:
		fn = r.Default
	case ActionOneshot:
		fn = r.Oneshot
	case ActionTitle:
		fn = r.Title
	case ActionCompact:
		fn = r.Compact
	case ActionRevert:
		fn = r.Revert
	case ActionFork:
		fn = r.Fork
	}
	if fn == nil {
		name := action
		if name == "" {
			name = "default"
		}
		return pluginapi.EngineTurnResult{}, pluginapi.NewError(
			pluginapi.CodeUnsupported,
			fmt.Sprintf("engine does not support action %q", name),
		)
	}
	return fn(ctx, run)
}

// CleanSessionTitle 清洗模型生成的自动会话标题：取首非空行、去除包裹引号/Markdown 符号与末尾句号，并限制长度。
func CleanSessionTitle(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = defaultMaxTitleRunes
	}
	s := SanitizeUTF8(raw)
	var line string
	for _, part := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			line = trimmed
			break
		}
	}
	if line == "" {
		return ""
	}
	line = strings.TrimLeft(line, "#*-•> \t")
	line = strings.TrimSpace(line)
	// i18n-exempt: 标题清洗需剥离模型输出首尾中英文引号与句末标点，非 UI 展示文案。
	line = strings.Trim(line, "\"'`“”‘’《》【】")
	line = strings.TrimRight(line, "。.!！?？:：;；")
	line = strings.TrimSpace(line)

	var b strings.Builder
	b.Grow(len(line))
	prevSpace := false
	for _, r := range line {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	clean := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(clean) <= maxRunes {
		return clean
	}
	runes := []rune(clean)
	return strings.TrimSpace(string(runes[:maxRunes]))
}

// BuildTitlePrompt 构造面向自动会话标题动作（action="title"）的简短、确定性提示词。
func BuildTitlePrompt(userText, assistantText string) string {
	u := truncateRunesCompact(SanitizeUTF8(userText), maxTitleInputRunes)
	a := truncateRunesCompact(SanitizeUTF8(assistantText), maxTitleInputRunes)
	var b strings.Builder
	b.WriteString("Generate a concise session title (under 20 characters, same language as the user, plain text only, no quotes or punctuation). Do not invoke any tools, read files, or run commands.\n\nUser:\n")
	b.WriteString(u)
	if a != "" {
		b.WriteString("\n\nAssistant:\n")
		b.WriteString(a)
	}
	return b.String()
}

func truncateRunesCompact(s string, maxRunes int) string {
	t := strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(t) <= maxRunes {
		return t
	}
	runes := []rune(t)
	return strings.TrimSpace(string(runes[:maxRunes]))
}
