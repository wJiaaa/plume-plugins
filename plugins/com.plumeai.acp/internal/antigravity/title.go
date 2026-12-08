// title.go 实现隔离只读单轮文本生成（oneshot）与会话自动标题生成，防止污染主对话上下文并禁止任何工具调用。
package antigravity

import (
	"context"
	"errors"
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
	maxTitleInputRunes    = 500
	maxTitleOutputRunes   = 30
	minTitleOutputRunes   = 2
	maxTitleRawBytes      = 4096
)

var (
	thinkBlockRe       = regexp.MustCompile(`(?is)<think>.*?</think>`)
	titlePrefixRe      = regexp.MustCompile(`(?i)^(?:对话标题|会话标题|标题|title|session\s+title|chat\s+title)\s*[:：\-—]\s*`)
	markdownLeadRe     = regexp.MustCompile(`^[#>*\-\s]+`)
	whitespaceCollapse = regexp.MustCompile(`\s+`)

	// ErrOneshotToolForbidden 表示隔离只读单轮推理中模型违规尝试调用工具而被中止。
	ErrOneshotToolForbidden = errors.New("isolated oneshot turn aborted: tool calls are forbidden")
)

// OneshotOptions 配置隔离只读单轮文本生成（action="oneshot" / action="title" 共用底层执行器）。
type OneshotOptions struct {
	Bridge             enginekit.StdioBridge
	OverridePath       string
	ModelID            string
	Prompt             string
	SystemPromptAppend string
	ClientName         string
	ClientVersion      string
	Timeout            time.Duration
	MaxRawBytes        int
	OnTextDelta        func(string)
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
	Bridge           enginekit.StdioBridge
	OverridePath     string
	ModelID          string
	UserMessage      string
	AssistantMessage string
	ClientName       string
	ClientVersion    string
	Timeout          time.Duration
}

// BuildTitlePrompt 构造用于隔离标题生成的精简提示词。
func BuildTitlePrompt(userMsg, assistantMsg string) string {
	u := truncateRunes(strings.TrimSpace(userMsg), maxTitleInputRunes)
	a := truncateRunes(strings.TrimSpace(assistantMsg), maxTitleInputRunes)
	var b strings.Builder
	b.WriteString("请根据以下对话内容生成一个简短的纯文本对话标题（不超过 18 个字，与用户语言一致）。只输出标题文本，不要加引号、序号、Markdown 或任何解释；严禁调用任何工具、读取文件或执行命令。\n\n用户：")
	b.WriteString(u)
	if a != "" {
		b.WriteString("\n\n助手：")
		b.WriteString(a)
	}
	return b.String()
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
	s = strings.TrimRight(s, "。.!！?？;；:：,，")
	s = strings.TrimSpace(stripWrappingPairs(s))
	s = enginekit.CleanSessionTitle(s, maxTitleOutputRunes)
	if utf8.RuneCountInString(s) < minTitleOutputRunes {
		return ""
	}
	return s
}

func stripWrappingPairs(s string) string {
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

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// RunOneshot 拉起隔离临时 agy 子进程执行单轮纯文本推理：
// 零会话持久化、零工具/权限/提问放行、一旦检测到工具调用立即中止并强杀子进程。
func RunOneshot(ctx context.Context, opts OneshotOptions) (OneshotResult, error) {
	if opts.Bridge == nil {
		return OneshotResult{}, errors.New("RunOneshot requires Bridge")
	}
	if strings.TrimSpace(opts.Prompt) == "" {
		return OneshotResult{}, errors.New("RunOneshot requires non-empty Prompt")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultOneshotTimeout
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	spec := BuildIsolatedProbeLaunchSpec(opts.OverridePath)
	spawned, err := opts.Bridge.Spawn(tctx, spec.ToSpawnRequest())
	if err != nil {
		return OneshotResult{}, err
	}

	var rpc *acpkit.RPCClient
	defer func() {
		if rpc != nil {
			rpc.Dispose("oneshot_done", nil)
		}
		kctx, kcancel := context.WithTimeout(context.Background(), 3*time.Second)
		// 阅后即焚子进程，已退出则安全忽略 kill 错误。
		_, _ = opts.Bridge.Kill(kctx, spawned.ProcID, true)
		kcancel()
	}()

	rpc, err = acpkit.NewRPCClient(acpkit.RPCClientOptions{
		Bridge:         opts.Bridge,
		ProcID:         spawned.ProcID,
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
		RPC:        rpc,
		Dialect:    DefaultDialect,
		ClientInfo: acpkit.ClientInfo{Name: opts.ClientName, Version: opts.ClientVersion},
		Handlers: acpkit.ConnectionHandlers{
			OnSessionUpdate: func(_ string, upd acpkit.RawSessionUpdate) {
				switch firstString(upd, "sessionUpdate", "type") {
				case "tool_call", "tool_call_update":
					// 隔离只读单轮严格禁止工具调用：一旦触发立即取消并丢弃输出。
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
							chunk = sliceTitleUTF8Bytes(chunk, rem)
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
	sysDelivery := acpkit.ResolveSystemPromptDelivery(DefaultDialect, &initRes, conn.ProtocolVersion(), opts.SystemPromptAppend)

	sess, err := conn.SessionNew(tctx, acpkit.SessionNewParams{
		CWD:          spawned.ResolvedCWD,
		MCPServers:   []acpkit.HTTPMCPServer{},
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
		// 指定模型切换失败时回退默认模型继续完成单轮推理。
		_, _ = conn.SessionSetConfigOption(tctx, sess.SessionID, "model", modelID, 5*time.Second)
	}

	rawPrompt := opts.Prompt
	if sysDelivery.FallbackText != "" {
		rawPrompt = "<plume_system_instructions>\n" + DefuseSlashMentions(sysDelivery.FallbackText, nil) + "\n</plume_system_instructions>\n\n" + rawPrompt
	}
	promptText, _ := PreprocessPrompt(rawPrompt, false, PromptBudgetBytes)
	promptRes, err := conn.SessionPrompt(tctx, sess.SessionID, []acpkit.ContentBlock{{Type: "text", Text: promptText}}, timeout)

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

// GenerateSessionTitle 拉起隔离只读临时子进程生成会话标题，任何失败静默返回 "" 且立即强杀子进程。
func GenerateSessionTitle(ctx context.Context, opts TitleGenOptions) string {
	if opts.Bridge == nil || strings.TrimSpace(opts.UserMessage) == "" {
		return ""
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTitleTimeout
	}
	res, err := RunOneshot(ctx, OneshotOptions{
		Bridge:        opts.Bridge,
		OverridePath:  opts.OverridePath,
		ModelID:       opts.ModelID,
		Prompt:        BuildTitlePrompt(opts.UserMessage, opts.AssistantMessage),
		ClientName:    opts.ClientName,
		ClientVersion: opts.ClientVersion,
		Timeout:       timeout,
		MaxRawBytes:   maxTitleRawBytes,
	})
	if err != nil || res.AbortedByTool {
		return ""
	}
	return CleanSessionTitle(res.Text)
}

func sliceTitleUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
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
