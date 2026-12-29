// team.go 生成成员每轮输入开头的「团队上下文」：这一轮用户要做的事、这次在哪个项目里干活、群里的工作项目、
// 拿不准时的候选项目、每位拍档最近的交接记录与已经定下的事；并从回复里收走交接记录，不让它出现在群消息里。
package bots

import (
	"fmt"
	"slices"
	"strings"
)

const (
	handoffOpen  = "<handoff>"
	handoffClose = "</handoff>"

	teamWindow       = 200  // 往回翻多少条群消息找交接记录
	maxTeamRunes     = 3000 // 团队上下文总字数上限
	maxHandoffRunes  = 600  // 单条交接记录保存的字数上限
	maxGoalRunes     = 400
	maxTeamDecisions = 8
)

// teamNote 是某个成员最近一次交的交接记录，project 是那次在哪个项目里干活（空表示它自己的目录），
// changed 是宿主记下的那一轮改动的文件。
type teamNote struct {
	author  string
	project string
	text    string
	changed []string
}

// teamView 是从群消息里找出的团队上下文材料。
type teamView struct {
	goal      string
	notes     []teamNote // 每位成员各自最新的一条，新的在前
	decisions []string   // 交接记录里定下的事，新的在前、去重
}

// splitHandoff 从回复里拆出最后一段交接记录，返回去掉它后的正文与记录内容；没有记录时原样返回正文。
// 回复里只有交接记录时，把记录内容当正文，免得群里出现一条空消息。
func splitHandoff(text string) (string, string) {
	i := strings.LastIndex(text, handoffOpen)
	if i < 0 {
		return text, ""
	}
	body, rest := text[i+len(handoffOpen):], ""
	if j := strings.Index(body, handoffClose); j >= 0 {
		body, rest = body[:j], body[j+len(handoffClose):]
	}
	body = strings.TrimSpace(body)
	clean := strings.TrimSpace(text[:i])
	if tail := strings.TrimSpace(rest); tail != "" {
		clean = strings.TrimSpace(clean + "\n\n" + tail)
	}
	if clean == "" {
		clean = body
	}
	return clean, clipRunes(body, maxHandoffRunes)
}

// handoffDecisions 取出交接记录里「决定」那一行的内容；写了「无」或 none 的不算。
func handoffDecisions(note string) []string {
	var out []string
	for line := range strings.SplitSeq(note, "\n") {
		key, val, ok := cutHandoffField(line)
		if !ok || (key != handoffKeyDecidedZH && !strings.EqualFold(key, "decided")) {
			continue
		}
		if val != "" && val != handoffValNoneZH && !strings.EqualFold(val, "none") {
			out = append(out, val)
		}
	}
	return out
}

// handoffWithChanged 把交接记录里自报的「改了」换成宿主记下的改动文件，记录里没有这一行就补上；
// 宿主没记到改动时照旧用自报的。换完按单条交接记录的字数上限截断，文件多也不挤掉其他成员的进展。
func handoffWithChanged(note string, changed []string, en bool) string {
	if len(changed) == 0 {
		return note
	}
	line := pick(en, handoffChangedPrefEN, handoffChangedPrefZH) + strings.Join(changed, pick(en, sepListEN, sepListZH))
	lines := strings.Split(note, "\n")
	i := slices.IndexFunc(lines, func(l string) bool {
		key, _, ok := cutHandoffField(l)
		return ok && (key == handoffKeyChangedZH || strings.EqualFold(key, "changed"))
	})
	if i >= 0 {
		lines[i] = line
	} else {
		lines = append(lines, line)
	}
	return clipRunes(strings.TrimSpace(strings.Join(lines, "\n")), maxHandoffRunes)
}

// cutHandoffField 把「键：值」或 "Key: value" 拆开，兼容全角与半角冒号。
func cutHandoffField(line string) (string, string, bool) {
	line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*•·"))
	for _, sep := range []string{colonFullZH, colonAscii} {
		if k, v, ok := strings.Cut(line, sep); ok {
			return strings.TrimSpace(k), strings.TrimSpace(v), true
		}
	}
	return "", "", false
}

// loadTeam 从最近的群消息里找出这一轮用户要做的事、每位成员各自最新的交接记录与定下的事。
func (p *botsPlugin) loadTeam(g Group, round int64) (teamView, error) {
	msgs, err := p.readLog(g.ID, 0, teamWindow)
	if err != nil {
		return teamView{}, err
	}
	var tv teamView
	seen := map[string]bool{}
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Seq == round && m.Author == AuthorUser {
			tv.goal = clipRunes(m.Text, maxGoalRunes)
		}
		// 没交交接记录但宿主记到了改动的回复也算进展，免得拍档忘了写记录时别人不知道它动了哪些文件。
		if m.Handoff == "" && len(m.Changed) == 0 {
			continue
		}
		for _, d := range handoffDecisions(m.Handoff) {
			if len(tv.decisions) < maxTeamDecisions && !slices.Contains(tv.decisions, d) {
				tv.decisions = append(tv.decisions, d)
			}
		}
		if !seen[m.Author] {
			seen[m.Author] = true
			tv.notes = append(tv.notes, teamNote{author: m.Author, project: m.Project, text: m.Handoff, changed: m.Changed})
		}
	}
	return tv, nil
}

// writeTeam 写团队上下文；总字数超过上限时，较旧的交接记录与决定不再写入。没有可说的内容时什么也不写。
func (in turnInput) writeTeam(sb *strings.Builder) {
	tv, en, g := in.team, in.english(), in.group
	if tv.goal == "" && in.place.dir == "" && len(g.Projects) == 0 && len(tv.notes) == 0 && len(tv.decisions) == 0 {
		return
	}
	var tb strings.Builder
	budget := func(s string) bool {
		if len([]rune(tb.String()))+len([]rune(s)) > maxTeamRunes {
			return false
		}
		tb.WriteString(s)
		return true
	}
	tb.WriteString(pick(en, teamContextHeaderEN, teamContextHeaderZH))
	if tv.goal != "" {
		budget(pick(en, teamGoalPrefEN, teamGoalPrefZH) + oneLine(tv.goal) + "\n")
	}
	if pr, _ := g.project(in.place.dir); in.place.dir != "" && in.worktree != "" {
		budget(fmt.Sprintf(pick(en, teamWorktreeFmtEN, teamWorktreeFmtZH), pr.Name, pr.Dir, in.worktree))
	} else if in.place.dir != "" {
		budget(fmt.Sprintf(pick(en, teamProjectDirFmtEN, teamProjectDirFmtZH), pr.Name, pr.Dir))
	} else if len(g.Projects) > 0 {
		budget(pick(en, teamOwnDirLineEN, teamOwnDirLineZH))
	}
	if len(g.Projects) > 0 {
		budget(pick(en, teamProjectsPrefEN, teamProjectsPrefZH) + in.projectList(g.Projects) + "\n")
	}
	if len(in.place.candidates) > 0 {
		budget(pick(en, teamCandPrefEN, teamCandPrefZH) + in.projectList(in.place.candidates) + pick(en, teamCandSuffixEN, teamCandSuffixZH))
	}
	if len(tv.notes) > 0 && budget(pick(en, teamProgressHeaderEN, teamProgressHeaderZH)) {
		for _, n := range tv.notes {
			if !budget(fmt.Sprintf("  【%s】%s%s\n", in.noteAuthor(n.author), in.noteWhere(n.project), oneLine(handoffWithChanged(n.text, n.changed, en)))) {
				break
			}
		}
	}
	if len(tv.decisions) > 0 && budget(pick(en, teamDecisionsHeaderEN, teamDecisionsHeaderZH)) {
		for _, d := range tv.decisions {
			if !budget("  · " + oneLine(d) + "\n") {
				break
			}
		}
	}
	sb.WriteString(tb.String())
}

// mergeAsk 是群主合回任务的说明：把 trigger 这条回复所在工作树的分支合回项目；不是合回任务时为空。
func (in turnInput) mergeAsk() string {
	branch := in.trigger.Worktree
	if !in.merge || branch == "" {
		return ""
	}
	en := in.english()
	pr, _ := in.group.project(in.trigger.Project)
	return fmt.Sprintf(pick(en, mergeAskFmtEN, mergeAskFmtZH), in.noteAuthor(in.trigger.Author), pr.Name, branch, pr.Dir)
}

// projectList 把项目写成「名字（目录）」并用顿号或逗号连起来。
func (in turnInput) projectList(list []GroupProject) string {
	en := in.english()
	parts := make([]string, 0, len(list))
	for _, pr := range list {
		parts = append(parts, fmt.Sprintf(pick(en, projectItemFmtEN, projectItemFmtZH), pr.Name, pr.Dir))
	}
	return strings.Join(parts, pick(en, sepListEN, sepListZH))
}

func (in turnInput) noteAuthor(author string) string {
	if author == in.self.ID {
		return pick(in.english(), noteAuthorSelfEN, noteAuthorSelfZH)
	}
	return in.authorName(author)
}

// noteWhere 写交接记录是在哪干的活：项目写名字，拍档自己的目录另说。
func (in turnInput) noteWhere(dir string) string {
	if dir == "" {
		return pick(in.english(), noteWhereOwnEN, noteWhereOwnZH)
	}
	pr, _ := in.group.project(dir)
	return fmt.Sprintf(pick(in.english(), noteWhereProjFmtEN, noteWhereProjFmtZH), pr.Name)
}

// handoffAsk 是每轮结尾要成员附上交接记录的说明。
func handoffAsk(en bool) string {
	return pick(en, handoffAskEN, handoffAskZH)
}

// prepareExtras 填好团队上下文与这次干活的位置；拍档身份、记忆与技能统一由 model.context 注入，不再拼入群消息正文。
func (p *botsPlugin) prepareExtras(g Group, seat MemberSession, job *ReplyJob, in *turnInput) error {
	tv, err := p.loadTeam(g, job.Round)
	if err != nil {
		return err
	}
	in.team, in.place = tv, jobPlace{dir: job.Project, candidates: job.candidates}
	in.worktree, in.merge = seat.Worktree, job.Merge
	return nil
}

// pick 按界面语言挑一句。
func pick(en bool, english, chinese string) string {
	if en {
		return english
	}
	return chinese
}

// oneLine 把多行内容压成一行，换行改成分号，方便在列表里阅读。
func oneLine(text string) string {
	parts := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' })
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sepLineZH)
}
