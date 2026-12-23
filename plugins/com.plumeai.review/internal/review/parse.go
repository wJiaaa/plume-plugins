// parse.go 负责 /review 斜杠命令词法与参数解析、审阅力度规范化、偏好模型与目标类型识别。
package review

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

const (
	// PluginID 是代码审阅官方市场插件的发行标识。
	PluginID = "com.plumeai.review"
	// PluginVersion 是当前发行版本号，必须与 manifest.json 的 version 字段严格一致。
	PluginVersion = "0.1.0"
	// BriefToolName 是沉淀审阅意图简报的本地工具名。
	BriefToolName = "review_brief"
	// QualifiedBriefToolName 是宿主工具注册表中的全限定工具名。
	QualifiedBriefToolName = PluginID + "/" + BriefToolName
	// DelegateToolKind 是用于动态发现子智能体派发工具的语义类别，禁止硬编码具体工具名。
	DelegateToolKind = "delegate"
)

// PluginAPIRange 声明插件兼容的 Plume 插件契约版本区间（v2.8–v2.10，覆盖 TSX 卡片槽位）。
var PluginAPIRange = pluginapi.VersionRange{Major: 2, MinMinor: 8, MaxMinor: 10}

// Effort 表示代码审阅的投入力度档位。
type Effort string

const (
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"

	// DefaultEffort 是未配置或未显式指定时的默认审阅力度。
	DefaultEffort Effort = EffortMedium
)

// Settings 存储 com.plumeai.review 代码审阅插件的可持久化偏好配置。
type Settings struct {
	DefaultEffort Effort `json:"defaultEffort,omitempty"`
}

// EffectiveDefaultEffort 返回经规范化后的生效默认审阅力度（缺省为 medium）。
func (s Settings) EffectiveDefaultEffort() Effort {
	return NormalizeEffort(string(s.DefaultEffort))
}

// ToolMetaLite 描述会话可用工具的轻量只读元数据（零内部包依赖，供动态发现 delegate 工具使用）。
type ToolMetaLite struct {
	Name     string `json:"name"`
	Kind     string `json:"kind,omitempty"`
	Plugin   string `json:"plugin,omitempty"`
	Category string `json:"category,omitempty"`
	Builtin  bool   `json:"builtin,omitempty"`
}

// SessionRole 标识发起 /review 的会话角色类型（主会话、侧边聊天、子智能体）。
type SessionRole string

const (
	SessionRoleMain     SessionRole = "main"
	SessionRoleSideChat SessionRole = "sidechat"
	SessionRoleSubagent SessionRole = "subagent"
)

// TargetKind 标识 /review 解析出的审阅目标类别。
type TargetKind string

const (
	TargetLocal  TargetKind = "local"
	TargetPR     TargetKind = "pr"
	TargetRef    TargetKind = "ref"
	TargetFiles  TargetKind = "files"
	TargetCustom TargetKind = "custom"
)

var (
	// ErrInvalidEffort 表示 --effort 缺失或取值不在 low/medium/high 范围内。
	ErrInvalidEffort = errors.New("review: invalid effort (expected low, medium, or high)")
	// ErrInvalidFlag 表示遇到无法识别或格式错误的选项标志。
	ErrInvalidFlag = errors.New("review: unknown or invalid flag")
	// ErrUnclosedQuote 表示命令参数中存在未闭合的引号。
	ErrUnclosedQuote = errors.New("review: unclosed quote in arguments")
)

var (
	prNumberRe = regexp.MustCompile(`^(?:[1-9]\d*|#\d+|(?:pr|PR)[/#]\d+)$`)
	prURLRe    = regexp.MustCompile(`^https?://[^/\s]+/.+/(?:pull|pulls|merge_requests)/\d+(?:[/?#].*)?$`)
	shaHexRe   = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
)

// ReviewRequest 描述 /review 命令解析后的规范化审阅请求。
type ReviewRequest struct {
	RawArgs        string
	Target         string
	TargetKind     TargetKind
	Files          []string
	Effort         Effort
	EffortExplicit bool
	PostComment    bool
}

// ParseEffort 严格解析审阅力度字符串，仅接受 low / medium / high（不区分大小写）。
func ParseEffort(raw string) (Effort, bool) {
	switch Effort(strings.ToLower(strings.TrimSpace(raw))) {
	case EffortLow:
		return EffortLow, true
	case EffortMedium:
		return EffortMedium, true
	case EffortHigh:
		return EffortHigh, true
	default:
		return "", false
	}
}

// NormalizeEffort 规范化审阅力度，空值或未知值回退默认 medium。
func NormalizeEffort(raw string) Effort {
	if eff, ok := ParseEffort(raw); ok {
		return eff
	}
	return DefaultEffort
}

// IsValidEffort 报告 raw 是否为合法的审阅力度取值。
func IsValidEffort(raw string) bool {
	_, ok := ParseEffort(raw)
	return ok
}

// ParseCommand 解析 `/review [目标] [--effort low|medium|high] [--comment]` 的参数部分。
// 若未显式指定 `--effort`，则采用经规范化的 defaultEffort（缺省为 medium）。
func ParseCommand(rawArgs string, defaultEffort Effort) (ReviewRequest, error) {
	trimmed := strings.TrimSpace(rawArgs)
	req := ReviewRequest{
		RawArgs:    trimmed,
		TargetKind: TargetLocal,
		Effort:     NormalizeEffort(string(defaultEffort)),
	}
	if trimmed == "" {
		return req, nil
	}

	tokens, err := tokenizeArgs(trimmed)
	if err != nil {
		return ReviewRequest{}, err
	}

	var targetTokens []string
	literalOnly := false
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if literalOnly {
			targetTokens = append(targetTokens, tok)
			continue
		}
		if tok == "--" {
			literalOnly = true
			continue
		}
		if tok == "--effort" {
			if i+1 >= len(tokens) {
				return ReviewRequest{}, fmt.Errorf("%w: missing value after --effort", ErrInvalidEffort)
			}
			i++
			eff, ok := ParseEffort(tokens[i])
			if !ok {
				return ReviewRequest{}, fmt.Errorf("%w: %q", ErrInvalidEffort, tokens[i])
			}
			req.Effort = eff
			req.EffortExplicit = true
			continue
		}
		if strings.HasPrefix(tok, "--effort=") {
			val := strings.TrimPrefix(tok, "--effort=")
			eff, ok := ParseEffort(val)
			if !ok {
				return ReviewRequest{}, fmt.Errorf("%w: %q", ErrInvalidEffort, val)
			}
			req.Effort = eff
			req.EffortExplicit = true
			continue
		}
		if tok == "--comment" {
			req.PostComment = true
			continue
		}
		if strings.HasPrefix(tok, "--comment=") {
			val := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(tok, "--comment=")))
			switch val {
			case "true", "1", "yes":
				req.PostComment = true
			case "false", "0", "no":
				req.PostComment = false
			default:
				return ReviewRequest{}, fmt.Errorf("%w: %q", ErrInvalidFlag, tok)
			}
			continue
		}
		if strings.HasPrefix(tok, "--") {
			return ReviewRequest{}, fmt.Errorf("%w: %q", ErrInvalidFlag, tok)
		}
		targetTokens = append(targetTokens, tok)
	}

	if len(targetTokens) == 0 {
		return req, nil
	}
	req.Target = strings.Join(targetTokens, " ")
	req.TargetKind, req.Files = classifyTarget(targetTokens)
	if req.TargetKind == TargetPR && !req.EffortExplicit {
		req.Effort = EffortHigh
	}
	return req, nil
}

func tokenizeArgs(input string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	hasToken := false

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if inQuote != 0 {
			if ch == '\\' && inQuote == '"' && i+1 < len(input) {
				i++
				cur.WriteByte(input[i])
				continue
			}
			if ch == inQuote {
				inQuote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		switch ch {
		case ' ', '\t', '\r', '\n':
			if hasToken {
				out = append(out, cur.String())
				cur.Reset()
				hasToken = false
			}
		case '"', '\'':
			inQuote = ch
			hasToken = true
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	if inQuote != 0 {
		return nil, ErrUnclosedQuote
	}
	if hasToken {
		out = append(out, cur.String())
	}
	return out, nil
}

func classifyTarget(tokens []string) (TargetKind, []string) {
	if len(tokens) == 0 {
		return TargetLocal, nil
	}
	joined := strings.Join(tokens, " ")
	if len(tokens) == 1 {
		tok := tokens[0]
		if prNumberRe.MatchString(tok) || prURLRe.MatchString(tok) {
			return TargetPR, nil
		}
		if looksLikeGitRef(tok) {
			return TargetRef, nil
		}
		if looksLikeFilePath(tok) {
			return TargetFiles, []string{tok}
		}
		return TargetRef, nil
	}
	if len(tokens) == 2 && strings.EqualFold(tokens[0], "pr") && prNumberRe.MatchString("#"+strings.TrimPrefix(tokens[1], "#")) {
		return TargetPR, nil
	}
	allFiles := true
	for _, tok := range tokens {
		if !looksLikeFilePath(tok) {
			allFiles = false
			break
		}
	}
	if allFiles {
		files := append([]string(nil), tokens...)
		return TargetFiles, files
	}
	if prURLRe.MatchString(joined) {
		return TargetPR, nil
	}
	return TargetCustom, nil
}

func looksLikeGitRef(tok string) bool {
	if strings.Contains(tok, "..") {
		return !strings.HasPrefix(tok, "../") && !strings.HasPrefix(tok, `..\`)
	}
	if tok == "HEAD" || strings.HasPrefix(tok, "HEAD~") || strings.HasPrefix(tok, "HEAD^") {
		return true
	}
	if strings.HasPrefix(tok, "origin/") || strings.HasPrefix(tok, "refs/") {
		return true
	}
	return shaHexRe.MatchString(tok)
}

func looksLikeFilePath(tok string) bool {
	if tok == "" || strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") {
		return false
	}
	if strings.Contains(tok, "..") && !strings.HasPrefix(tok, "../") && !strings.HasPrefix(tok, `..\`) {
		return false
	}
	if strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "../") || strings.HasPrefix(tok, "/") || strings.HasPrefix(tok, `.\`) || strings.HasPrefix(tok, `..\`) {
		return true
	}
	if strings.HasSuffix(tok, "/") || strings.HasSuffix(tok, `\`) {
		return true
	}
	ext := filepath.Ext(tok)
	hasFileExt := len(ext) >= 2 && len(ext) <= 8 && !strings.ContainsAny(ext[1:], `0123456789`)
	if strings.ContainsAny(tok, `/\`) {
		if hasFileExt {
			return true
		}
		lower := strings.ToLower(tok)
		for _, branchPref := range []string{"origin/", "refs/", "feat/", "fix/", "chore/", "refactor/", "docs/", "test/", "ci/", "release/", "hotfix/", "bugfix/"} {
			if strings.HasPrefix(lower, branchPref) {
				return false
			}
		}
		return true
	}
	return hasFileExt
}
