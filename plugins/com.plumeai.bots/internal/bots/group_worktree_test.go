// group_worktree_test.go 验证同一项目里的并发：别的拍档正在项目目录里干活时，后来的这位在自己的工作树里干，干完由群主
// 等项目目录空出来后，在项目目录本身里接一条合回任务；工作树会话下次照旧复用，项目目录空着时直接在项目目录里干；
// 项目不在 git 仓库里时开不出工作树，照旧都在项目目录里干。
package bots

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gitProject 建一个带 .git 的临时项目目录。
func gitProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// awaitStarts 等 n 位成员开始回复，返回各自的会话。
func awaitStarts(t *testing.T, env *groupEnv, n int) []string {
	t.Helper()
	out := make([]string, 0, n)
	for range n {
		out = append(out, env.fake.awaitStart(t))
	}
	return out
}

// jobsOf 返回一轮里 botID 的全部回复。
func jobsOf(r Round, botID string) []ReplyJob {
	return slices.DeleteFunc(slices.Clone(r.Jobs), func(j ReplyJob) bool { return j.BotID != botID })
}

func TestGroupLaterMemberWorksInOwnWorktreeAndOwnerMergesBack(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	repo := gitProject(t)
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": repo, "name": "shop"}}, "A", "B", "C")
	if err := callRPC(t, env.h, "s1", RPCGroupUpdate, map[string]any{"id": g.ID, "concurrency": 3}, nil); err != nil {
		t.Fatal(err)
	}
	idA, idC := env.bots["A"].ID, env.bots["C"].ID
	base := len(launched(env))

	// B 先占着项目目录，后来的 C 到自己的工作树里干，开工作树时照样跑项目的初始化脚本。
	env.send(g, "@B @C 去 shop 一起改登录")
	starts := awaitStarts(t, env, 2)
	ls := launched(env)[base:]
	if len(ls) != 2 || ls[0].CWD != repo || ls[1].CWD != repo || ls[0].UseWorktree == ls[1].UseWorktree {
		t.Fatalf("一位在项目目录里、一位在自己的工作树里：%+v", ls)
	}
	g = env.reload(g.ID)
	mb, _ := g.member(env.bots["B"].ID)
	mc, _ := g.member(idC)
	sb, okB := mb.seat(repo)
	sc, okC := mc.worktreeSeat(repo)
	if !okB || !okC || sc.Worktree == "" || !slices.Contains(starts, sb.SessionID) || !slices.Contains(starts, sc.SessionID) {
		t.Fatalf("B 应在项目目录里、C 应在自己的工作树里开工：%+v %+v", mb.Sessions, mc.Sessions)
	}
	if _, ok := mc.seat(repo); ok {
		t.Fatalf("C 还没直接在项目目录里干过活：%+v", mc.Sessions)
	}
	for _, l := range ls {
		if l.UseWorktree != l.RunWorktreeInit {
			t.Fatalf("开工作树时应跑项目的初始化脚本，直接在项目目录里时不跑：%+v", l)
		}
	}
	mustContain(t, "B 的输入", lastPrompt(env, sb.SessionID), "你这次在项目「shop」里干活")
	mustContain(t, "C 的输入", lastPrompt(env, sc.SessionID), "你这次在项目「shop」（"+repo+"）的独立工作树里干活，分支 "+sc.Worktree,
		"干完把改动提交到你的分支，群主会把它合回项目")

	// C 先干完：回复带上分支，@ 群主也只并进一条合回任务；B 还占着项目目录，合回任务先排着。
	env.fake.finish(sc.SessionID, "改好了 @A 帮忙看看")
	rc := replyOf(env.messages(g, 2), idC)
	if rc.Worktree != sc.Worktree || rc.Project != repo {
		t.Fatalf("工作树里干的回复应带上分支：%+v", rc)
	}
	env.fake.noMoreStarts(t)
	if js := jobsOf(env.state(g).Rounds[0], idA); len(js) != 1 || js[0].State != JobQueued || js[0].Trigger != rc.Seq || js[0].Project != repo {
		t.Fatalf("群主应只排一条接 C 回复的合回任务，等项目目录空出来：%+v", js)
	}

	// B 干完、项目目录空出来：群主在项目目录本身里接合回任务。
	env.fake.finish(sb.SessionID, "我这边也好了")
	sa := env.fake.awaitStart(t)
	if l := launched(env); l[len(l)-1].CWD != repo || l[len(l)-1].UseWorktree {
		t.Fatalf("合回任务在项目目录本身里做：%+v", l[len(l)-1])
	}
	mustContain(t, "A 的输入", lastPrompt(env, sa), "合回任务：C 在项目「shop」的独立工作树里干完了，改动在分支 "+sc.Worktree+" 上",
		"在项目目录（"+repo+"）里把这个分支合进当前分支", "有冲突就在群里说明")
	env.fake.finish(sa, "合好了")
	env.messages(g, 4)
	env.fake.noMoreStarts(t)

	// 下一轮 A 先占着项目目录：C 复用自己那棵工作树，不再开新会话；它干完时群主还在忙，合回任务排在后面。
	n := len(launched(env))
	env.send(g, "@A @C 去 shop 再改改")
	if starts = awaitStarts(t, env, 2); len(launched(env)) != n || !slices.Contains(starts, sa) || !slices.Contains(starts, sc.SessionID) {
		t.Fatalf("A 在项目目录里、C 复用自己的工作树：%v", starts)
	}
	env.fake.finish(sc.SessionID, "好了")
	env.messages(g, 6)
	env.fake.noMoreStarts(t)
	env.fake.finish(sa, "我也好了")
	if sid := env.fake.awaitStart(t); sid != sa {
		t.Fatalf("群主忙完后接着在项目目录里合回：%s", sid)
	}
	mustContain(t, "A 的输入", lastPrompt(env, sa), "合回任务：C 在项目「shop」")
	env.fake.finish(sa, "合好了")
	env.messages(g, 8)

	// 项目目录空着时直接在项目目录里干，干完不用合回。
	env.awaitIdle(g)
	env.send(g, "@C 去 shop 收个尾")
	sid := env.fake.awaitStart(t)
	if l := launched(env); sid == sc.SessionID || l[len(l)-1].CWD != repo || l[len(l)-1].UseWorktree {
		t.Fatalf("项目目录空着时应直接在项目目录里干：%s %+v", sid, l[len(l)-1])
	}
	env.fake.finish(sid, "收好了")
	if r := replyOf(env.messages(g, 10), idC); r.Worktree != "" {
		t.Fatalf("直接在项目目录里干的回复不带分支：%+v", r)
	}
	env.fake.noMoreStarts(t)
}

func TestGroupWithoutGitSharesProjectDirectory(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	dir := t.TempDir()
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": dir, "name": "notes"}}, "A", "B")
	if err := callRPC(t, env.h, "s1", RPCGroupUpdate, map[string]any{"id": g.ID, "concurrency": 3}, nil); err != nil {
		t.Fatal(err)
	}
	base := len(launched(env))
	env.send(g, "@A @B 去 notes 整理一下")
	starts := awaitStarts(t, env, 2)
	for _, l := range launched(env)[base:] {
		if l.UseWorktree || l.CWD != dir {
			t.Fatalf("不在 git 仓库里开不出工作树，照旧在项目目录里干：%+v", l)
		}
	}
	for _, sid := range starts {
		env.fake.finish(sid, "好")
	}
	for _, m := range env.messages(g, 3)[1:] {
		if m.Worktree != "" {
			t.Fatalf("没进工作树的回复不带分支：%+v", m)
		}
	}
	env.fake.noMoreStarts(t)
}

// TestGroupProjectSessionCarriesPartnerPermission 验证进项目干活时，开会话和每轮开轮都把拍档当时设的权限档位交给宿主：
// 拍档改了设置，开着的项目会话下一轮就带新的；跟随全局的给 full（拍档自己不加限制），改回跟随下一轮也带 full。
func TestGroupProjectSessionCarriesPartnerPermission(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	setPerm := func(perm string) {
		t.Helper()
		if err := callRPC(t, env.h, "s1", RPCUpdate, map[string]any{"id": env.bots["A"].ID, "permission": perm}, nil); err != nil {
			t.Fatal(err)
		}
	}
	setPerm(PermissionAuto)
	dir := t.TempDir()
	g := createGroupWith(t, env, "攻关", []map[string]any{{"dir": dir, "name": "notes"}}, "A", "B")
	if err := callRPC(t, env.h, "s1", RPCGroupUpdate, map[string]any{"id": g.ID, "concurrency": 3}, nil); err != nil {
		t.Fatal(err)
	}
	base := len(launched(env))
	env.send(g, "@A @B 去 notes 整理一下")
	for _, sid := range awaitStarts(t, env, 2) {
		env.fake.finish(sid, "好")
	}
	got := map[string]string{}
	for _, l := range launched(env)[base:] {
		got[l.Title] = l.PermissionMode
	}
	if len(got) != 2 || got["A · 攻关 · notes"] != PermissionAuto || got["B · 攻关 · notes"] != "inherit" {
		t.Fatalf("A 的项目会话应带上它设的档位，B 跟随全局给 inherit：%v", got)
	}

	// A 收紧成 ask：开着的项目会话下一轮开轮就带 ask；再改回跟随，下一轮带 inherit。
	for _, perm := range []string{PermissionAsk, PermissionFollow} {
		setPerm(perm)
		env.send(g, "@A 再看看")
		env.fake.finish(env.fake.awaitStart(t), "好")
	}
	seats := map[string]string{}
	for _, m := range env.reload(g.ID).Members {
		if seat, ok := m.seat(dir); ok {
			seats[m.BotID] = seat.SessionID
		}
	}
	env.fake.mu.Lock()
	aPerms, bPerms := slices.Clone(env.fake.perms[seats[env.bots["A"].ID]]), slices.Clone(env.fake.perms[seats[env.bots["B"].ID]])
	env.fake.mu.Unlock()
	if !slices.Equal(aPerms, []string{PermissionAuto, PermissionAsk, "inherit"}) || !slices.Equal(bPerms, []string{"inherit"}) {
		t.Fatalf("每轮应带拍档当时的档位：A=%q B=%q", aPerms, bPerms)
	}
}

// TestGroupSessionsShareApprovalScope 验证拍档的会话（自己目录里的和项目里的）开会话和每轮开轮都带上所在群的批准共享域：
// 同一个群的拍档共用批准过的网站，不同群互不相通；开轮也带，开会话时还没有这一项的老会话也能补上。
func TestGroupSessionsShareApprovalScope(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	base := len(launched(env))
	work := createGroupWith(t, env, "攻关", []map[string]any{{"dir": t.TempDir(), "name": "notes"}}, "A", "B")
	chat := createGroupWith(t, env, "闲聊", nil, "A", "B")
	env.send(work, "@A 去 notes 看看")
	inProject := env.fake.awaitStart(t)
	env.fake.finish(inProject, "好")
	env.send(chat, "@A 你好")
	atHome := env.fake.awaitStart(t)
	env.fake.finish(atHome, "你好")
	for _, l := range launched(env)[base:] {
		want := "bots:" + work.ID
		if strings.HasSuffix(l.Title, " · 闲聊") {
			want = "bots:" + chat.ID
		}
		if l.ApprovalScope != want {
			t.Fatalf("%s 开会话应带上所在群的批准共享域 %q，got=%q", l.Title, want, l.ApprovalScope)
		}
	}
	env.fake.mu.Lock()
	projectScopes, homeScopes := slices.Clone(env.fake.scopes[inProject]), slices.Clone(env.fake.scopes[atHome])
	env.fake.mu.Unlock()
	if !slices.Equal(projectScopes, []string{"bots:" + work.ID}) || !slices.Equal(homeScopes, []string{"bots:" + chat.ID}) {
		t.Fatalf("项目会话和自己目录里的会话开轮都应带上所在群的批准共享域：项目=%q 自己目录=%q", projectScopes, homeScopes)
	}
}
