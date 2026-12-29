// recognize.go 从用户消息里认出这次要在哪个项目里干活，来源有三种：消息里存在的绝对路径、拖进来的文件夹（附件里的目录）、
// 群项目与 Plume 已知项目的名字或目录名（整词、不分大小写）。认出的路径落在已知项目里时归到那个项目，否则取它所在的
// git 仓库根目录。只认出一个且不在群里时：给了路径或文件夹就自动加进工作项目；只提到名字就先问用户，
// 这条消息挂起，等 bots.group.project.confirm 答复后再派。
package bots

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	maxKnownProjects = 500
	maxPathRunes     = 400
	minNameRunes     = 2
	rootSearchDepth  = 8
)

// knownProject 是视图随消息传来的 Plume 项目，只用来认项目，不存。
type knownProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

// recognizeProjects 返回消息里认出的项目，按目录去重、保持出现顺序；目录已不存在的不算。explicit 是排在前面、
// 由路径或拖进来的文件夹认出的个数，其余只靠名字认出。
func recognizeProjects(text string, atts []string, group []GroupProject, known []knownProject) (hits []GroupProject, explicit int) {
	pool := slices.Clone(group)
	for _, k := range known[:min(len(known), maxKnownProjects)] {
		dir := strings.TrimSpace(k.Path)
		if !filepath.IsAbs(dir) {
			continue
		}
		dir = filepath.Clean(dir)
		if !slices.ContainsFunc(pool, func(x GroupProject) bool { return x.Dir == dir }) {
			pool = append(pool, namedProject(dir, k.ID, k.Name))
		}
	}
	add := func(pr GroupProject) {
		if slices.ContainsFunc(hits, func(x GroupProject) bool { return x.Dir == pr.Dir }) {
			return
		}
		if info, err := os.Stat(pr.Dir); err == nil && info.IsDir() {
			hits = append(hits, pr)
		}
	}
	rs := maskURLs([]rune(text))
	for _, span := range pathSpans(rs) {
		if dir, ok := resolvePath(string(rs[span[0]:span[1]])); ok {
			add(owningProject(pool, dir))
		}
		for i := span[0]; i < span[1]; i++ {
			rs[i] = ' ' // 路径里的片段不再按名字认
		}
	}
	for _, a := range atts {
		if info, err := os.Stat(a); err == nil && info.IsDir() {
			add(owningProject(pool, filepath.Clean(a)))
		}
	}
	explicit = len(hits)
	lower := lowerRunes(string(rs))
	for _, pr := range pool {
		if nameHit(lower, pr.Name) || nameHit(lower, filepath.Base(pr.Dir)) {
			add(pr)
		}
	}
	return hits, explicit
}

// maskURLs 把消息里的网址换成空格，网址里的路径和名字都不算项目。
func maskURLs(rs []rune) []rune {
	for i := 0; i+2 < len(rs); i++ {
		if rs[i] != ':' || rs[i+1] != '/' || rs[i+2] != '/' {
			continue
		}
		start, end := i, i
		for start > 0 && !pathStop(rs[start-1]) {
			start--
		}
		for end < len(rs) && !pathStop(rs[end]) {
			end++
		}
		for k := start; k < end; k++ {
			rs[k] = ' '
		}
		i = end
	}
	return rs
}

// pathSpans 找出消息里像绝对路径的片段（以 /、~/ 或 Windows 盘符开头），返回各自的起止下标；网址里的路径不算。
func pathSpans(rs []rune) [][2]int {
	var out [][2]int
	for i := 0; i < len(rs); i++ {
		if !pathStart(rs, i) || (i > 0 && !pathBoundary(rs[i-1])) {
			continue
		}
		j := i
		for j < len(rs) && j-i < maxPathRunes && !pathStop(rs[j]) {
			j++
		}
		out = append(out, [2]int{i, j})
		i = j
	}
	return out
}

func pathStart(rs []rune, i int) bool {
	next := func(k int) rune {
		if i+k < len(rs) {
			return rs[i+k]
		}
		return 0
	}
	switch {
	case rs[i] == '/':
		return next(1) != '/' && next(1) != 0 && !unicode.IsSpace(next(1))
	case rs[i] == '~':
		return next(1) == '/'
	case rs[i] < unicode.MaxASCII && unicode.IsLetter(rs[i]) && next(1) == ':':
		return next(2) == '\\' || next(2) == '/'
	}
	return false
}

// pathBoundary 判断路径前面的字符能不能当分界：紧跟在英文单词、相对路径或另一段路径后面的不算。
func pathBoundary(r rune) bool {
	return !isASCIIWord(r) && !strings.ContainsRune(`/\.-~`, r)
}

func pathStop(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(pathStopChars, r)
}

// resolvePath 把消息里的路径片段落到一个存在的目录上：先按原样，再去掉结尾粘着的中文或标点；是文件时取所在目录。
// 层级太浅的目录（如 /tmp）和用户主目录本身不算项目。
func resolvePath(tok string) (string, bool) {
	home, _ := os.UserHomeDir()
	if rest, ok := strings.CutPrefix(tok, "~/"); ok && home != "" {
		tok = filepath.Join(home, rest)
	}
	tok = strings.TrimRight(tok, ".,;:!?")
	tries := []string{tok, strings.TrimRightFunc(tok, func(r rune) bool { return r >= unicode.MaxASCII || unicode.IsPunct(r) && r != '/' })}
	for _, cand := range tries {
		if cand == "" || !filepath.IsAbs(cand) {
			continue
		}
		cand = filepath.Clean(cand)
		info, err := os.Stat(cand)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			cand = filepath.Dir(cand)
		}
		if strings.Count(filepath.ToSlash(cand), "/") < 2 || cand == home {
			return "", false
		}
		return cand, true
	}
	return "", false
}

// owningProject 把目录归到包含它的已知项目（取最深的那个）；都不包含时取它所在的 git 仓库根目录。
func owningProject(pool []GroupProject, dir string) GroupProject {
	best := -1
	for i, pr := range pool {
		inside := dir == pr.Dir || strings.HasPrefix(dir, pr.Dir+string(filepath.Separator))
		if inside && (best < 0 || len(pr.Dir) > len(pool[best].Dir)) {
			best = i
		}
	}
	if best >= 0 {
		return pool[best]
	}
	return namedProject(repoRoot(dir), "", "")
}

// repoRoot 从 dir 往上找带 .git 的目录，找不到（或到了用户主目录）就用 dir 本身。
func repoRoot(dir string) string {
	home, _ := os.UserHomeDir()
	for d, i := dir, 0; i < rootSearchDepth && d != home; i++ {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return dir
}

func lowerRunes(s string) []rune {
	rs := []rune(s)
	for i, r := range rs {
		rs[i] = unicode.ToLower(r)
	}
	return rs
}

// nameHit 判断 name 是否作为整词出现在已转成小写的 text 里：前后不能紧挨英文字母、数字、下划线或连字符；
// 紧跟在 @ 后面的是在叫拍档，不算。
func nameHit(text []rune, name string) bool {
	nr := lowerRunes(strings.TrimSpace(name))
	if len(nr) < minNameRunes {
		return false
	}
	word := func(r rune) bool { return isASCIIWord(r) || r == '-' }
	for i := 0; i+len(nr) <= len(text); i++ {
		if !slices.Equal(text[i:i+len(nr)], nr) {
			continue
		}
		if i > 0 && (word(text[i-1]) || text[i-1] == '@' || text[i-1] == '＠') {
			continue
		}
		if j := i + len(nr); j < len(text) && word(text[j]) {
			continue
		}
		return true
	}
	return false
}

// PendingProject 是等用户确认要不要加进工作项目的项目：用户消息只靠名字提到了一个还不在群里的项目时，不猜也不派，
// 先问用户。
type PendingProject struct {
	// Seq 是 project_suggest 那条系统提示的序号，确认时按它对上。
	Seq int64  `json:"seq"`
	Dir string `json:"dir"`
	// ID、Name 与 Message（挂起的那条用户消息）存在群记录里，确认后据此加项目、派消息。
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Message int64  `json:"message,omitempty"`
}

// projectTarget 认出用户消息 msg 要在哪个项目里干活。只靠名字认出一个不在群里的项目时不加也不派：记成待确认项先问用户，
// 返回 ok=false；其余情况交给 targetOf，之前挂起的消息随这条新消息作废。
func (p *botsPlugin) projectTarget(ctx context.Context, host *pluginsdk.Host, g Group, msg GroupMessage, known []knownProject) (Group, roundTarget, bool) {
	hits, explicit := recognizeProjects(msg.Text, msg.Attachments, g.Projects, known)
	if len(hits) == 1 && explicit == 0 && !g.hasProject(hits[0].Dir) {
		if p.suggestProject(ctx, host, g.ID, msg, hits[0]) == nil {
			return g, roundTarget{}, false
		}
		hits = nil // 记不下待确认项时照常派，不带这个项目
	} else if g.PendingProject != nil {
		// 清理旧待确认项失败不阻断本次新消息正常派发。
		_ = p.setPending(ctx, host, g.ID, nil)
	}
	g, target := p.targetOf(ctx, host, g, hits)
	return g, target, true
}

// targetOf 把认出的项目变成这一轮的去处：只认出一个时就在那里，它不在群里就自动加进工作项目，并在群里留一条系统提示；
// 认出多个时不猜，交给拍档先问。
func (p *botsPlugin) targetOf(ctx context.Context, host *pluginsdk.Host, g Group, hits []GroupProject) (Group, roundTarget) {
	switch {
	case len(hits) == 0:
		return g, roundTarget{}
	case len(hits) > 1:
		return g, roundTarget{candidates: hits}
	}
	hit := hits[0]
	if g.hasProject(hit.Dir) {
		return g, roundTarget{dir: hit.Dir}
	}
	added := false
	next, err := p.mutateGroup(ctx, host, g.ID, func(g *Group) error {
		if !g.hasProject(hit.Dir) && len(g.Projects) < maxGroupProjects {
			g.Projects, added = append(g.Projects, hit), true
		}
		return nil
	})
	if err != nil {
		return g, roundTarget{dir: hit.Dir}
	}
	if added {
		p.projectAdded(ctx, host, g.ID, hit.Dir)
	}
	return next, roundTarget{dir: hit.Dir}
}

// projectAdded 在群里留一条「已加入工作项目」的系统提示，并通知界面重读群记录。
func (p *botsPlugin) projectAdded(ctx context.Context, host *pluginsdk.Host, groupID, dir string) {
	// 系统提示写入失败不影响已生效的工作项目变更。
	_, _ = p.postMessage(ctx, host, groupID, GroupMessage{Author: AuthorSystem, Notice: NoticeProjectAdded, Project: dir, At: time.Now().UnixMilli()})
	p.notifyChanged(ctx, host, "")
}

// suggestProject 在群里留一条 project_suggest 提示，把项目 pr 记成待确认项，用户消息 msg 先挂起。
func (p *botsPlugin) suggestProject(ctx context.Context, host *pluginsdk.Host, groupID string, msg GroupMessage, pr GroupProject) error {
	note, err := p.postMessage(ctx, host, groupID, GroupMessage{
		Author: AuthorSystem, Notice: NoticeProjectSuggest, Project: pr.Dir, ReplyTo: msg.Seq, At: time.Now().UnixMilli(),
	})
	if err != nil {
		return err
	}
	return p.setPending(ctx, host, groupID, &PendingProject{Seq: note.Seq, Dir: pr.Dir, ID: pr.ID, Name: pr.Name, Message: msg.Seq})
}

// setPending 换掉群的待确认项（nil 表示清掉），并通知界面重读群记录。
func (p *botsPlugin) setPending(ctx context.Context, host *pluginsdk.Host, groupID string, pend *PendingProject) error {
	_, err := p.mutateGroup(ctx, host, groupID, func(g *Group) error {
		g.PendingProject = pend
		return nil
	})
	if err == nil {
		p.notifyChanged(ctx, host, "")
	}
	return err
}

type confirmArgs struct {
	ID     string `json:"id"`
	Seq    int64  `json:"seq"`
	Accept bool   `json:"accept"`
}

// rpcGroupProjectConfirm 回应待确认的项目：accept 时把它加进工作项目，挂起的消息派到那里；否则照常派、不带这个项目。
// 两种都清掉待确认项；seq 对不上当前的待确认项时报参数错。
func (p *botsPlugin) rpcGroupProjectConfirm(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string]bool, error) {
	var in confirmArgs
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	gid := strings.TrimSpace(in.ID)
	unlock, err := p.acquireGroupOp(ctx, gid)
	if err != nil {
		return nil, err
	}
	defer unlock()
	_, bots, err := p.readGroup(ctx, host, gid)
	if err != nil {
		return nil, err
	}
	var pend PendingProject
	added := false
	g, err := p.mutateGroup(ctx, host, strings.TrimSpace(in.ID), func(g *Group) error {
		if g.PendingProject == nil || g.PendingProject.Seq != in.Seq {
			return invalid("no pending project with this seq")
		}
		pend, g.PendingProject = *g.PendingProject, nil
		if in.Accept && !g.hasProject(pend.Dir) && len(g.Projects) < maxGroupProjects {
			g.Projects, added = append(g.Projects, namedProject(pend.Dir, pend.ID, pend.Name)), true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if added {
		p.projectAdded(ctx, host, g.ID, pend.Dir)
	} else {
		p.notifyChanged(ctx, host, "")
	}
	msgs, err := p.readLog(g.ID, pend.Message-1, 0)
	if err != nil {
		return nil, err
	}
	if len(msgs) == 0 || msgs[0].Seq != pend.Message {
		return nil, pluginapi.NewError(pluginapi.CodeNotFound, "message not found")
	}
	target := roundTarget{}
	if in.Accept {
		target.dir = pend.Dir
	}
	p.dispatch(ctx, host, g, bots, msgs[0], target)
	return map[string]bool{"ok": true}, nil
}
