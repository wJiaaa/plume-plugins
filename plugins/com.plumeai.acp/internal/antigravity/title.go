// title.go 实现隔离只读的会话自动标题生成与标题文本清洗，防止污染主对话上下文。
package antigravity

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.acp/internal/acp"
)

const (
	DefaultTitleTimeout = 15 * time.Second
	maxTitleInputRunes  = 500
	maxTitleOutputRunes = 30
	minTitleOutputRunes = 2
	maxTitleRawBytes    = 4096
)

var (
	thinkBlockRe       = regexp.MustCompile(`(?is)<think>.*?</think>`)
	titlePrefixRe      = regexp.MustCompile(`(?i)^(?:对话标题|会话标题|标题|title|session\s+title|chat\s+title)\s*[:：\-—]\s*`)
	markdownLeadRe     = regexp.MustCompile(`^[#>*\-\s]+`)
	whitespaceCollapse = regexp.MustCompile(`\s+`)
)

// TitleGenOptions 配置隔离自动标题生成调用。
type TitleGenOptions struct {
	Bridge           acp.StdioBridge
	OverridePath     string
	SourceGeminiDir  string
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
	// 仅取第一行非空内容。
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
	runes := []rune(s)
	if len(runes) < minTitleOutputRunes {
		return ""
	}
	if len(runes) > maxTitleOutputRunes {
		return strings.TrimSpace(string(runes[:maxTitleOutputRunes]))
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

// GenerateSessionTitle 拉起隔离只读临时子进程生成会话标题，任何失败静默返回 "" 且立即强杀子进程。
func GenerateSessionTitle(ctx context.Context, opts TitleGenOptions) string {
	if opts.Bridge == nil || strings.TrimSpace(opts.UserMessage) == "" {
		return ""
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTitleTimeout
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	spec := BuildIsolatedProbeLaunchSpec(opts.OverridePath)
	spawned, err := acp.SpawnWithLaunchSpec(tctx, opts.Bridge, spec)
	if err != nil {
		return ""
	}

	var rpc *acp.RPCClient
	defer func() {
		if rpc != nil {
			rpc.Dispose("title_done", nil)
		}
		kctx, kcancel := context.WithTimeout(context.Background(), 3*time.Second)
		// 标题子进程阅后即焚，已退出则安全忽略 kill 错误。
		_, _ = opts.Bridge.Kill(kctx, spawned.ProcID, true)
		kcancel()
	}()

	rpc, err = acp.NewRPCClient(acp.RPCClientOptions{
		Bridge:         opts.Bridge,
		ProcID:         spawned.ProcID,
		DefaultTimeout: timeout,
	})
	if err != nil {
		return ""
	}

	var (
		mu            sync.Mutex
		text          strings.Builder
		abortedByTool bool
	)
	conn, err := acp.NewConnection(rpc, DefaultDialect, acp.ConnectionHandlers{
		OnSessionUpdate: func(_ string, upd acp.RawSessionUpdate) {
			switch firstString(upd, "sessionUpdate", "type") {
			case "tool_call", "tool_call_update":
				// 标题生成严格禁止工具行为：一旦模型尝试调工具立即取消并丢弃输出。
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
				if !abortedByTool && text.Len() < maxTitleRawBytes {
					rem := maxTitleRawBytes - text.Len()
					if len(chunk) > rem {
						chunk = sliceTitleUTF8Bytes(chunk, rem)
					}
					text.WriteString(chunk)
				}
				mu.Unlock()
			}
		},
		OnPermission: func(_ context.Context, _ acp.PermissionRequest) acp.PermissionOutcome {
			return acp.PermissionOutcome{Outcome: "cancelled"}
		},
		OnElicitation: func(_ context.Context, _ acp.ElicitationRequest) acp.ElicitationResult {
			return acp.ElicitationResult{Action: "cancel"}
		},
	})
	if err != nil {
		return ""
	}

	if _, err := conn.Initialize(tctx, opts.ClientName, opts.ClientVersion, timeout); err != nil {
		return ""
	}
	sess, err := conn.SessionNew(tctx, acp.SessionNewParams{
		CWD:        spawned.ResolvedCWD,
		MCPServers: []acp.HTTPMCPServer{},
	}, timeout)
	if err != nil || sess.SessionID == "" {
		return ""
	}
	if modelID := strings.TrimSpace(opts.ModelID); modelID != "" {
		// 若指定模型切换失败则回退默认模型继续生成标题。
		_, _ = conn.SessionSetConfigOption(tctx, sess.SessionID, "model", modelID, 5*time.Second)
	}

	promptText, _ := PreprocessPrompt(BuildTitlePrompt(opts.UserMessage, opts.AssistantMessage), false, PromptBudgetBytes)
	if _, err := conn.SessionPrompt(tctx, sess.SessionID, []acp.ContentBlock{{Type: "text", Text: promptText}}, timeout); err != nil {
		return ""
	}
	mu.Lock()
	aborted := abortedByTool
	raw := text.String()
	mu.Unlock()
	if aborted {
		return ""
	}
	return CleanSessionTitle(raw)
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
