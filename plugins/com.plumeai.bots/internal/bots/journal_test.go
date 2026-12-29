// journal_test.go 验证安排日志与重启后的收尾：退出时没回完的回复补记成被打断（写了一半的内容留下、可重试），
// 插件关闭途中宿主调用出的错不算回复失败，插件重启时还在回的成员接着等，判断到一半退出改由群主回复，重启后回复进度里的判断与撤掉的回复还在；
// 另含判断期间成员变动、只剩一个成员、群主看到的成员简介，以及安排日志本身的读写。
package bots

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// sharedKV 代替宿主的插件 KV，让重启前后的两个插件实例读写同一份记录。
type sharedKV struct {
	mu sync.Mutex
	m  map[string]json.RawMessage
}

func (kv *sharedKV) handle(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	var in struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(req.Payload, &in); err != nil || in.Key == "" {
		return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "kv operation requires key")
	}
	kv.mu.Lock()
	defer kv.mu.Unlock()
	var out any = map[string]bool{"ok": true}
	switch req.Action {
	case "get":
		v, ok := kv.m[in.Key]
		out = map[string]any{"found": ok, "value": v}
	case "set":
		kv.m[in.Key] = slices.Clone(in.Value)
	case "delete":
		delete(kv.m, in.Key)
	}
	raw, _ := json.Marshal(out)
	return pluginapi.CapabilityResult{Data: raw}, nil
}

// restart 模拟 Plume 退出再打开：旧实例关闭后进行中的回复不再写回，新实例沿用同一个根目录、记录和成员会话；
// between 在两者之间运行，用来模拟宿主在退出时打断成员会话一类的事。
func (e *groupEnv) restart(between func()) *groupEnv {
	e.t.Helper()
	e.h.Close()
	if between != nil {
		between()
	}
	return e.start()
}

func (e *groupEnv) update(g Group, patch map[string]any) {
	e.t.Helper()
	patch["id"] = g.ID
	if err := callRPC(e.t, e.h, "s1", RPCGroupUpdate, patch, nil); err != nil {
		e.t.Fatalf("update group: %v", err)
	}
}

func (e *groupEnv) retry(g Group, seq int64) {
	e.t.Helper()
	if err := callRPC(e.t, e.h, "s1", RPCGroupRetry, map[string]any{"id": g.ID, "seq": seq}, nil); err != nil {
		e.t.Fatalf("retry: %v", err)
	}
}

// waitState 等回复进度满足 ok 后返回。
func (e *groupEnv) waitState(g Group, ok func(StateResult) bool) StateResult {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := e.state(g)
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("等待回复进度超时，got=%+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// staysAt 在一小段时间里确认群消息一直是 n 条：重启后的收尾不该重复补记。
func (e *groupEnv) staysAt(g Group, n int) []GroupMessage {
	e.t.Helper()
	time.Sleep(200 * time.Millisecond)
	msgs := e.messages(g, 0)
	if len(msgs) != n {
		e.t.Fatalf("群消息应保持 %d 条，got=%+v", n, msgs)
	}
	return msgs
}

// replyOf 返回 botID 写回群里的最后一条消息。
func replyOf(msgs []GroupMessage, botID string) GroupMessage {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Author == botID {
			return msgs[i]
		}
	}
	return GroupMessage{}
}

// jobStates 把一轮里的回复按成员列成「成员→状态」，同一成员多次时取最后一次。
func jobStates(r Round) map[string]string {
	out := map[string]string{}
	for _, j := range r.Jobs {
		out[j.BotID] = j.State
	}
	return out
}

func TestRestartMarksUnfinishedRepliesInterrupted(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	g := env.createGroup("周会", "A", "B", "C")
	env.update(g, map[string]any{"concurrency": 1})
	user := env.send(g, "@A @B 看看这个方案").Message
	sidA := env.fake.awaitStart(t)
	if sidA != env.member(g, "A") {
		t.Fatalf("并发为 1 时先回复的是 A，got=%s", sidA)
	}
	// 退出时 A 写了一半，宿主把它这一轮记成被打断；B 还在排队。
	env = env.restart(func() { env.fake.end(sidA, "写了一半", stopInterrupted, "") })
	msgs := env.messages(g, 3)
	a, b := replyOf(msgs, env.bots["A"].ID), replyOf(msgs, env.bots["B"].ID)
	if a.Status != StatusFailed || a.Reason != FailInterrupted || a.Text != "写了一半" || a.ReplyTo != user.Seq || a.Round != user.Seq || a.By != AuthorUser {
		t.Fatalf("A 写了一半的内容应留下并说明被打断: %+v", a)
	}
	if b.Status != StatusFailed || b.Reason != FailInterrupted || b.Text != "" || b.ReplyTo != user.Seq || b.Round != user.Seq || b.By != AuthorUser {
		t.Fatalf("排队的 B 应记成被打断: %+v", b)
	}
	env.fake.noMoreStarts(t)
	st := env.waitState(g, func(st StateResult) bool { return !st.Active && len(st.Rounds) == 1 })
	if got := jobStates(st.Rounds[0]); len(got) != 2 || got[env.bots["A"].ID] != JobFailed || got[env.bots["B"].ID] != JobFailed {
		t.Fatalf("回复进度里 A、B 都应是没回复成功: %+v", st.Rounds[0].Jobs)
	}
	// 点重试，B 照常回复；再重启一次，什么都不该重复补记，也不该自己重跑。
	env.retry(g, b.Seq)
	sidB := env.fake.awaitStart(t)
	env.fake.finish(sidB, "我看过了")
	env.messages(g, 4)
	env = env.restart(nil)
	env.staysAt(g, 4)
	env.fake.noMoreStarts(t)
}

func TestRestartIgnoresErrorsWhileShuttingDown(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("周会", "A", "B")
	// 插件正在关闭、life 还没取消时，宿主调用都报 process_exited：这不是回复失败，不写回群里。
	env.fake.setDraining(true)
	env.send(g, "@A 写个周报")
	sidA := env.fake.awaitStart(t)
	env.staysAt(g, 1)
	// 重启后接着等还在回的 A，写回的是它的回复，不是「失败：process_exited」。
	env = env.restart(func() { env.fake.setDraining(false) })
	st := env.waitState(g, func(st StateResult) bool { return st.Active })
	if got := jobStates(st.Rounds[0]); got[env.bots["A"].ID] != JobRunning {
		t.Fatalf("回复进度里 A 应还在回复: %+v", st.Rounds[0].Jobs)
	}
	env.fake.finish(sidA, "周报写好了")
	if a := replyOf(env.messages(g, 2), env.bots["A"].ID); a.Status != "" || a.Text != "周报写好了" {
		t.Fatalf("A 的回复应照常写回: %+v", a)
	}
}

func TestExitingNeedsLifeToEnd(t *testing.T) {
	gone := pluginapi.NewError(pluginapi.CodeProcessExited, "plugin session is not ready")
	if exiting(context.Background(), errors.New("boom")) {
		t.Fatal("别的错误不算关闭")
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if !exiting(ended, nil) {
		t.Fatal("life 已取消就是在关闭")
	}
	life, stop := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, stop)
	if !exiting(life, gone) {
		t.Fatal("报 process_exited 后 life 随即取消，是在关闭")
	}
	start := time.Now()
	if exiting(context.Background(), gone) || time.Since(start) < exitGrace {
		t.Fatal("等满宽限 life 也没取消时照常算出错")
	}
}

func TestRestartWaitsForMemberStillReplying(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("周会", "A", "B")
	user := env.send(g, "@A 写个周报").Message
	sidA := env.fake.awaitStart(t)
	// 只是插件重启了，成员会话还在回：新实例接着等，不会再叫它一次。
	env = env.restart(nil)
	st := env.waitState(g, func(st StateResult) bool { return st.Active })
	if got := jobStates(st.Rounds[0]); got[env.bots["A"].ID] != JobRunning {
		t.Fatalf("回复进度里 A 应还在回复: %+v", st.Rounds[0].Jobs)
	}
	env.fake.finish(sidA, "周报写好了 @B 帮忙看看")
	sidB := env.fake.awaitStart(t)
	if sidB != env.member(g, "B") {
		t.Fatalf("接上的回复照常按 @ 接力，got=%s", sidB)
	}
	env.fake.finish(sidB, "看过了")
	msgs := env.messages(g, 3)
	if a := msgs[1]; a.Author != env.bots["A"].ID || a.Status != "" || a.Text != "周报写好了 @B 帮忙看看" || a.ReplyTo != user.Seq {
		t.Fatalf("A 回完后照常写回: %+v", a)
	}
	if b := msgs[2]; b.Author != env.bots["B"].ID || b.By != env.bots["A"].ID || b.Text != "看过了" {
		t.Fatalf("B 是被 A 叫来的: %+v", b)
	}
	env.fake.mu.Lock()
	prompts := len(env.fake.prompts[sidA])
	env.fake.mu.Unlock()
	if prompts != 1 {
		t.Fatalf("A 只应被叫一次，got=%d", prompts)
	}
	env = env.restart(nil)
	env.staysAt(g, 3)
}

func TestRestartWhileOwnerJudgesHandsMessageToOwner(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	asked := make(chan struct{}, 1)
	env.fake.judge = func(ctx context.Context, _ pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
		asked <- struct{}{}
		<-ctx.Done()
		return pluginsdk.ModelCompleteResult{}, ctx.Err()
	}
	g := env.createGroup("周会", "A", "B", "C")
	user := env.send(g, "大家怎么看").Message
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("等待群主开始判断超时")
	}
	env = env.restart(nil)
	msgs := env.messages(g, 2)
	owner := env.bots["A"].ID
	if a := msgs[1]; a.Author != owner || a.Status != StatusFailed || a.Reason != FailInterrupted || a.ReplyTo != user.Seq || a.Round != user.Seq {
		t.Fatalf("判断到一半退出，应记成群主的回复被打断: %+v", a)
	}
	r := env.lastRoute(g, RouteFailed)
	if r.Route.Owner != owner || r.Route.Error != RouteInterrupted || !slices.Equal(r.Route.Picked, []string{owner}) {
		t.Fatalf("判断应记成被打断、改由群主回复: %+v", r.Route)
	}
	env.fake.noMoreStarts(t)
	env.retry(g, msgs[1].Seq)
	if sid := env.fake.awaitStart(t); sid != env.member(g, "A") {
		t.Fatalf("重试由群主回复，got=%s", sid)
	}
	env.fake.finish(env.member(g, "A"), "我来说")
	env.messages(g, 3)
	env = env.restart(nil)
	env.staysAt(g, 3)
	if r := env.lastRoute(g, RouteFailed); r.Route.Error != RouteInterrupted || len(env.fake.judged) != 1 {
		t.Fatalf("再次重启后判断照样还原、也不重判: %+v judged=%d", r.Route, len(env.fake.judged))
	}
}

func TestRestartKeepsOwnerJudgmentAndStoppedReplies(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	env.fake.judge = answer(`{"pick":[2],"reason":"B 熟悉排期"}`)
	g := env.createGroup("周会", "A", "B", "C")
	env.update(g, map[string]any{"concurrency": 1})
	env.send(g, "下周的排期怎么定")
	env.fake.finish(env.fake.awaitStart(t), "我来排")
	env.messages(g, 2)
	env.send(g, "@所有人 说说进度")
	env.fake.awaitStart(t)
	if err := callRPC(t, env.h, "s1", RPCGroupStop, map[string]any{"id": g.ID}, nil); err != nil {
		t.Fatal(err)
	}
	env.messages(g, 4)
	before := env.waitState(g, func(st StateResult) bool { return !st.Active && len(st.Rounds) == 2 })
	env = env.restart(nil)
	env.staysAt(g, 4)
	after := env.state(g)
	if len(after.Rounds) != 2 || after.Active {
		t.Fatalf("重启后两轮都还在: %+v", after)
	}
	r1 := after.Rounds[0]
	if r1.Route == nil || r1.Route.State != RouteDone || r1.Route.Reason != "B 熟悉排期" || !slices.Equal(r1.Route.Picked, []string{env.bots["B"].ID}) {
		t.Fatalf("群主的判断应还原: %+v", r1.Route)
	}
	for i := range after.Rounds {
		if want, got := jobStates(before.Rounds[i]), jobStates(after.Rounds[i]); !maps(want, got) {
			t.Fatalf("第 %d 轮重启前后应一致：before=%v after=%v", i+1, want, got)
		}
	}
	r2 := after.Rounds[1]
	if got := jobStates(r2); len(got) != 3 || got[env.bots["B"].ID] != JobStopped || got[env.bots["C"].ID] != JobStopped {
		t.Fatalf("还没开始就被撤掉的 B、C 也要还原: %+v", r2.Jobs)
	}
	ids := map[int64]bool{}
	for _, j := range append(r1.Jobs, r2.Jobs...) {
		if ids[j.ID] || j.ID == 0 {
			t.Fatalf("回复 ID 应唯一且非零: %+v", append(r1.Jobs, r2.Jobs...))
		}
		ids[j.ID] = true
		if j.ReplySeq == 0 && (j.ID > -planJobIDBase || j.SessionID == "") {
			t.Fatalf("撤掉的回复 ID 应落在消息序号之外，并带上成员会话: %+v", j)
		}
	}
}

func maps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestJudgingFollowsMemberChanges(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	release := make(chan struct{})
	reply := pluginsdk.ModelCompleteResult{Text: `{"pick":[3],"reason":"C 最熟"}`}
	var fail error
	env.fake.judge = func(ctx context.Context, _ pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return reply, fail
	}
	g := env.createGroup("周会", "A", "B", "C")
	judged := func(n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			env.fake.mu.Lock()
			got := len(env.fake.judged)
			env.fake.mu.Unlock()
			if got >= n {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("等待第 %d 次判断超时", n)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	// 判断期间被选中的 C 退群了：交给群主 A。
	env.send(g, "这个谁来")
	judged(1)
	env.update(g, map[string]any{"members": []string{env.bots["A"].ID, env.bots["B"].ID}})
	close(release)
	r := env.lastRoute(g, RouteFailed)
	if r.Route.Error != "" || !slices.Equal(r.Route.Picked, []string{env.bots["A"].ID}) {
		t.Fatalf("选中的人已不在群里，应交给群主: %+v", r.Route)
	}
	env.fake.finish(env.fake.awaitStart(t), "我来")
	env.messages(g, 2)
	// 判断出错时群主已换成 B：交给现在的群主。
	env.fake.mu.Lock()
	release, fail = make(chan struct{}), errors.New("model down")
	env.fake.mu.Unlock()
	env.send(g, "再问一次")
	judged(2)
	env.update(g, map[string]any{"owner": env.bots["B"].ID})
	env.fake.mu.Lock()
	close(release)
	env.fake.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := env.state(g)
		if rt := st.Rounds[len(st.Rounds)-1].Route; rt != nil && rt.State == RouteFailed {
			if rt.Owner != env.bots["A"].ID || !strings.Contains(rt.Error, "model down") || !slices.Equal(rt.Picked, []string{env.bots["B"].ID}) {
				t.Fatalf("判断出错应交给现在的群主 B: %+v", rt)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待判断结束超时: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sid := env.fake.awaitStart(t); sid != env.member(g, "B") {
		t.Fatalf("应由现在的群主 B 回复，got=%s", sid)
	}
}

func TestLastMemberRepliesWithoutJudging(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("周会", "A", "B")
	if err := callRPC(t, env.h, "s1", RPCDelete, map[string]any{"id": env.bots["B"].ID}, nil); err != nil {
		t.Fatal(err)
	}
	var preview struct{ Recipients []string }
	if err := callRPC(t, env.h, "s1", RPCGroupRoute, map[string]any{"id": g.ID, "text": "在吗"}, &preview); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(preview.Recipients, []string{env.bots["A"].ID}) {
		t.Fatalf("只剩 A 时提示行应直接写 A 回复，got=%v", preview.Recipients)
	}
	if res := env.send(g, "在吗"); !slices.Equal(res.Recipients, []string{env.bots["A"].ID}) {
		t.Fatalf("只剩一个成员时直接由它回复，got=%v", res.Recipients)
	}
	if sid := env.fake.awaitStart(t); sid != env.member(g, "A") {
		t.Fatalf("应由 A 回复，got=%s", sid)
	}
	st := env.state(g)
	if len(env.fake.judged) != 0 || st.Rounds[len(st.Rounds)-1].Route != nil {
		t.Fatalf("只剩一个成员不用判断: judged=%d route=%+v", len(env.fake.judged), st.Rounds[len(st.Rounds)-1].Route)
	}
}

func TestOwnerSeesMemberGistAndSkills(t *testing.T) {
	cases := []struct {
		bot    Bot
		skills []string
		en     bool
		want   string
	}{
		{Bot{Description: " 擅长\n排期 ", Instructions: "别用这段"}, nil, false, "擅长 排期"},
		{Bot{Instructions: "# 角色\n\n- 你是资深前端工程师\n> 擅长 React"}, nil, false, "角色 你是资深前端工程师 擅长 React"},
		{Bot{Instructions: "# 角色\n- 你是前端"}, []string{"周报", "代码评审"}, false, "角色 你是前端（技能：周报、代码评审）"},
		{Bot{}, []string{"weekly"}, false, "技能：weekly"},
		{Bot{Description: "Plans sprints"}, []string{"weekly", "review"}, true, "Plans sprints (skills: weekly, review)"},
		{Bot{}, []string{"weekly"}, true, "skills: weekly"},
		{Bot{}, nil, false, ""},
	}
	for _, c := range cases {
		if got := botAbout(c.bot, c.skills, c.en); got != c.want {
			t.Errorf("botAbout(%+v, %v)=%q，want %q", c.bot, c.skills, got, c.want)
		}
	}
	long := strings.Repeat("长", routeAboutRunes) + "\n后面不要"
	if got := botAbout(Bot{Instructions: long}, nil, false); got != strings.Repeat("长", routeAboutRunes) {
		t.Fatalf("简介不超过 %d 个字: %q", routeAboutRunes, got)
	}
	// 成员开着的技能会进到给群主的判断请求里，关掉的不会。
	env := newGroupEnv(t, "A", "B")
	env.skills(RPCSkillSave, map[string]any{"id": env.bots["B"].ID, "name": "weekly", "description": "周报", "content": "1. 收集"})
	env.skills(RPCSkillSave, map[string]any{"id": env.bots["B"].ID, "name": "draft", "description": "草稿", "content": "1. 写"})
	env.skills(RPCSkillSet, map[string]any{"id": env.bots["B"].ID, "name": "draft", "enabled": false})
	env.fake.judge = answer(`{"pick":[2]}`)
	g := env.createGroup("周会", "A", "B")
	env.send(g, "帮忙写周报")
	env.fake.awaitStart(t)
	env.fake.mu.Lock()
	body := env.fake.judged[0].Messages[0].Content
	env.fake.mu.Unlock()
	if !strings.Contains(body, "2. B：技能：weekly\n") || strings.Contains(body, "draft") {
		t.Fatalf("判断请求应带上 B 开着的技能: %q", body)
	}
}

func TestPlanSkipsTornLinesAndKeepsStoppedIDs(t *testing.T) {
	root := t.TempDir()
	open := func(run string) *botsPlugin {
		return &botsPlugin{homeRoot: root, run: run, logSeq: map[string]int64{}, plans: map[string]*groupPlan{}}
	}
	const gid = "g000000000001"
	p := open("r1")
	p.writePlan(gid, planEntry{Round: 1, At: 1, Job: &planJob{Step: JobStopped, Attempt: "x", Bot: "b1", Trigger: 1}})
	f, err := os.OpenFile(filepath.Join(root, planRel(gid)), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"run":"r1","round":2,"job":{"st`) // 写到一半断电
	_ = f.Close()
	p = open("r2")
	p.writePlan(gid,
		planEntry{Round: 2, At: 2, Route: &RouteInfo{Owner: "b1", State: RouteDone, Picked: []string{"b2"}}},
		planEntry{Round: 2, At: 3, Job: &planJob{Step: JobStopped, Attempt: "y", Bot: "b2", Trigger: 2}},
	)
	// 行序不可靠：后读到的「判断中」不覆盖已经结束的判断。
	p.writePlan(gid, planEntry{Round: 2, At: 4, Route: &RouteInfo{Owner: "b1", State: RouteJudging}})
	entries, err := p.readPlan(gid)
	if err != nil || len(entries) != 4 || entries[0].Run != "r1" || entries[1].Run != "r2" {
		t.Fatalf("写坏的一行应跳过，后写的行单独成行: %+v err=%v", entries, err)
	}
	live, fresh := p.roundPlans(gid, 0), open("r3").roundPlans(gid, 0)
	for _, got := range []map[int64]roundPlan{live, fresh} {
		if len(got[1].stopped) != 1 || got[1].stopped[0].ID != -(planJobIDBase+1) || got[2].stopped[0].ID != -(planJobIDBase+2) {
			t.Fatalf("撤掉的回复按出现顺序编 ID，重读后不变: %+v", got)
		}
		if got[2].route == nil || got[2].route.State != RouteDone {
			t.Fatalf("判断以结束的状态为准: %+v", got[2].route)
		}
	}
	if got := p.roundPlans(gid, 2); len(got) != 1 {
		t.Fatalf("只取序号不小于 from 的轮次: %+v", got)
	}
	p.removeLog(gid)
	// 删群时正在回的成员晚一步回完：消息和收尾都不该把文件建回来。
	_, err = p.appendLog(gid, GroupMessage{Author: "b1", Text: "晚到的回复"})
	p.writePlan(gid, planEntry{Round: 2, At: 5, Job: &planJob{Step: JobDone, Attempt: "y", Bot: "b2", Trigger: 2}})
	for _, rel := range []string{planRel(gid), logRel(gid)} {
		if _, serr := os.Stat(filepath.Join(root, rel)); !errors.Is(serr, os.ErrNotExist) {
			t.Fatalf("删群后 %s 不应再存在，stat=%v", rel, serr)
		}
	}
	if !errors.Is(err, errGroupGone) {
		t.Fatalf("删群后的写入应被拒绝，err=%v", err)
	}
}
