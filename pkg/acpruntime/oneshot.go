// oneshot.go 实现隔离只读单轮文本生成（oneshot）与会话自动标题生成，防止污染主对话上下文并禁止任何工具调用。
package acpruntime

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/pkg/acpkit"
	"github.com/wJiaaa/plume-plugins/pkg/enginekit"
)

const (
	DefaultTitleTimeout   = 15 * time.Second
	DefaultOneshotTimeout = 60 * time.Second
	maxTitleOutputRunes   = 30
	minTitleOutputRunes   = 2
	maxTitleRawBytes      = 4096
)

// i18n-exempt: 标题清洗解析正则，仅匹配模型偶发输出的常见中英文前缀与标点，非 UI 展示文案。
var (
	thinkBlockRe       = regexp.MustCompile(`(?is)<think>.*?</think>`)
	titlePrefixRe      = regexp.MustCompile(`(?i)^(?:对话标题|会话标题|标题|title|session\s+title|chat\s+title)\s*[:：\-—]\s*`)
	markdownLeadRe     = regexp.MustCompile(`^[#>*\-\s]+`)
	whitespaceCollapse = regexp.MustCompile(`\s+`)
)

// ErrOneshotToolForbidden 表示隔离只读单轮推理中模型违规尝试调用工具而被中止。
var ErrOneshotToolForbidden = errors.New("isolated oneshot turn aborted: tool calls are forbidden")

// OneshotOptions 配置隔离只读单轮文本生成（action="oneshot" / action="title" 共用底层直跑执行器）。
type OneshotOptions struct {
	ProcessSpec        enginekit.ProcessSpec
	Dialect            acpkit.Dialect
	ClientCapabilities *acpkit.ClientCapabilities
	ModelID            string
	Prompt             string
	SystemPromptAppend string
	TurnContext        string
	ClientName         string
	ClientVersion      string
	Timeout            time.Duration
	MaxRawBytes        int
	DefuseSlash        func(string) string
	PreprocessPrompt   func(text string, isUserMessage bool) string
	OnTextDelta        func(string)
	Spawn              SpawnFunc
}

// OneshotResult 描述隔离只读单轮推理的输出文本与真实用量（绝不伪造 InputTokens）。
type OneshotResult struct {
	Text          string
	StopReason    string
	Usage         *acpkit.PromptUsage
	AbortedByTool bool
}

// TitleGenOptions 配置隔离自动标题生成调用。
type TitleGenOptions struct {
	ProcessSpec        enginekit.ProcessSpec
	Dialect            acpkit.Dialect
	ClientCapabilities *acpkit.ClientCapabilities
	ModelID            string
	UserMessage        string
	AssistantMessage   string
	ClientName         string
	ClientVersion      string
	Timeout            time.Duration
	DefuseSlash        func(string) string
	PreprocessPrompt   func(text string, isUserMessage bool) string
	Spawn              SpawnFunc
}

// BuildTitlePrompt 委托 enginekit.BuildTitlePrompt 构造用于隔离标题生成的精简提示词。
func BuildTitlePrompt(userMsg, assistantMsg string) string {
	return enginekit.BuildTitlePrompt(userMsg, assistantMsg)
}

// CleanSessionTitle 清洗模型输出的标题：去思考块、代码围栏、前缀、成对引号括号与末尾标点，限制在 2..30 字符。
func CleanSessionTitle(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	s := thinkBlockRe.ReplaceAllString(raw, "")
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.Index(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			s = trimmed
			break
		}
	}
	s = markdownLeadRe.ReplaceAllString(s, "")
	s = titlePrefixRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	s = stripWrappingPairs(s)
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.Trim(s, "`")
	s = whitespaceCollapse.ReplaceAllString(strings.TrimSpace(s), " ")
	// i18n-exempt: 标题末尾标点裁剪集合。
	s = strings.TrimRight(s, "。.!！?？;；:：,，")
	s = strings.TrimSpace(stripWrappingPairs(s))
	s = enginekit.CleanSessionTitle(s, maxTitleOutputRunes)
	if utf8.RuneCountInString(s) < minTitleOutputRunes {
		return ""
	}
	return s
}

func stripWrappingPairs(s string) string {
	// i18n-exempt: 标题外层成对引号/书名号剥离表。
	pairs := [][2]string{
		{`"`, `"`}, {`'`, `'`}, {"「", "」"}, {"『", "』"}, {"《", "》"}, {"【", "】"}, {"“", "”"}, {"‘", "’"},
	}
	for changed := true; changed; {
		changed = false
		for _, p := range pairs {
			if strings.HasPrefix(s, p[0]) && strings.HasSuffix(s, p[1]) && len(s) > len(p[0])+len(p[1]) {
				s = strings.TrimSpace(s[len(p[0]) : len(s)-len(p[1])])
				changed = true
			}
		}
	}
	return s
}

// RunOneshot 拉起隔离临时直跑 ACP 子进程执行单轮纯文本推理：
// 零会话持久化、零工具/权限/提问放行、一旦检测到工具调用立即中止并强杀子进程。
func RunOneshot(ctx context.Context, opts OneshotOptions) (OneshotResult, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return OneshotResult{}, errors.New("RunOneshot requires non-empty Prompt")
	}
	if strings.TrimSpace(opts.ProcessSpec.Binary) == "" {
		return OneshotResult{}, errors.New("RunOneshot requires ProcessSpec.Binary")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultOneshotTimeout
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	spawnFn := opts.Spawn
	if spawnFn == nil {
		spawnFn = enginekit.SpawnDirectProcess
	}
	dialect := opts.Dialect
	if dialect == nil {
		dialect = acpkit.BaseDialect{}
	}
	proc, err := spawnFn(tctx, opts.ProcessSpec)
	if err != nil {
		return OneshotResult{}, err
	}

	var rpc *acpkit.RPCClient
	defer func() {
		if rpc != nil {
			rpc.Dispose("oneshot_done", nil)
		}
		_ = proc.Terminate(3 * time.Second)
	}()

	rpc, err = acpkit.NewRPCClient(acpkit.RPCClientOptions{
		Process:        proc,
		DefaultTimeout: timeout,
	})
	if err != nil {
		return OneshotResult{}, err
	}

	var (
		mu            sync.Mutex
		text          strings.Builder
		abortedByTool bool
	)
	conn, err := acpkit.NewConnection(acpkit.ConnectionOptions{
		RPC:                rpc,
		Dialect:            dialect,
		ClientInfo:         acpkit.ClientInfo{Name: opts.ClientName, Version: opts.ClientVersion},
		ClientCapabilities: opts.ClientCapabilities,
		Handlers: acpkit.ConnectionHandlers{
			OnSessionUpdate: func(_ string, upd acpkit.RawSessionUpdate) {
				switch firstString(upd, "sessionUpdate", "type") {
				case "tool_call", "tool_call_update":
					mu.Lock()
					abortedByTool = true
					mu.Unlock()
					cancel()
					return
				case "agent_message_chunk":
					chunk := extractUpdateText(upd)
					if chunk == "" {
						return
					}
					mu.Lock()
					if abortedByTool {
						mu.Unlock()
						return
					}
					if opts.MaxRawBytes > 0 {
						if text.Len() >= opts.MaxRawBytes {
							mu.Unlock()
							return
						}
						rem := opts.MaxRawBytes - text.Len()
						if len(chunk) > rem {
							chunk = sliceUTF8Bytes(chunk, rem)
						}
					}
					text.WriteString(chunk)
					mu.Unlock()
					if opts.OnTextDelta != nil && chunk != "" {
						opts.OnTextDelta(chunk)
					}
				}
			},
			OnPermission: func(_ context.Context, _ acpkit.PermissionRequest) acpkit.PermissionOutcome {
				return acpkit.PermissionOutcome{Outcome: "cancelled"}
			},
			OnElicitation: func(_ context.Context, _ acpkit.ElicitationRequest) acpkit.ElicitationResult {
				return acpkit.ElicitationResult{Action: "cancel"}
			},
		},
	})
	if err != nil {
		return OneshotResult{}, err
	}

	initRes, err := conn.Initialize(tctx, timeout)
	if err != nil {
		return OneshotResult{}, err
	}
	sysDelivery := acpkit.ResolveSystemPromptDelivery(dialect, &initRes, opts.SystemPromptAppend)

	sess, err := conn.SessionNew(tctx, acpkit.SessionNewParams{
		CWD:          proc.ResolvedCWD(),
		MCPServers:   []acpkit.MCPServer{},
		SystemPrompt: sysDelivery.V2Param,
		Meta:         sysDelivery.SessionMeta,
	}, timeout)
	if err != nil || sess.SessionID == "" {
		if err == nil {
			err = errors.New("ACP session/new returned empty sessionId for oneshot")
		}
		return OneshotResult{}, err
	}
	if modelID := strings.TrimSpace(opts.ModelID); modelID != "" {
		if _, err := conn.SessionSetConfigOption(tctx, sess.SessionID, acpkit.NewSelectConfigValue("model", modelID), 5*time.Second); err != nil {
			if !dialect.SupportsLegacySetModel(&initRes) || conn.SessionSetModel(tctx, sess.SessionID, modelID, 5*time.Second) != nil {
				return OneshotResult{}, fmt.Errorf("model %q not found or rejected for oneshot: %w", modelID, err)
			}
		}
	}

	rawPrompt := opts.Prompt
	var leadParts []string
	if sysDelivery.FallbackText != "" {
		fb := sysDelivery.FallbackText
		if opts.DefuseSlash != nil {
			fb = opts.DefuseSlash(fb)
		}
		leadParts = append(leadParts, "<plume_system_instructions>\n"+fb+"\n</plume_system_instructions>")
	}
	if tc := strings.TrimSpace(enginekit.SanitizeUTF8(opts.TurnContext)); tc != "" {
		if opts.DefuseSlash != nil {
			tc = opts.DefuseSlash(tc)
		}
		leadParts = append(leadParts, "<plume_turn_context>\n"+tc+"\n</plume_turn_context>")
	}
	if len(leadParts) > 0 {
		rawPrompt = strings.Join(leadParts, "\n\n") + "\n\n" + rawPrompt
	}
	promptText := rawPrompt
	if opts.PreprocessPrompt != nil {
		promptText = opts.PreprocessPrompt(promptText, false)
	}
	promptRes, err := conn.RunPromptTurn(tctx, sess.SessionID, []acpkit.ContentBlock{{Type: "text", Text: promptText}}, nil, timeout)

	mu.Lock()
	aborted := abortedByTool
	raw := text.String()
	mu.Unlock()
	if aborted {
		return OneshotResult{AbortedByTool: true}, ErrOneshotToolForbidden
	}
	if err != nil {
		return OneshotResult{}, err
	}
	return OneshotResult{
		Text:       raw,
		StopReason: promptRes.StopReason,
		Usage:      promptRes.Usage,
	}, nil
}

// GenerateSessionTitle 拉起隔离只读临时子进程生成会话标题，任何失败静默返回 "" 且立即终止子进程。
func GenerateSessionTitle(ctx context.Context, opts TitleGenOptions) string {
	if strings.TrimSpace(opts.UserMessage) == "" {
		return ""
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTitleTimeout
	}
	res, err := RunOneshot(ctx, OneshotOptions{
		ProcessSpec:        opts.ProcessSpec,
		Dialect:            opts.Dialect,
		ClientCapabilities: opts.ClientCapabilities,
		ModelID:            opts.ModelID,
		Prompt:             BuildTitlePrompt(opts.UserMessage, opts.AssistantMessage),
		ClientName:         opts.ClientName,
		ClientVersion:      opts.ClientVersion,
		Timeout:            timeout,
		MaxRawBytes:        maxTitleRawBytes,
		DefuseSlash:        opts.DefuseSlash,
		PreprocessPrompt:   opts.PreprocessPrompt,
		Spawn:              opts.Spawn,
	})
	if err != nil || res.AbortedByTool {
		return ""
	}
	return CleanSessionTitle(res.Text)
}

func extractUpdateText(upd map[string]any) string {
	if c, ok := upd["content"].(map[string]any); ok {
		if t, ok := c["text"].(string); ok {
			return t
		}
	}
	if t, ok := upd["text"].(string); ok {
		return t
	}
	if t, ok := upd["delta"].(string); ok {
		return t
	}
	return ""
}
