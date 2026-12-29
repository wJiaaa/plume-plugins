// project.go 管群的工作项目列表与成员在各项目里的会话：成员先只有拍档自己目录里的会话，第一次在某个项目里干活时
// 才在项目目录里开一个，像私聊一样读写文件、跑命令。拍档身份、指令、私人记忆与技能清单统一经 model.context 按会话
// 实时注入；这次在哪干活由 Group.place 定。
//
// 同一个项目目录同时只让一位拍档直接改：别的拍档正占着时，后来的这位在自己的工作树（git worktree）里干，干完由群主
// 接一条合回任务，等项目目录空出来后在那里把分支合回去，有冲突在群里说明。
package bots

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	errProjectDir    = "project directory must be an existing absolute directory"
	maxGroupProjects = 20
)

var errMemberGone = pluginapi.NewError(pluginapi.CodeNotFound, "member left the group")

// GroupProject 是群的一个工作项目。
type GroupProject struct {
	// Dir 是规整后的绝对路径，也是项目在群里的标识。
	Dir string `json:"dir"`
	// ID 是对应的 Plume 项目，可选。
	ID string `json:"id,omitempty"`
	// Name 是显示名，没给时取目录名。
	Name string `json:"name"`
}

// MemberSession 是成员在一个工作项目里的会话，第一次在这个项目里干活时才开。
type MemberSession struct {
	Dir       string `json:"dir"`
	SessionID string `json:"sessionId"`
	// Worktree 是这个会话自己的工作树分支；空串表示直接在项目目录里干活。
	Worktree string `json:"worktree,omitempty"`
	// Seen 与 GroupMember.Seen 同义，按会话各记各的。
	Seen int64 `json:"seen,omitempty"`
}

// cleanProjectDir 校验并规整项目目录：必须是已存在的绝对路径目录。
func cleanProjectDir(raw string) (string, error) {
	dir := strings.TrimSpace(raw)
	if dir == "" || !filepath.IsAbs(dir) {
		return "", invalid(errProjectDir)
	}
	dir = filepath.Clean(dir)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", invalid(errProjectDir)
	}
	return dir, nil
}

// cleanProjects 校验并规整工作项目列表：按规整后的路径去重并保持加入顺序，名字缺省取目录名。
func cleanProjects(raw []GroupProject) ([]GroupProject, error) {
	out := make([]GroupProject, 0, len(raw))
	for _, pr := range raw {
		dir, err := cleanProjectDir(pr.Dir)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(out, func(x GroupProject) bool { return x.Dir == dir }) {
			out = append(out, namedProject(dir, pr.ID, pr.Name))
		}
	}
	if len(out) > maxGroupProjects {
		return nil, invalid("too many projects")
	}
	return out, nil
}

// namedProject 组出一个项目：名字压成一行并限长，空的取目录名。
func namedProject(dir, id, name string) GroupProject {
	name = clipRunes(singleLine(name), maxNameRunes)
	if name == "" {
		name = filepath.Base(dir)
	}
	return GroupProject{Dir: dir, ID: strings.TrimSpace(id), Name: name}
}

// project 按目录找群里的项目；已被移出列表时退回只有目录名的项目。
func (g Group) project(dir string) (GroupProject, bool) {
	if i := slices.IndexFunc(g.Projects, func(x GroupProject) bool { return x.Dir == dir }); i >= 0 {
		return g.Projects[i], true
	}
	return namedProject(dir, "", ""), false
}

func (g Group) hasProject(dir string) bool {
	_, ok := g.project(dir)
	return dir != "" && ok
}

// seat 返回成员在 dir 里干活用的会话：dir 为空是拍档自己目录里的会话；项目里还没开过时 ok 为 false。
func (m GroupMember) seat(dir string) (MemberSession, bool) {
	if dir == "" {
		return MemberSession{SessionID: m.SessionID, Seen: m.Seen}, m.SessionID != ""
	}
	i := slices.IndexFunc(m.Sessions, func(s MemberSession) bool { return s.Dir == dir && s.Worktree == "" })
	if i < 0 {
		return MemberSession{}, false
	}
	return m.Sessions[i], true
}

// worktreeSeat 返回成员在项目 dir 里自己那棵工作树上的会话，别的拍档占着项目目录时在这里干活；还没开过时 ok 为 false。
func (m GroupMember) worktreeSeat(dir string) (MemberSession, bool) {
	i := slices.IndexFunc(m.Sessions, func(s MemberSession) bool { return s.Dir == dir && s.Worktree != "" })
	if i < 0 {
		return MemberSession{}, false
	}
	return m.Sessions[i], true
}

// branchOf 返回会话 sid 所在工作树的分支；不是工作树上的会话时为空。
func (m GroupMember) branchOf(sid string) string {
	i := slices.IndexFunc(m.Sessions, func(s MemberSession) bool { return s.SessionID == sid })
	if i < 0 {
		return ""
	}
	return m.Sessions[i].Worktree
}

// sessionIDs 是成员在这个群里的全部会话：自己目录里的，加上各项目里的。
func (m GroupMember) sessionIDs() []string {
	out := []string{m.SessionID}
	for _, s := range m.Sessions {
		out = append(out, s.SessionID)
	}
	return out
}

func (m GroupMember) owns(sessionID string) bool {
	return sessionID != "" && slices.Contains(m.sessionIDs(), sessionID)
}

// markSeat 在输入送达后记下这个会话看到的进度。
func (m *GroupMember) markSeat(sessionID string, seen int64) {
	if m.SessionID == sessionID {
		m.Seen = max(m.Seen, seen)
		return
	}
	for i := range m.Sessions {
		if s := &m.Sessions[i]; s.SessionID == sessionID {
			s.Seen = max(s.Seen, seen)
		}
	}
}

// roundTarget 是从一轮用户消息里认出的项目：只认出一个时 dir 是它；认出多个时 candidates 列出它们。
type roundTarget struct {
	dir        string
	candidates []GroupProject
}

// jobPlace 是一次回复在哪干活：dir 为空表示拍档自己的目录；candidates 非空时要它先问用户是哪个项目。
type jobPlace struct {
	dir        string
	candidates []GroupProject
}

// place 定下成员这次在哪干活。认出唯一项目就在那里；认出多个时不猜，留在它当前的位置并带上候选；没提项目时依次退到
// 它在本群最近用的项目、群里最近有动作的项目、群里唯一的项目，都没有就在自己的目录里。
func (g Group) place(botID string, t roundTarget) jobPlace {
	m, _ := g.member(botID)
	if t.dir != "" {
		return jobPlace{dir: t.dir}
	}
	if len(t.candidates) > 1 {
		at := jobPlace{candidates: t.candidates}
		if g.hasProject(m.Project) {
			at.dir = m.Project
		}
		return at
	}
	for _, dir := range []string{m.Project, g.ActiveProject} {
		if g.hasProject(dir) {
			return jobPlace{dir: dir}
		}
	}
	if len(g.Projects) == 1 {
		return jobPlace{dir: g.Projects[0].Dir}
	}
	return jobPlace{}
}

// relayPlace 定下接力的成员在哪干活：回复里点名了群里唯一一个项目就去那里，否则跟着交棒的成员留在同一处。
func (g Group) relayPlace(text, dir string) jobPlace {
	if hits, _ := recognizeProjects(text, nil, g.Projects, nil); len(hits) == 1 && g.hasProject(hits[0].Dir) {
		return jobPlace{dir: hits[0].Dir}
	}
	return jobPlace{dir: dir}
}

// groupApprovalScope 是群里拍档会话共用的批准共享域：同一个群的拍档共用批准过的东西，不同群互不相通。
func groupApprovalScope(groupID string) string { return "bots:" + groupID }

// seatPermission 是项目会话交给宿主的权限档位。跟随全局时传显式清除哨兵 "inherit"，
// 通知宿主清空该会话此前可能记下的收紧上限，使拍档从 ask/auto 改回跟随时能恢复跟随全局。
func seatPermission(b Bot) string {
	if b.Permission == PermissionFollow {
		return "inherit"
	}
	return b.Permission
}

// seatLaunchPeerInbound 在拍档显式开启 AllowPeerContact 时返回 mode_parity，默认关闭返回空串避免存量拍档意外入网。
func seatLaunchPeerInbound(b Bot) string {
	if b.AllowPeerContact {
		return "mode_parity"
	}
	return ""
}

// seatStartPeerInbound 在每轮开轮时同步拍档当前入网开关：开启时置 mode_parity，关闭时收紧为 refuse 立即退出跨会话联络。
func seatStartPeerInbound(b Bot) string {
	if b.AllowPeerContact {
		return "mode_parity"
	}
	return "refuse"
}

// openSeat 在项目里给成员开会话：工作目录是项目目录，绑定声明式 RoleGroupMemberID 角色，开好后记进群记录；
// 拍档身份、私人记忆与技能清单统一由 model.context 按会话注入；成员这时已被移出群时归档刚开的会话。
func (p *botsPlugin) openSeat(ctx context.Context, host *pluginsdk.Host, g Group, b Bot, dir string, isolate bool) (MemberSession, error) {
	pr, _ := g.project(dir)
	res, err := host.Subsessions().Launch(ctx, pluginapi.SubsessionLaunchRequest{
		CWD: pr.Dir, ProjectID: pr.ID, Owner: p.ownerID(), Role: RoleGroupMemberID, Title: b.Name + " · " + g.Name + " · " + pr.Name,
		Model: b.Model, ToolDenylist: []string{learnToolName},
		UseWorktree: isolate, RunWorktreeInit: isolate, PermissionMode: seatPermission(b), ApprovalScope: groupApprovalScope(g.ID), PeerInbound: seatLaunchPeerInbound(b),
	})
	sid := strings.TrimSpace(res.SessionID)
	if err == nil && sid == "" {
		err = pluginapi.NewError(pluginapi.CodeInvalidResult, "launch returned empty session id")
	}
	if err != nil {
		return MemberSession{}, err
	}
	seat := MemberSession{Dir: pr.Dir, SessionID: sid, Worktree: strings.TrimSpace(res.WorktreeBranch)}
	_, err = p.mutateGroup(ctx, host, g.ID, func(g *Group) error {
		for i := range g.Members {
			if g.Members[i].BotID == b.ID {
				g.Members[i].Sessions = append(g.Members[i].Sessions, seat)
				return nil
			}
		}
		return errMemberGone
	})
	if err != nil {
		p.archiveSession(context.WithoutCancel(ctx), host, sid)
		return MemberSession{}, err
	}
	return seat, nil
}

// takeSeat 返回成员这次在 dir 里干活用的会话，没有就先开：isolate 时用它自己那棵工作树上的会话；项目不在 git 仓库里
// 或开不出工作树时，退回项目目录本身。
func (p *botsPlugin) takeSeat(ctx context.Context, host *pluginsdk.Host, g Group, b Bot, dir string, isolate bool) (MemberSession, error) {
	m, _ := g.member(b.ID)
	if isolate && inGitRepo(dir) {
		if seat, ok := m.worktreeSeat(dir); ok {
			return seat, nil
		}
		if seat, err := p.openSeat(ctx, host, g, b, dir, true); err == nil || isMemberGone(err) {
			return seat, err
		}
	}
	if seat, ok := m.seat(dir); ok {
		return seat, nil
	}
	return p.openSeat(ctx, host, g, b, dir, false)
}

// inGitRepo 判断项目目录是否在 git 仓库里；不在时开不出工作树。
func inGitRepo(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(repoRoot(dir), ".git"))
	return err == nil
}

// sharedBusyLocked 判断除 self 外有没有回复正直接在项目 dir 的目录里干活（在各自工作树里的不算），各群一起看；
// 调用方须持有 p.mu。
func (p *botsPlugin) sharedBusyLocked(dir string, self *ReplyJob) bool {
	for _, rt := range p.runtimes {
		for _, j := range rt.running {
			if j != self && j.Project == dir && !j.isolate {
				return true
			}
		}
	}
	return false
}

// canStartLocked 判断排队的 j 现在能不能开始：成员没在回别的；合回任务还要等项目目录里没人干活。调用方须持有 p.mu。
func (p *botsPlugin) canStartLocked(rt *groupRuntime, j *ReplyJob) bool {
	return rt.running[j.BotID] == nil && !(j.Merge && p.sharedBusyLocked(j.Project, nil))
}

// hasQueuedLocked 报告同一轮里 botID 是否已经有一条还没开始的排队回复；调用方须持有 p.mu。
func (rt *groupRuntime) hasQueuedLocked(round int64, botID string) bool {
	return slices.ContainsFunc(rt.queue, func(j *ReplyJob) bool {
		return j.Round == round && j.BotID == botID && j.State == JobQueued
	})
}

// mergeBackLocked 在 job 于自己的工作树里干完后，给群主排一条接 reply 这条回复的合回任务，在项目目录本身里把那棵工作树的
// 分支合回去。返回群主，回复里也 @ 了群主时不再另排接力。调用方须持有 p.mu。
func (rt *groupRuntime) mergeBackLocked(round *roundState, g Group, job *ReplyJob, reply int64) string {
	owner := g.owner()
	if j := rt.enqueueLocked(round, g, owner, reply, job.BotID, jobPlace{dir: job.Project}); j != nil {
		j.Merge = true
	}
	return owner
}

// pumpWaiting 在项目 dir 的目录空出来后，叫醒别的群里等着在那里合回的任务。
func (p *botsPlugin) pumpWaiting(dir, except string) {
	if dir == "" {
		return
	}
	var ids []string
	p.mu.Lock()
	for id, rt := range p.runtimes {
		if id != except && slices.ContainsFunc(rt.queue, func(j *ReplyJob) bool { return j.Merge && j.Project == dir }) {
			ids = append(ids, id)
		}
	}
	p.mu.Unlock()
	for _, id := range ids {
		p.pump(id)
	}
}

// isMemberGone 判断开会话失败是不是因为成员已被移出群。
func isMemberGone(err error) bool { return errors.Is(err, errMemberGone) }

// writeHomeFor 确保拍档目录与 .plume/config.json 就绪并返回目录路径；拍档身份与记忆由 RoleDecl 与 model.context 注入。
func (p *botsPlugin) writeHomeFor(_ context.Context, host *pluginsdk.Host, b Bot) (string, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	return writeHome(p.workRoot(host), b)
}

// skillIndex 列出拍档启用的技能：名字、描述与 SKILL.md 的绝对路径；没有启用的技能或读不到目录时返回空串。
// 调用方须持有 p.opMu。
func skillIndex(root, botID, locale string) string {
	res, err := listSkills(root, botID)
	if err != nil {
		return ""
	}
	en := pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn
	var sb strings.Builder
	for _, s := range res.Skills {
		if !s.Enabled {
			continue
		}
		path := filepath.Join(root, botID, skillsDir, s.Name, skillFileName)
		if en {
			fmt.Fprintf(&sb, skillIndexItemFmtEN, s.Name, oneLine(s.Description), path)
		} else {
			fmt.Fprintf(&sb, skillIndexItemFmtZH, s.Name, oneLine(s.Description), path)
		}
	}
	if sb.Len() == 0 {
		return ""
	}
	if en {
		return skillIndexHeaderEN + sb.String()
	}
	return skillIndexHeaderZH + sb.String()
}
