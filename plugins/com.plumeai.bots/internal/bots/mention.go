// mention.go 解析消息里的 @：按最长名字匹配成员，代码、引用和引号里的 @ 不算；@ 到谁就由谁回复，没 @ 时交给群主判断（见 route.go）。
// 输入框上方「谁会回复」的预览（bots.group.route）也在这里。
package bots

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// everyoneNames 是「所有人」的几种写法，不分语言都认。
var everyoneNames = []string{everyoneNameZH, "everyone", "all"}

// mentionTarget 是一个可被 @ 的名字；ID 为 ReplyEveryone 表示所有人。
type mentionTarget struct {
	ID   string
	Name string
}

// mentionTargets 列出群里能被 @ 的名字：成员名，加上「所有人」的各种写法。
func mentionTargets(g Group, bots []Bot) []mentionTarget {
	out := make([]mentionTarget, 0, len(g.Members)+len(everyoneNames))
	for _, m := range g.Members {
		if i := indexOfBot(bots, m.BotID); i >= 0 && bots[i].Name != "" {
			out = append(out, mentionTarget{ID: m.BotID, Name: bots[i].Name})
		}
	}
	for _, n := range everyoneNames {
		out = append(out, mentionTarget{ID: ReplyEveryone, Name: n})
	}
	return out
}

// findMentions 按出现顺序返回被 @ 的成员（去重），以及是否 @ 了所有人。
func findMentions(text string, targets []mentionTarget) (ids []string, everyone bool) {
	runes := maskQuoted(text)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' && runes[i] != '＠' {
			continue
		}
		if i > 0 && isASCIIWord(runes[i-1]) {
			continue // 邮箱一类的 a@b 不算提及；中文紧挨着写的「请@小明」照常算
		}
		t, n := longestTarget(runes[i+1:], targets)
		if n == 0 {
			continue
		}
		i += n
		if t.ID == ReplyEveryone {
			everyone = true
		} else if !slices.Contains(ids, t.ID) {
			ids = append(ids, t.ID)
		}
	}
	return ids, everyone
}

// longestTarget 在 rest 开头找最长的名字；ASCII 名字后面紧跟字母数字时不算（@Bob 不匹配 Bobby）。
func longestTarget(rest []rune, targets []mentionTarget) (mentionTarget, int) {
	var best mentionTarget
	bestLen := 0
	for _, t := range targets {
		name := []rune(t.Name)
		if len(name) <= bestLen || len(name) > len(rest) || !equalFoldRunes(rest[:len(name)], name) {
			continue
		}
		if last := name[len(name)-1]; isASCIIWord(last) && len(rest) > len(name) && isASCIIWord(rest[len(name)]) {
			continue
		}
		best, bestLen = t, len(name)
	}
	return best, bestLen
}

func equalFoldRunes(a, b []rune) bool {
	for i := range a {
		if unicode.ToLower(a[i]) != unicode.ToLower(b[i]) {
			return false
		}
	}
	return true
}

func isASCIIWord(r rune) bool {
	return r == '_' || r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// maskQuoted 把围栏代码块、行内代码、引用行与成对引号里的字符换成空格，位置不变。
func maskQuoted(text string) []rune {
	lines := strings.SplitAfter(text, "\n")
	out := make([]rune, 0, len(text))
	fence := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		marker := fenceMarker(trimmed)
		switch {
		case fence != "":
			if marker != "" && strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			out = append(out, blank(line)...)
		case marker != "":
			fence = marker
			out = append(out, blank(line)...)
		case strings.HasPrefix(trimmed, ">"):
			out = append(out, blank(line)...)
		default:
			out = append(out, maskInline([]rune(line))...)
		}
	}
	return out
}

func fenceMarker(trimmed string) string {
	for _, m := range []string{"```", "~~~"} {
		if strings.HasPrefix(trimmed, m) {
			return m
		}
	}
	return ""
}

func blank(line string) []rune {
	rs := []rune(line)
	for i, r := range rs {
		if r != '\n' {
			rs[i] = ' '
		}
	}
	return rs
}

// quotePairs 是行内要整段屏蔽的成对符号；没有配对的开符号原样保留。
var quotePairs = map[rune]rune{'`': '`', '“': '”', '「': '」', '『': '』', '"': '"'}

func maskInline(rs []rune) []rune {
	for i := 0; i < len(rs); i++ {
		closeRune, ok := quotePairs[rs[i]]
		if !ok {
			continue
		}
		j := i + 1
		for j < len(rs) && rs[j] != closeRune && rs[j] != '\n' {
			j++
		}
		if j >= len(rs) || rs[j] != closeRune {
			continue
		}
		for k := i; k <= j; k++ {
			rs[k] = ' '
		}
		i = j
	}
	return rs
}

// userRecipients 决定用户这条消息由谁回复：@ 了所有人就全体，@ 了谁就是谁；都没有时为空，交给群主判断。
// 群里只剩一个成员时（其余拍档被删了）不用判断，直接由它回复。
func userRecipients(g Group, bots []Bot, text string) []string {
	ids, everyone := findMentions(text, mentionTargets(g, bots))
	if !everyone && (len(ids) > 0 || len(g.Members) != 1) {
		return ids
	}
	all := make([]string, 0, len(g.Members))
	for _, m := range g.Members {
		all = append(all, m.BotID)
	}
	return all
}

// relayTargets 返回成员回复里 @ 到的其他成员；@所有人不叫醒任何人，也不能 @ 自己。
func relayTargets(g Group, bots []Bot, author, text string) []string {
	ids, _ := findMentions(text, mentionTargets(g, bots))
	return slices.DeleteFunc(ids, func(id string) bool { return id == author })
}

type routeArgs struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// rpcGroupRoute 预览一条草稿发出去后谁会回复，供输入框上方的提示行使用；谁都没 @ 时为空（发出后由群主判断），
// 群里只剩一个成员时就是它。
func (p *botsPlugin) rpcGroupRoute(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string][]string, error) {
	var in routeArgs
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	g, bots, err := p.readGroup(ctx, host, strings.TrimSpace(in.ID))
	if err != nil {
		return nil, err
	}
	ids := userRecipients(g, bots, in.Text)
	if len(ids) == 0 {
		ids = []string{}
	}
	return map[string][]string{"recipients": ids}, nil
}
