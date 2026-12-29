// group_team_test.go 验证群的工作项目与团队协作：项目列表的规整与校验；成员先在自己的目录里，第一次在项目里干活时才开
// 项目会话；从消息里认项目（名字、路径、拖进来的文件夹、视图传来的已知项目）：给了路径或文件夹的自动加进工作项目，
// 只提到名字的先问用户、消息挂起等确认，认出多个时让拍档先问；没提项目时按规则回退；群主派活落到对应项目的会话；设定、记忆或技能变了下一轮补上；接力时后一位拿到每位拍档的进展，
// 交接记录不进群消息。
package bots

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func createGroupWith(t *testing.T, env *groupEnv, name string, projects []map[string]any, members ...string) Group {
	t.Helper()
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, env.bots[m].ID)
	}
	var res struct{ Group Group }
	if err := callRPC(t, env.h, "s1", RPCGroupCreate, map[string]any{"name": name, "members": ids, "projects": projects}, &res); err != nil {
		t.Fatalf("create group: %v", err)
	}
	return res.Group
}

func sendRaw(t *testing.T, env *groupEnv, args map[string]any) {
	t.Helper()
	if err := callRPC(t, env.h, "s1", RPCGroupSend, args, nil); err != nil {
		t.Fatalf("send %v: %v", args, err)
	}
}

func (e *groupEnv) reload(id string) Group {
	e.t.Helper()
	var list struct{ Groups []Group }
	if err := callRPC(e.t, e.h, "s1", RPCGroupList, struct{}{}, &list); err != nil {
		e.t.Fatal(err)
	}
	if i := indexOfGroup(list.Groups, id); i >= 0 {
		return list.Groups[i]
	}
	e.t.Fatalf("group %s not found", id)
	return Group{}
}

func launched(env *groupEnv) []pluginapi.SubsessionLaunchRequest {
	env.fake.mu.Lock()
	defer env.fake.mu.Unlock()
	return slices.Clone(env.fake.launches)
}

func lastPrompt(env *groupEnv, sid string) string {
	env.fake.mu.Lock()
	defer env.fake.mu.Unlock()
	ps := env.fake.prompts[sid]
	return ps[len(ps)-1]
}

func mustContain(t *testing.T, what, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Fatalf("%s 缺少 %q：\n%s", what, w, text)
		}
	}
}

func TestGroupProjectsAreCleanedAndMembersStartAtHome(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	d1, d2 := t.TempDir(), t.TempDir()
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": d1}, {"dir": d1 + string(filepath.Separator)}, {"dir": d2, "id": "p2", "name": " 网站 "}}, "A", "B")
	if want := []GroupProject{{Dir: d1, Name: filepath.Base(d1)}, {Dir: d2, ID: "p2", Name: "网站"}}; !slices.Equal(g.Projects, want) {
		t.Fatalf("项目应按规整后的路径去重、保持顺序、名字缺省取目录名：%+v", g.Projects)
	}
	for _, l := range launched(env)[2:] {
		if l.CWD == d1 || l.CWD == d2 || l.ProjectID != "" || l.Role != RoleGroupMemberID || l.SystemPromptAppend != "" || !slices.Equal(l.ToolDenylist, []string{learnToolName}) {
			t.Fatalf("成员先在自己的目录里开会话并显式绑定角色，项目会话等用到时再开：%+v", l)
		}
	}
	for _, bad := range []string{"relative/dir", filepath.Join(d1, "missing")} {
		args := map[string]any{"name": "坏", "members": []string{env.bots["A"].ID, env.bots["B"].ID}, "projects": []map[string]any{{"dir": bad}}}
		if err := callRPC(t, env.h, "s1", RPCGroupCreate, args, nil); errCode(err) != pluginapi.CodeInvalidArgument {
			t.Fatalf("项目目录 %q 应被拒绝，got %v", bad, err)
		}
	}
	update := func(args map[string]any) Group {
		t.Helper()
		args["id"] = g.ID
		var res struct{ Group Group }
		if err := callRPC(t, env.h, "s1", RPCGroupUpdate, args, &res); err != nil {
			t.Fatal(err)
		}
		return res.Group
	}
	if got := update(map[string]any{"projects": []map[string]any{{"dir": d2}}}); len(got.Projects) != 1 || got.Projects[0].Dir != d2 {
		t.Fatalf("改项目应收整份列表：%+v", got.Projects)
	}
	if got := update(map[string]any{"name": "改名"}); len(got.Projects) != 1 {
		t.Fatalf("不传项目时不改：%+v", got.Projects)
	}
	if got := update(map[string]any{"projects": []any{}}); got.Projects != nil {
		t.Fatalf("空列表表示不要项目：%+v", got.Projects)
	}
	if n := len(launched(env)); n != 4 {
		t.Fatalf("改项目不重开成员会话，目录不合格时也不建会话：%d", n)
	}
}

func TestGroupMemberOpensProjectSessionOnFirstUse(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	d1, d2 := t.TempDir(), t.TempDir()
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": d1, "id": "p1", "name": "plume"}, {"dir": d2, "name": "web"}}, "A", "B")

	env.send(g, "@A 看看 plume 的登录")
	sa := env.fake.awaitStart(t)
	ls := launched(env)
	if l := ls[len(ls)-1]; len(ls) != 5 || l.CWD != d1 || l.ProjectID != "p1" || l.ReadOnly ||
		l.Role != RoleGroupMemberID || l.SystemPromptAppend != "" || !slices.Equal(l.ToolDenylist, []string{learnToolName}) {
		t.Fatalf("第一次在 plume 里干活时才开项目会话，显式绑定 RoleGroupMemberID 且不再塞入冗余 SystemPromptAppend：%+v", ls[4:])
	}
	if ctxText := interceptBotContext(t, env.h, sa); !strings.Contains(ctxText, "「A」") {
		t.Fatalf("项目会话身份应由 model.context 按会话注入：\n%s", ctxText)
	}
	mustContain(t, "A 的输入", lastPrompt(env, sa), "你这次在项目「plume」里干活："+d1, "群里的工作项目：plume（"+d1+"）、web（"+d2+"）")
	env.fake.finish(sa, "看过了")
	if msgs := env.messages(g, 2); msgs[1].Project != d1 {
		t.Fatalf("回复应记下在哪个项目里干的活：%+v", msgs[1])
	}
	g = env.reload(g.ID)
	a, _ := g.member(env.bots["A"].ID)
	if a.Project != d1 || g.ActiveProject != d1 || len(a.Sessions) != 1 || a.Sessions[0].Dir != d1 || a.Sessions[0].SessionID != sa || a.Sessions[0].Seen == 0 {
		t.Fatalf("项目会话应记在成员下，成员和群都记下最近用的项目：%+v active=%q", a, g.ActiveProject)
	}
	if jobs := env.state(g).Rounds[0].Jobs; jobs[0].Project != d1 || jobs[0].SessionID != sa {
		t.Fatalf("回复进度里应带项目与实际用的会话：%+v", jobs)
	}

	// 没提项目：回到 A 在本群最近用的项目，不再开新会话。
	env.send(g, "@A 再看看")
	if s := env.fake.awaitStart(t); s != sa {
		t.Fatalf("没提项目时应回到最近用的项目会话：%s", s)
	}
	env.fake.finish(sa, "好")
	env.messages(g, 4)
	// B 没在项目里干过：退到群里最近有动作的项目。
	env.send(g, "@B 你也看看")
	sb := env.fake.awaitStart(t)
	if ls := launched(env); len(ls) != 6 || ls[5].CWD != d1 {
		t.Fatalf("B 应在群里最近有动作的项目里开会话：%+v", ls[5:])
	}
	env.fake.finish(sb, "好")
	env.messages(g, 6)
	// 点名另一个项目：A 在那里另开会话。
	env.send(g, "@A 去 web 看看")
	if s := env.fake.awaitStart(t); s == sa || launched(env)[6].CWD != d2 {
		t.Fatalf("点名 web 时 A 应在 web 里另开会话：%s", s)
	}
}

func TestGroupRecognizesProjectsAndAutoAdds(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("攻关", "A", "B")
	repo := t.TempDir()
	for _, d := range []string{".git", "src"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(repo, "src", "main.go")
	if err := os.WriteFile(file, []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 消息里的文件路径落在 git 仓库里：认成仓库根目录，自动加进工作项目，群里留一条系统提示。
	env.send(g, "@A 看看 "+file+"里的报错")
	sa := env.fake.awaitStart(t)
	if ls := launched(env); ls[len(ls)-1].CWD != repo {
		t.Fatalf("应在认出的仓库里开会话：%+v", ls[len(ls)-1])
	}
	msgs := env.messages(g, 2)
	if n := msgs[1]; n.Author != AuthorSystem || n.Notice != NoticeProjectAdded || n.Project != repo || n.Text != "" {
		t.Fatalf("自动加项目后群里应有一条系统提示：%+v", n)
	}
	g = env.reload(g.ID)
	if len(g.Projects) != 1 || g.Projects[0].Dir != repo || g.LastAuthor != AuthorUser || g.LastSeq != msgs[0].Seq {
		t.Fatalf("项目应加进群里，系统提示不改左栏预览：%+v", g)
	}
	mustContain(t, "A 的输入", lastPrompt(env, sa), "你这次在项目「"+filepath.Base(repo)+"」")
	env.fake.finish(sa, "好")
	env.messages(g, 3)

	// 没提项目时 B 跟着群里最近开工的项目走，前面那条「已加入工作项目」的提示也在它的上下文里。
	env.send(g, "@B 接着看")
	sb := env.fake.awaitStart(t)
	if l := launched(env); l[len(l)-1].CWD != repo {
		t.Fatalf("没提项目时回到群里最近开工的项目：%+v", l[len(l)-1])
	}
	mustContain(t, "B 的输入", lastPrompt(env, sb), "【系统】已加入工作项目："+filepath.Base(repo)+"（"+repo+"）")
	env.fake.finish(sb, "好")
	env.messages(g, 5)

	// 拖进来的文件夹也算。
	drop := t.TempDir()
	sendRaw(t, env, map[string]any{"id": g.ID, "text": "@A 看看这个", "attachments": []string{drop}})
	env.fake.awaitStart(t)
	if l := launched(env); l[len(l)-1].CWD != drop {
		t.Fatalf("拖进来的文件夹应认成项目：%+v", l[len(l)-1])
	}
}

func TestRecognizeProjectsRules(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(d1, "main.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	group := []GroupProject{{Dir: d1, Name: "plume"}}
	known := []knownProject{{ID: "k", Name: "plume-web", Path: d2}, {Name: "gone", Path: filepath.Join(d2, "missing")}}
	cases := []struct {
		text string
		want []string
	}{
		{"看看 plume 的登录", []string{d1}},
		{"看看plume项目", []string{d1}},
		{"看看 PLUME", []string{d1}},
		{"看看 plume-web 的首页", []string{d2}},
		{"@plume 你好", nil},
		{"plume 和 plume-web 都看看", []string{d1, d2}},
		{"看看 " + filepath.Join(d1, "main.go") + "里的报错", []string{d1}},
		{"看看 " + d1 + "。", []string{d1}},
		{"看看 " + filepath.Join(d1, "nope") + " 和 /tmp", nil},
		{"文档在 https://example.com/plume/x", nil},
		{"gone 那个项目", nil},
	}
	for _, c := range cases {
		var got []string
		hits, _ := recognizeProjects(c.text, nil, group, known)
		for _, pr := range hits {
			got = append(got, pr.Dir)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("recognize(%q) = %v，want %v", c.text, got, c.want)
		}
	}
	if hits, explicit := recognizeProjects("plume-web 和 "+filepath.Join(d1, "main.go"), nil, group, known); len(hits) != 2 || hits[0].Dir != d1 || explicit != 1 {
		t.Fatalf("路径认出的排在前面并计入 explicit，名字认出的排在后面：%v %d", hits, explicit)
	}
	g := Group{Projects: []GroupProject{{Dir: d1, Name: "plume"}, {Dir: d2, Name: "web"}}}
	if at := g.relayPlace("@B 去 web 补测试", d1); at.dir != d2 {
		t.Fatalf("接力时点名群里的项目就去那里：%+v", at)
	}
	if at := g.relayPlace("@B 接着做", d1); at.dir != d1 {
		t.Fatalf("没点名时跟着交棒的成员：%+v", at)
	}
}

func TestGroupAsksBeforeAddingNamedProject(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("攻关", "A", "B")
	docs, notes := t.TempDir(), t.TempDir()
	known := []map[string]any{{"id": "p9", "name": "docs", "path": docs}, {"name": "notes", "path": notes}}
	confirm := func(g Group, seq int64, accept bool) error {
		return callRPC(t, env.h, "s1", RPCGroupProjectConfirm, map[string]any{"id": g.ID, "seq": seq, "accept": accept}, nil)
	}
	base := len(launched(env))

	// 随口提到 docs：Plume 里有这个项目但不在群里，不加、不派，留一条待确认提示；重启后待确认项还在。
	sendRaw(t, env, map[string]any{"id": g.ID, "text": "@A 顺便看看 Docs 里的错别字", "knownProjects": known})
	msgs := env.messages(g, 2)
	if n := msgs[1]; n.Author != AuthorSystem || n.Notice != NoticeProjectSuggest || n.Project != docs || n.ReplyTo != msgs[0].Seq || n.Text != "" {
		t.Fatalf("只提到名字时应留一条待确认提示：%+v", n)
	}
	env.fake.noMoreStarts(t)
	env = env.restart(nil)
	if g = env.reload(g.ID); len(g.Projects) != 0 || len(launched(env)) != base || g.LastSeq != msgs[0].Seq {
		t.Fatalf("确认前不加项目、不开会话，提示不改左栏：%+v", g)
	}
	if st := env.state(g); st.PendingProject == nil || *st.PendingProject != (PendingProject{Seq: msgs[1].Seq, Dir: docs, Name: "docs"}) {
		t.Fatalf("回复进度里应带上待确认项：%+v", st.PendingProject)
	}
	if err := confirm(g, msgs[0].Seq, true); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("seq 不是当前待确认项时报参数错：%v", err)
	}

	// 确认加进来：带上 Plume 项目 ID，留一条已加入提示，挂起的消息派到 docs。
	if err := confirm(g, msgs[1].Seq, true); err != nil {
		t.Fatal(err)
	}
	sa := env.fake.awaitStart(t)
	if l := launched(env); l[len(l)-1].CWD != docs || l[len(l)-1].ProjectID != "p9" {
		t.Fatalf("确认后应在 docs 里开会话：%+v", l[len(l)-1])
	}
	mustContain(t, "A 的输入", lastPrompt(env, sa), "顺便看看 Docs 里的错别字", "你这次在项目「docs」")
	if g = env.reload(g.ID); len(g.Projects) != 1 || g.Projects[0] != (GroupProject{Dir: docs, ID: "p9", Name: "docs"}) || g.PendingProject != nil {
		t.Fatalf("确认后加进工作项目并清掉待确认项：%+v", g)
	}
	if n := env.messages(g, 3)[2]; n.Notice != NoticeProjectAdded || n.Project != docs {
		t.Fatalf("确认后群里应有一条已加入提示：%+v", n)
	}
	if err := confirm(g, msgs[1].Seq, true); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("确认过的不能再确认：%v", err)
	}
	env.fake.finish(sa, "好")
	env.messages(g, 4)

	// 挂起期间又发了新消息：待确认项作废，挂起的那条不再派，新消息照常走。
	g2 := env.createGroup("另一个", "A", "B")
	sendRaw(t, env, map[string]any{"id": g2.ID, "text": "@B notes 里那条也看看", "knownProjects": known})
	voided := env.messages(g2, 2)[1]
	sendRaw(t, env, map[string]any{"id": g2.ID, "text": "@A 算了，先看别的", "knownProjects": known})
	if sid := env.fake.awaitStart(t); sid != env.member(g2, "A") {
		t.Fatalf("新消息照常派：%s", sid)
	}
	env.fake.noMoreStarts(t)
	if st := env.state(g2); st.PendingProject != nil {
		t.Fatalf("新消息让待确认项作废：%+v", st.PendingProject)
	}
	if err := confirm(g2, voided.Seq, true); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("作废的待确认项不能再确认：%v", err)
	}
	env.fake.finish(env.member(g2, "A"), "好")
	env.messages(g2, 4)

	// 不加：照常派，不带这个项目，等确认的提示也不进拍档的上下文。
	sendRaw(t, env, map[string]any{"id": g2.ID, "text": "@B notes 里那条也看看", "knownProjects": known})
	suggest := env.messages(g2, 6)[5]
	if err := confirm(g2, suggest.Seq, false); err != nil {
		t.Fatal(err)
	}
	sb := env.fake.awaitStart(t)
	if sb != env.member(g2, "B") {
		t.Fatalf("不加时照常在拍档自己的目录里派：%s", sb)
	}
	if p := lastPrompt(env, sb); strings.Contains(p, "【系统】") || strings.Contains(p, "你这次在项目") {
		t.Fatalf("不加的项目不进上下文，等确认的提示也不进：\n%s", p)
	}
	if g2 = env.reload(g2.ID); len(g2.Projects) != 0 || g2.PendingProject != nil {
		t.Fatalf("不加时项目列表不变，待确认项清掉：%+v", g2)
	}
}

func TestGroupAmbiguousProjectsAskFirst(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	d1, d2 := t.TempDir(), t.TempDir()
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": d1, "name": "plume"}, {"dir": d2, "name": "web"}}, "A", "B")
	env.send(g, "@A plume 还是 web 先做？")
	sa := env.fake.awaitStart(t)
	if sa != env.member(g, "A") || len(launched(env)) != 4 {
		t.Fatalf("认出多个项目时不猜，在拍档当前的会话里跑：%s", sa)
	}
	mustContain(t, "A 的输入", lastPrompt(env, sa), "这条消息可能指这几个项目：plume（"+d1+"）、web（"+d2+"）。先问用户是哪一个")
}

func TestOwnerDispatchesIntoProjectSessions(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	d1, d2 := t.TempDir(), t.TempDir()
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": d1, "name": "plume"}, {"dir": d2, "name": "web"}}, "A", "B")
	env.fake.judge = answer(`{"pick":[{"member":2,"project":2}],"reason":"B 管网站"}`)
	env.send(g, "首页打不开了")
	sb := env.fake.awaitStart(t)
	if ls := launched(env); len(ls) != 5 || ls[4].CWD != d2 {
		t.Fatalf("群主给 B 指定了 web，应在 web 里开会话：%+v", ls[4:])
	}
	g = env.reload(g.ID)
	if b, _ := g.member(env.bots["B"].ID); !b.owns(sb) {
		t.Fatalf("开工的应是 B 的会话：%s", sb)
	}
	env.fake.mu.Lock()
	req := env.fake.judged[0]
	env.fake.mu.Unlock()
	mustContain(t, "群主的判断请求", req.Messages[0].Content, "工作项目：\n1. plume（"+d1+"）\n2. web（"+d2+"）")
	mustContain(t, "群主的判断说明", req.System, `{"member":成员编号,"project":项目编号}`)
}

func TestGroupMemberGetsFreshBriefAfterMemoryChange(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": t.TempDir(), "name": "plume"}}, "A", "B")
	env.send(g, "@A 你好")
	sa := env.fake.awaitStart(t)
	if p := lastPrompt(env, sa); strings.Contains(p, "你的设定或记忆有更新") {
		t.Fatalf("群消息正文不应重复拼接 brief：\n%s", p)
	}
	env.fake.finish(sa, "你好")
	env.messages(g, 2)

	args := map[string]any{"id": env.bots["A"].ID, "op": "add", "text": "用户喜欢简短的回答。"}
	if err := callRPC(t, env.h, "s1", RPCMemorySet, args, nil); err != nil {
		t.Fatal(err)
	}
	env.send(g, "@A 再说一句")
	env.fake.awaitStart(t)
	if p := lastPrompt(env, sa); strings.Contains(p, "你的设定或记忆有更新") {
		t.Fatalf("记忆更新走 model.context，不应在群消息里重复塞 brief：\n%s", p)
	}
	if ctxText := interceptBotContext(t, env.h, sa); !strings.Contains(ctxText, "用户喜欢简短的回答。") {
		t.Fatalf("记忆变了后应立即经 model.context 反映到项目会话：\n%s", ctxText)
	}
	env.fake.finish(sa, "好")
	env.messages(g, 4)
}

func TestGroupProjectMemberSeesOwnSkills(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	a := env.bots["A"].ID
	skill := func(method string, args map[string]any) {
		t.Helper()
		args["id"] = a
		if err := callRPC(t, env.h, "s1", method, args, nil); err != nil {
			t.Fatalf("%s %v: %v", method, args, err)
		}
	}
	skill(RPCSkillSave, map[string]any{"name": "ship-check", "description": "提交前的检查清单", "content": "先跑测试再提交。"})
	path := filepath.Join(env.root, a, skillsDir, "ship-check", skillFileName)
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": t.TempDir(), "name": "plume"}}, "A", "B")
	if l := launched(env)[2]; l.SystemPromptAppend != "" {
		t.Fatalf("自己目录里的会话由核心按目录发现技能，系统提示里不重复列：%q", l.SystemPromptAppend)
	}

	// 项目会话：启用的技能连同 SKILL.md 的绝对路径经 model.context 注入，只列自己的，启动时不再塞入 SystemPromptAppend。
	env.send(g, "@A 看看")
	sa := env.fake.awaitStart(t)
	if l := launched(env)[4]; l.SystemPromptAppend != "" {
		t.Fatalf("项目会话启动不再注入冗余 SystemPromptAppend：%q", l.SystemPromptAppend)
	}
	if ctxA := interceptBotContext(t, env.h, sa); !strings.Contains(ctxA, "ship-check：提交前的检查清单（"+path+"）") {
		t.Fatalf("A 的项目会话应经 model.context 列出自己的技能和路径：%q", ctxA)
	}
	env.fake.finish(sa, "好")
	env.messages(g, 2)
	env.send(g, "@B 看看")
	sb := env.fake.awaitStart(t)
	if ctxB := interceptBotContext(t, env.h, sb); strings.Contains(ctxB, "ship-check") || strings.Contains(ctxB, "你的技能") {
		t.Fatalf("B 没有技能，不应列出：%q", ctxB)
	}
	env.fake.finish(sb, "好")
	env.messages(g, 4)

	// 停用旧技能、新增一个：model.context 实时反映最新技能清单，停用的不再出现，群消息不塞 brief。
	skill(RPCSkillSet, map[string]any{"name": "ship-check", "enabled": false})
	skill(RPCSkillSave, map[string]any{"name": "review-flow", "description": "评审流程", "content": "先看测试再看实现。"})
	env.send(g, "@A 再看看")
	env.fake.awaitStart(t)
	if p := lastPrompt(env, sa); strings.Contains(p, "你的设定或记忆有更新") {
		t.Fatalf("技能更新不再拼进群消息正文：\n%s", p)
	}
	ctxA2 := interceptBotContext(t, env.h, sa)
	mustContain(t, "技能变了后的 model.context", ctxA2, "review-flow：评审流程")
	if strings.Contains(ctxA2, "ship-check") {
		t.Fatalf("停用的技能不应再出现：\n%s", ctxA2)
	}
}

func TestGroupRelayCarriesTeamContext(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	dir := t.TempDir()
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": dir, "name": "plume"}}, "A", "B")
	env.send(g, "@A 修好登录页，再让 B 补测试")
	sa := env.fake.awaitStart(t)
	mustContain(t, "A 的输入", lastPrompt(env, sa), "这一轮用户要做的事：@A 修好登录页，再让 B 补测试", "你这次在项目「plume」里干活："+dir,
		handoffOpen, "改了：", "终端：", "网页：")
	env.fake.finish(sa, "改好了，@B 补一下测试。\n\n"+handoffOpen+"\n做了：修了登录页的跳转\n改了：web/login.go、web/login_test.go\n"+
		"终端：npm run dev 还开着\n网页：http://localhost:3000/login\n决定：登录失败统一回 401\n"+handoffClose)

	sb := env.fake.awaitStart(t)
	msgs := env.messages(g, 2)
	if reply := msgs[1]; reply.Text != "改好了，@B 补一下测试。" || !strings.Contains(reply.Handoff, "web/login.go") || reply.Project != dir {
		t.Fatalf("交接记录应收走存起来，不进群消息正文：%+v", reply)
	}
	g = env.reload(g.ID)
	if b, _ := g.member(env.bots["B"].ID); len(b.Sessions) != 1 || b.Sessions[0].SessionID != sb || b.Sessions[0].Dir != dir {
		t.Fatalf("接力的 B 应跟着 A 在同一个项目里干活：%+v", b)
	}
	pb := lastPrompt(env, sb)
	mustContain(t, "B 的输入", pb,
		"【A】在「plume」：做了：修了登录页的跳转；改了：web/login.go、web/login_test.go；终端：npm run dev 还开着；网页：http://localhost:3000/login；决定：登录失败统一回 401",
		"已经定下的：\n  · 登录失败统一回 401",
		"这一轮用户要做的事：@A 修好登录页",
	)
	if strings.Contains(pb, "【A】改好了，@B 补一下测试。\n"+handoffOpen) {
		t.Fatalf("群聊记录里不应出现交接记录原文：\n%s", pb)
	}
	// 交接记录里的 @ 不算点名，不会再叫醒别人。
	env.fake.finish(sb, "测试补好了\n"+handoffOpen+"\n做了：补了测试，@A 可以看看\n改了：web/login_test.go\n决定：无\n"+handoffClose)
	env.fake.noMoreStarts(t)
	if msgs := env.messages(g, 3); msgs[2].Text != "测试补好了" {
		t.Fatalf("B 的回复正文不应带交接记录：%+v", msgs[2])
	}
	// 下一轮 A 也能看到自己上次交的记录和 B 的进展。
	env.send(g, "@A 看看 B 补的测试")
	env.fake.awaitStart(t)
	mustContain(t, "A 下一轮的输入", lastPrompt(env, sa), "【你自己】在「plume」：做了：修了登录页的跳转", "【B】在「plume」：做了：补了测试")
}

// TestGroupTeamContextUsesHostChangedFiles 验证团队上下文里的「改了」优先用宿主记下的改动文件：自报的那一行换掉，
// 宿主没记到时照旧用自报的，没交交接记录但改了文件的回复也算进展。
func TestGroupTeamContextUsesHostChangedFiles(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	dir := t.TempDir()
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": dir, "name": "plume"}}, "A", "B", "C")
	steps := []struct{ who, reply string }{
		{"A", "看完了\n" + handoffOpen + "\n做了：看了登录页\n改了：无\n决定：无\n" + handoffClose},
		{"B", "好了\n" + handoffOpen + "\n做了：补了测试\n改了：web/c_test.go\n" + handoffClose},
		{"C", "调好了"},
	}
	hostChanged := map[string][]string{"A": {"web/a.go", "web/b.go"}, "C": {"web/d.go"}}
	for i, st := range steps {
		env.send(g, "@"+st.who+" 看看登录页")
		env.fake.finishChanged(env.fake.awaitStart(t), st.reply, hostChanged[st.who]...)
		env.messages(g, 2*(i+1))
	}
	if msgs := env.messages(g, 6); !slices.Equal(msgs[1].Changed, hostChanged["A"]) || msgs[3].Changed != nil {
		t.Fatalf("回复应记下宿主给的改动文件：A=%q B=%q", msgs[1].Changed, msgs[3].Changed)
	}
	env.send(g, "@A 接着看")
	mustContain(t, "A 下一轮的输入", lastPrompt(env, env.fake.awaitStart(t)),
		"【你自己】在「plume」：做了：看了登录页；改了：web/a.go、web/b.go；决定：无",
		"【B】在「plume」：做了：补了测试；改了：web/c_test.go",
		"【C】在「plume」：改了：web/d.go",
	)
}

func TestHandoffWithChanged(t *testing.T) {
	for _, tc := range []struct {
		note    string
		changed []string
		en      bool
		want    string
	}{
		{"做了：x\n改了：无", nil, false, "做了：x\n改了：无"},
		{"做了：x\n- 改了: 无\n决定：无", []string{"a.go"}, false, "做了：x\n改了：a.go\n决定：无"},
		{"Did: x\nchanged: none", []string{"a.go", "b.go"}, true, "Did: x\nChanged: a.go, b.go"},
		{"做了：x", []string{"a.go"}, false, "做了：x\n改了：a.go"},
	} {
		if got := handoffWithChanged(tc.note, tc.changed, tc.en); got != tc.want {
			t.Errorf("handoffWithChanged(%q, %q) = %q, want %q", tc.note, tc.changed, got, tc.want)
		}
	}
}

func TestSplitHandoff(t *testing.T) {
	cases := []struct{ in, text, note string }{
		{"只说一句", "只说一句", ""},
		{"正文\n<handoff>\n做了：x\n</handoff>", "正文", "做了：x"},
		{"正文\n<handoff>\n做了：没写结束标记", "正文", "做了：没写结束标记"},
		{"<handoff>做了：只有记录</handoff>", "做了：只有记录", "做了：只有记录"},
		{"前\n<handoff>决定：a</handoff>\n后", "前\n\n后", "决定：a"},
	}
	for _, c := range cases {
		if text, note := splitHandoff(c.in); text != c.text || note != c.note {
			t.Fatalf("splitHandoff(%q) = %q, %q; want %q, %q", c.in, text, note, c.text, c.note)
		}
	}
	if got := handoffDecisions("做了：x\n决定：无\n- 决定: 统一用 401\nDecided: none\nDecided: ship it"); !slices.Equal(got, []string{"统一用 401", "ship it"}) {
		t.Fatalf("handoffDecisions = %v", got)
	}
}
