// route.go 在没人被 @ 时请群主判断该谁回答、各在哪个工作项目里干：用群主自己的模型做一次简短补全，结果记进这一轮的
// 回复进度和安排日志；至少交给一个人，没选出人、出错或超时都由群主自己回答。核心入口为 judge。
package bots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// RouteJudging 表示群主还在判断。
	RouteJudging = "judging"
	// RouteDone 表示群主选好了人，Picked 与 Reason 是它的判断。
	RouteDone = "done"
	// RouteFailed 表示没判断出来（Error 为空是没选出人，否则是出错原因），改由群主自己回答。
	RouteFailed = "failed"
	// RouteStopped 表示用户在判断途中停止了，谁也没派。
	RouteStopped = "stopped"
	// RouteTimedOut 写在 RouteInfo.Error 里，表示判断超时；其他错误写原文。
	RouteTimedOut = "timeout"
	// RouteInterrupted 写在 RouteInfo.Error 里，表示判断到一半 Plume 退出了（见 reconcile）。
	RouteInterrupted = "interrupted"

	// routeTimeout 是一次判断的上限；超时按没判断出来处理，由群主自己回答。
	routeTimeout     = 45 * time.Second
	routeHistory     = 8
	routeMaxTokens   = 300
	routeReasonRunes = 60
	routeAboutRunes  = 120
	routeSkills      = 5
	routeLineRunes   = 300
	routeTextRunes   = 1500
)

// RouteInfo 是一轮里群主的判断：谁来判断、进行到哪一步、交给了谁、为什么，出错时写原因。
type RouteInfo struct {
	Owner  string   `json:"owner"`
	State  string   `json:"state"`
	Picked []string `json:"picked,omitempty"`
	Reason string   `json:"reason,omitempty"`
	Error  string   `json:"error,omitempty"`
}

// startRouteLocked 把这一轮标成群主判断中并记进安排，返回带超时的判断上下文；调用方须持有 p.mu。
func (p *botsPlugin) startRouteLocked(rt *groupRuntime, round *roundState, owner string) context.Context {
	life := p.life
	if life == nil {
		life = context.Background()
	}
	ctx, cancel := context.WithTimeout(life, routeTimeout)
	round.route = &RouteInfo{Owner: owner, State: RouteJudging}
	round.cancelRoute = cancel
	rt.noteLocked(round.seq, round.route, nil)
	return ctx
}

// judge 请群主判断这一轮交给谁，再把选中的成员排进去：群主给人指定了项目就在那个项目里干，否则按这一轮认出的项目落位。
func (p *botsPlugin) judge(ctx context.Context, host *pluginsdk.Host, rt *groupRuntime, round *roundState, g Group, bots []Bot, trigger GroupMessage) {
	picked, dirs, reason, err := p.askOwner(ctx, host, g, bots, g.owner(), trigger)
	if cur, _, gerr := p.readGroup(context.WithoutCancel(ctx), host, g.ID); gerr == nil {
		g = cur
	}
	picked = slices.DeleteFunc(picked, func(id string) bool {
		_, ok := g.member(id)
		return !ok
	})
	p.mu.Lock()
	life := p.life
	p.mu.Unlock()
	gone := exiting(life, err)
	p.mu.Lock()
	round.cancelRoute()
	route := round.route
	if route.State != RouteJudging || p.runtimes[g.ID] != rt || (rt.editEpoch != round.editEpoch && round.seq < rt.editEpoch) || gone || (life != nil && life.Err() != nil) {
		p.mu.Unlock()
		return
	}
	switch {
	case err != nil:
		route.State, route.Error = RouteFailed, routeError(err)
	case len(picked) == 0:
		route.State = RouteFailed
	default:
		route.State, route.Reason = RouteDone, reason
	}
	if route.State == RouteFailed {
		picked = nil
		if owner := g.owner(); owner != "" {
			picked = []string{owner}
		}
	}
	route.Picked = picked
	rt.noteLocked(round.seq, route, nil)
	for _, id := range picked {
		at := g.place(id, round.target)
		if dir, ok := dirs[id]; ok {
			at = jobPlace{dir: dir}
		}
		rt.enqueueLocked(round, g, id, trigger.Seq, AuthorUser, at)
	}
	p.mu.Unlock()
	p.pump(g.ID)
	p.notify(context.WithoutCancel(ctx), host, "", EventGroupActivity, g.ID)
}

// askOwner 把成员、工作项目、最近的群消息和这条新消息交给群主的模型，取回它选的成员、给各人指定的项目与理由。
func (p *botsPlugin) askOwner(ctx context.Context, host *pluginsdk.Host, g Group, bots []Bot, owner string, trigger GroupMessage) ([]string, map[string]string, string, error) {
	msgs, err := p.readLogBefore(g.ID, trigger.Seq, routeHistory)
	if err != nil {
		return nil, nil, "", err
	}
	var history []GroupMessage
	for _, m := range msgs {
		if m.Seq < trigger.Seq && m.Status != StatusFailed && !m.userOnly() {
			history = append(history, m)
		}
	}
	skills := map[string][]string{}
	root := p.workRoot(host)
	for _, m := range g.Members {
		skills[m.BotID] = p.enabledSkills(root, m.BotID)
	}
	req := routeRequest(routeInput{
		locale: host.Locale(), group: g, bots: bots, skills: skills, owner: owner, history: history, trigger: trigger,
	})
	var res pluginsdk.ModelCompleteResult
	err = pluginsdk.RetryQuota(ctx, func() error {
		var callErr error
		res, callErr = host.Model().Complete(ctx, req)
		return callErr
	})
	if err != nil {
		return nil, nil, "", err
	}
	picked, dirs, reason := parseRoute(res.Text, g, bots)
	return picked, dirs, reason, nil
}

// routeError 把判断失败的原因写短：超时写 RouteTimedOut 交给界面翻译，其余保留原文。
func routeError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return RouteTimedOut
	}
	return clipDetail(err.Error())
}

// enabledSkills 在 opMu 保护下列出成员开着的技能名，最多 routeSkills 个；读不到就当没有。
func (p *botsPlugin) enabledSkills(root, botID string) []string {
	p.opMu.Lock()
	res, err := listSkills(root, botID)
	p.opMu.Unlock()
	if err != nil {
		return nil
	}
	var out []string
	for _, sk := range res.Skills {
		if sk.Enabled && len(out) < routeSkills {
			out = append(out, sk.Name)
		}
	}
	return out
}

// routeInput 是写给群主的判断请求要用到的材料：skills 按 botId 列出各成员开着的技能。
type routeInput struct {
	locale  string
	group   Group
	bots    []Bot
	skills  map[string][]string
	owner   string
	history []GroupMessage
	trigger GroupMessage
}

// routeRequest 写给群主的判断请求：带编号的成员与简介，最近几条群消息，以及这条新消息。
func routeRequest(ri routeInput) pluginsdk.ModelCompleteRequest {
	g, bots, owner, history, trigger := ri.group, ri.bots, ri.owner, ri.history, ri.trigger
	in := turnInput{locale: ri.locale, group: g, bots: bots}
	en := in.english()
	say := func(enText, zhText string) string {
		if en {
			return enText
		}
		return zhText
	}
	var sb strings.Builder
	sb.WriteString(say(routeMembersHeaderEN, routeMembersHeaderZH))
	for i, m := range g.Members {
		j := indexOfBot(bots, m.BotID)
		if j < 0 {
			continue
		}
		fmt.Fprintf(&sb, "%d. %s", i+1, bots[j].Name)
		if m.BotID == owner {
			sb.WriteString(say(routeOwnerTagEN, routeOwnerTagZH))
		}
		if about := botAbout(bots[j], ri.skills[m.BotID], en); about != "" {
			sb.WriteString(say(": ", colonFullZH) + about)
		}
		sb.WriteString("\n")
	}
	if len(g.Projects) > 0 {
		sb.WriteString(say(routeProjectsHeaderEN, routeProjectsHeaderZH))
		for i, pr := range g.Projects {
			fmt.Fprintf(&sb, say(routeProjectLineFmtEN, routeProjectLineFmtZH), i+1, pr.Name, pr.Dir)
		}
	}
	if len(history) > 0 {
		sb.WriteString(say(routeRecentHeaderEN, routeRecentHeaderZH))
		for _, m := range history {
			sb.WriteString(in.authorName(m.Author) + say(": ", colonFullZH) + clipRunes(singleLine(in.textOf(m)), routeLineRunes) + "\n")
		}
	}
	sb.WriteString(say(routeNewMsgHeaderEN, routeNewMsgHeaderZH))
	sb.WriteString(clipRunes(strings.TrimSpace(trigger.Text), routeTextRunes))
	// 只发了附件时正文是空的，群主得知道带了哪些文件才能判断交给谁。
	if len(trigger.Attachments) > 0 {
		names := make([]string, 0, len(trigger.Attachments))
		for _, p := range trigger.Attachments {
			names = append(names, filepath.Base(p))
		}
		sb.WriteString(say(routeAttachLabelEN, routeAttachLabelZH) + strings.Join(names, say(sepListEN, sepListZH)))
	}
	ownerName, model := owner, ""
	if i := indexOfBot(bots, owner); i >= 0 {
		ownerName, model = bots[i].Name, bots[i].Model
	}
	system := fmt.Sprintf(say(routeSystemEN, routeSystemZH), g.Name, ownerName)
	if len(g.Projects) > 0 {
		system += say(routeProjectsEN, routeProjectsZH)
	}
	return pluginsdk.ModelCompleteRequest{
		Model:     model,
		System:    system,
		Messages:  []pluginsdk.ModelMessage{{Role: "user", Content: sb.String()}},
		MaxTokens: routeMaxTokens,
	}
}

// botAbout 是判断时给群主看的成员简介：有描述用描述，没有就把指令开头压成一行，再带上它开着的技能。
func botAbout(b Bot, skills []string, en bool) string {
	about := singleLine(b.Description)
	if about == "" {
		about = instructionsGist(b.Instructions)
	}
	about = clipRunes(about, routeAboutRunes)
	if len(skills) == 0 {
		return about
	}
	switch {
	case en && about == "":
		return routeSkillsOnlyEN + strings.Join(skills, sepListEN)
	case en:
		return fmt.Sprintf(routeSkillsWrapFmtEN, about, strings.Join(skills, sepListEN))
	case about == "":
		return routeSkillsOnlyZH + strings.Join(skills, sepListZH)
	}
	return fmt.Sprintf(routeSkillsWrapFmtZH, about, strings.Join(skills, sepListZH))
}

// instructionsGist 把指令开头压成一行：跳过空行，去掉行首的标题、列表、引用记号，攒够简介的长度为止。
func instructionsGist(text string) string {
	var parts []string
	n := 0
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>*-+"))
		if line == "" {
			continue
		}
		parts = append(parts, line)
		if n += utf8.RuneCountInString(line); n >= routeAboutRunes {
			break
		}
	}
	return singleLine(strings.Join(parts, " "))
}

// parseRoute 从判断结果里取出成员与给各人指定的项目目录：只读第一个 JSON 对象，前后多写的字不管。
func parseRoute(text string, g Group, bots []Bot) ([]string, map[string]string, string) {
	dirs := map[string]string{}
	i := strings.Index(text, "{")
	if i < 0 {
		return nil, dirs, ""
	}
	var out struct {
		Pick   []json.RawMessage `json:"pick"`
		Reason string            `json:"reason"`
	}
	if json.NewDecoder(strings.NewReader(text[i:])).Decode(&out) != nil {
		return nil, dirs, ""
	}
	var ids []string
	for _, raw := range out.Pick {
		var item struct {
			Member  json.RawMessage `json:"member"`
			Project json.RawMessage `json:"project"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Member != nil {
			raw = item.Member
		}
		id := pickedItem(raw, len(g.Members), func(n int) string { return g.Members[n].BotID }, func(label string) string {
			return memberNamed(g, bots, label)
		})
		if id == "" || slices.Contains(ids, id) {
			continue
		}
		ids = append(ids, id)
		if dir := pickedItem(item.Project, len(g.Projects), func(n int) string { return g.Projects[n].Dir }, g.projectNamed); dir != "" {
			dirs[id] = dir
		}
	}
	return ids, dirs, clipRunes(singleLine(out.Reason), routeReasonRunes)
}

// pickedItem 把判断结果里的一项换成列表里的一个：数字或数字字符串按从 1 起的编号取 nth，其余交给 named 按名字找。
func pickedItem(raw json.RawMessage, count int, nth func(int) string, named func(string) string) string {
	if raw == nil {
		return ""
	}
	var label string
	if json.Unmarshal(raw, &label) != nil {
		var n json.Number
		if json.Unmarshal(raw, &n) != nil {
			return ""
		}
		label = n.String()
	}
	label = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(label), "@＠"))
	if n, err := strconv.Atoi(label); err == nil {
		if n >= 1 && n <= count {
			return nth(n - 1)
		}
		return ""
	}
	return named(label)
}

func memberNamed(g Group, bots []Bot, label string) string {
	for _, m := range g.Members {
		if i := indexOfBot(bots, m.BotID); i >= 0 && strings.EqualFold(bots[i].Name, label) {
			return m.BotID
		}
	}
	return ""
}

// projectNamed 按名字或目录找群里的项目，返回目录；对不上返回空串。
func (g Group) projectNamed(label string) string {
	for _, pr := range g.Projects {
		if strings.EqualFold(pr.Name, label) || pr.Dir == filepath.Clean(label) {
			return pr.Dir
		}
	}
	return ""
}
