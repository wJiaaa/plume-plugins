// Package quotes 提供每日一句插件的纯标准库语录挑选、自定义语录解析与跨零点日期计算。
package quotes

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// SourceMode 表示每日一句的语录来源模式。
type SourceMode string

const (
	// SourceBuiltin 仅使用插件内置双语精选语录库。
	SourceBuiltin SourceMode = "builtin"
	// SourceCustom 优先使用用户自定义语录列表，列表为空时自动回退内置语录。
	SourceCustom SourceMode = "custom"
	// SourceMixed 将用户自定义语录与内置精选语录合并轮换。
	SourceMixed SourceMode = "mixed"

	// MaxQuoteRunes 限制单条语录的最大字符数，确保满足 uischema.Document.Title (<= 128 runes) 约束。
	MaxQuoteRunes = 120
	// MaxCustomInputRunes 限制自定义语录多行输入框的最大字符数（与 uischema.MaxTextRunes 对齐）。
	MaxCustomInputRunes = 2048
	// MaxCustomQuotes 限制自定义语录条数上限。
	MaxCustomQuotes = 100
)

var (
	// ErrCustomInputTooLong 表示自定义语录原始文本超过最大字符上限。
	ErrCustomInputTooLong = errors.New("custom quotes input exceeds maximum length")
	// ErrCustomQuotesTooMany 表示自定义语录条数超过上限。
	ErrCustomQuotesTooMany = errors.New("custom quotes count exceeds maximum")
)

// Settings 描述每日一句的持久化偏好配置。
type Settings struct {
	Enabled      bool       `json:"enabled"`
	Source       SourceMode `json:"source"`
	CustomQuotes []string   `json:"customQuotes,omitempty"`
}

// DefaultSettings 返回开箱即用的默认配置。
func DefaultSettings() Settings {
	return Settings{
		Enabled: true,
		Source:  SourceBuiltin,
	}
}

// NormalizeSource 将未知或空来源归一化为合法 SourceMode。
func NormalizeSource(raw string) SourceMode {
	switch SourceMode(strings.ToLower(strings.TrimSpace(raw))) {
	case SourceCustom:
		return SourceCustom
	case SourceMixed:
		return SourceMixed
	default:
		return SourceBuiltin
	}
}

// Selection 描述一次语录挑选的结果与元数据。
type Selection struct {
	Text          string
	Index         int
	Total         int
	UsingFallback bool
}

// IsChineseLocale 报告给定 BCP-47 语言标签是否为中文语境。
func IsChineseLocale(locale string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "zh")
}

// BuiltinPool 返回目标语言对应的内置精选语录副本。
func BuiltinPool(locale string) []string {
	src := enBuiltinQuotes
	if IsChineseLocale(locale) {
		src = zhBuiltinQuotes
	}
	out := make([]string, len(src))
	copy(out, src)
	return out
}

// EffectivePool 按配置来源与界面语言构造当前生效语录池，并标注是否触发了自定义空列表回退。
func EffectivePool(locale string, s Settings) (pool []string, usingFallback bool) {
	custom := sanitizeList(s.CustomQuotes)
	builtin := BuiltinPool(locale)
	switch NormalizeSource(string(s.Source)) {
	case SourceCustom:
		if len(custom) > 0 {
			return custom, false
		}
		return builtin, true
	case SourceMixed:
		if len(custom) == 0 {
			return builtin, false
		}
		merged := make([]string, 0, len(custom)+len(builtin))
		merged = append(merged, custom...)
		merged = append(merged, builtin...)
		return merged, false
	default:
		return builtin, false
	}
}

// Pick 按界面语言、配置、本机日期与手动偏移量确定性地挑选一条语录。
func Pick(locale string, s Settings, now time.Time, offset int) Selection {
	pool, fallback := EffectivePool(locale, s)
	if len(pool) == 0 {
		return Selection{UsingFallback: fallback}
	}
	dayIndex := now.Year()*366 + now.YearDay()
	if dayIndex < 0 {
		dayIndex = -dayIndex
	}
	idx := (dayIndex + offset) % len(pool)
	if idx < 0 {
		idx += len(pool)
	}
	return Selection{
		Text:          SanitizeQuote(pool[idx]),
		Index:         idx,
		Total:         len(pool),
		UsingFallback: fallback,
	}
}

// LocalDayKey 返回用于跨零点判定的本机日期键（YYYY-MM-DD）。
func LocalDayKey(now time.Time) string {
	return now.Local().Format("2006-01-02")
}

// DurationUntilNextMidnight 返回距离本机下一个零点后 1 秒的等待时长，确保跨日定时器稳妥触发。
func DurationUntilNextMidnight(now time.Time) time.Duration {
	loc := now.Local()
	next := time.Date(loc.Year(), loc.Month(), loc.Day()+1, 0, 0, 1, 0, loc.Location())
	d := next.Sub(loc)
	if d < time.Second {
		return time.Second
	}
	return d
}

// ParseCustomQuotes 解析多行自定义语录文本：按行切分、去空行与控制字符、逐条截断并校验长度与条数上限。
func ParseCustomQuotes(raw string) ([]string, error) {
	if utf8.RuneCountInString(raw) > MaxCustomInputRunes {
		return nil, ErrCustomInputTooLong
	}
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		clean := SanitizeQuote(line)
		if clean == "" {
			continue
		}
		out = append(out, clean)
		if len(out) > MaxCustomQuotes {
			return nil, ErrCustomQuotesTooMany
		}
	}
	return out, nil
}

// FormatCustomQuotes 将自定义语录列表格式化为多行输入框文本。
func FormatCustomQuotes(list []string) string {
	cleaned := sanitizeList(list)
	if len(cleaned) == 0 {
		return ""
	}
	return strings.Join(cleaned, "\n")
}

// SanitizeQuote 将任意单条语录归一化为单行、无控制字符且不超过 MaxQuoteRunes 的安全展示文本。
func SanitizeQuote(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	prevSpace := false
	for _, r := range raw {
		if r == '\r' || r == '\n' || r == '\t' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if r == utf8.RuneError || unicode.IsControl(r) {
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
	s := strings.TrimSpace(b.String())
	runes := []rune(s)
	if len(runes) > MaxQuoteRunes {
		s = strings.TrimSpace(string(runes[:MaxQuoteRunes])) + "…"
	}
	return s
}

func sanitizeList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if clean := SanitizeQuote(item); clean != "" {
			out = append(out, clean)
		}
		if len(out) >= MaxCustomQuotes {
			break
		}
	}
	return out
}
