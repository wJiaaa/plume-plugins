// groups_test.go 验证群聊：@ 解析与路由、消息文件、成员输入、群组增删改，以及回复调度、接力上限与停止。
package bots

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

func TestFindMentionsRules(t *testing.T) {
	targets := []mentionTarget{
		{ID: "fox", Name: "小狐"}, {ID: "foxx", Name: "小狐狸"}, {ID: "bob", Name: "Bob"},
		{ID: ReplyEveryone, Name: "所有人"}, {ID: ReplyEveryone, Name: "all"},
	}
	cases := []struct {
		text     string
		want     []string
		everyone bool
	}{
		{"@小狐狸你看看", []string{"foxx"}, false},
		{"@小狐 和 @Bob 看看，再 @小狐", []string{"fox", "bob"}, false},
		{"@bob, @Bobby", []string{"bob"}, false},
		{"mail me at a@bob.com", nil, false},
		{"请@小狐看看，再让@Bob来", []string{"fox", "bob"}, false},
		{"`@Bob` 和\n```\n@小狐\n```\n都不算", nil, false},
		{"> @Bob 说过\n正文", nil, false},
		{"他说“@Bob 来”，「@小狐」也不算", nil, false},
		{"＠所有人 开会", nil, true},
		{"@ALL 看看", nil, true},
		{"没有提及", nil, false},
	}
	for _, c := range cases {
		got, everyone := findMentions(c.text, targets)
		if !slices.Equal(got, c.want) || everyone != c.everyone {
			t.Errorf("findMentions(%q)=%v,%v want %v,%v", c.text, got, everyone, c.want, c.everyone)
		}
	}
}

func TestRecipientsFollowMentionsOrGoToOwner(t *testing.T) {
	bots := []Bot{{ID: "ba", Name: "A"}, {ID: "bb", Name: "B"}}
	g := Group{Members: []GroupMember{{BotID: "ba"}, {BotID: "bb"}}}
	if got := userRecipients(g, bots, "随便说说"); len(got) != 0 {
		t.Fatalf("没 @ 人时交给群主判断，不直接排人，got=%v", got)
	}
	if got := g.owner(); got != "ba" {
		t.Fatalf("没设过群主的群由第一个成员当，got=%q", got)
	}
	g.Owner = "bb"
	if got := g.owner(); got != "bb" {
		t.Fatalf("群主应为 B，got=%q", got)
	}
	g.Owner = "gone"
	if got := g.owner(); got != "ba" {
		t.Fatalf("群主已不在群里时由最早入群的成员接任，got=%q", got)
	}
	if got := userRecipients(g, bots, "@A 你来"); !slices.Equal(got, []string{"ba"}) {
		t.Fatalf("有 @ 时以 @ 为准，got=%v", got)
	}
	if got := userRecipients(g, bots, "@所有人"); !slices.Equal(got, []string{"ba", "bb"}) {
		t.Fatalf("@所有人应全员回复，got=%v", got)
	}
	if got := relayTargets(g, bots, "ba", "@A @B @所有人"); !slices.Equal(got, []string{"bb"}) {
		t.Fatalf("接力不能叫醒自己，@所有人不叫醒任何人，got=%v", got)
	}
}

func TestTimelineSkipsTornLineAndKeepsSequence(t *testing.T) {
	root := t.TempDir()
	p := &botsPlugin{homeRoot: root, logSeq: map[string]int64{}}
	gid := "g0123456789ab"
	for i := 1; i <= 2; i++ {
		m, err := p.appendLog(gid, GroupMessage{Author: AuthorUser, Text: fmt.Sprintf(" 第%d条\r\n", i)})
		if err != nil || m.Seq != int64(i) {
			t.Fatalf("append #%d: seq=%d err=%v", i, m.Seq, err)
		}
	}
	path := filepath.Join(root, groupsDirName, gid+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"seq":3,"author":"us`)
	_ = f.Close()
	p.logSeq = map[string]int64{} // 模拟重启后按文件续号
	m, err := p.appendLog(gid, GroupMessage{Author: AuthorUser, Text: "第3条"})
	if err != nil || m.Seq != 3 {
		t.Fatalf("断行之后应从合法最大序号续上: seq=%d err=%v", m.Seq, err)
	}
	msgs, err := p.readLog(gid, 1, 0)
	if err != nil || len(msgs) != 2 || msgs[0].Text != "第2条" || msgs[1].Seq != 3 {
		t.Fatalf("readLog(after=1)=%+v err=%v", msgs, err)
	}
	if _, err := p.appendLog("../evil", GroupMessage{Text: "x"}); err == nil {
		t.Fatal("非法群组 ID 必须拒绝")
	}
	p.removeLog(gid)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("删除群后消息文件应删除: %v", err)
	}
}

func TestTurnInputSignsHistoryAndKeepsRecentPart(t *testing.T) {
	bots := []Bot{{ID: "ba", Name: "A"}, {ID: "bb", Name: "B"}}
	in := turnInput{
		group:   Group{Name: "周会", Members: []GroupMember{{BotID: "ba"}, {BotID: "bb"}}},
		self:    bots[0],
		bots:    bots,
		trigger: GroupMessage{Author: "bb", Text: "@A 你来总结"},
	}
	for i := 0; i < maxContextMessages+5; i++ {
		in.history = append(in.history, GroupMessage{Author: AuthorUser, Text: fmt.Sprintf("消息%d", i)})
	}
	out := in.render()
	for _, want := range []string{"[群聊「周会」] 你是「A」", "其他成员：B，还有用户", "（更早的 5 条已省略）", "【用户】消息34", "现在请回复这条消息：\n【B】@A 你来总结"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输入缺少 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "【用户】消息4\n") {
		t.Fatalf("超出条数上限的旧消息不应出现:\n%s", out)
	}
	in.locale, in.history = "en", nil
	if out := in.render(); !strings.Contains(out, "Reply to this message now:\n【B】@A") || strings.Contains(out, "New messages") {
		t.Fatalf("英文输入异常:\n%s", out)
	}
}

// fakeMembers 模拟宿主的成员会话：启动后进入运行，测试调用 finish 交卷或经 stop 打断。
type fakeMembers struct {
	mu       sync.Mutex
	next     int
	launches []pluginapi.SubsessionLaunchRequest
	prompts  map[string][]string
	perms    map[string][]string // 每个会话每次开轮带的权限档位
	changed  map[string][]string // 每个会话最近一轮宿主记下的改动文件，开轮时清空
	scopes   map[string][]string // 每个会话每次开轮带的批准共享域
	models   map[string]string
	count    map[string]int
	text     map[string]string
	running  map[string]bool
	idle     map[string]chan struct{}
	stops    []string
	archived []string
	started  chan string
	// ends 记着每个会话最近一轮怎么结束的：原因与错误原文，跟宿主汇报里的一样。
	ends map[string][2]string
	// judge 回答群主的判断请求，judged 记下收到过的请求；judge 为空时回一句选不出人的话。
	judge  func(context.Context, pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error)
	judged []pluginsdk.ModelCompleteRequest
	// draining 模拟插件正在关闭、life 还没取消的那一段：对已开始回复的会话，汇报和等待都报 process_exited。
	draining bool
}

func (f *fakeMembers) setDraining(on bool) {
	f.mu.Lock()
	f.draining = on
	f.mu.Unlock()
}

// complete 代替宿主的模型补全，只有群主判断会用到。
func (f *fakeMembers) complete(ctx context.Context, req pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
	f.mu.Lock()
	f.judged = append(f.judged, req)
	judge := f.judge
	f.mu.Unlock()
	if judge == nil {
		return pluginsdk.ModelCompleteResult{Text: "都可以"}, nil
	}
	return judge(ctx, req)
}

func newFakeMembers() *fakeMembers {
	return &fakeMembers{
		prompts: map[string][]string{}, perms: map[string][]string{}, changed: map[string][]string{}, scopes: map[string][]string{}, models: map[string]string{}, count: map[string]int{}, text: map[string]string{},
		running: map[string]bool{}, idle: map[string]chan struct{}{}, started: make(chan string, 32),
		ends: map[string][2]string{},
	}
}

func (f *fakeMembers) subsession(ctx context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	var in struct {
		SessionID      string `json:"sessionId"`
		Prompt         string `json:"prompt"`
		Model          string `json:"model"`
		CWD            string `json:"cwd"`
		PermissionMode string `json:"permissionMode"`
		ApprovalScope  string `json:"approvalScope"`
	}
	_ = json.Unmarshal(req.Payload, &in)
	f.mu.Lock()
	if f.draining && f.running[in.SessionID] && (req.Action == "report" || req.Action == "wait") {
		f.mu.Unlock()
		return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodeProcessExited, "plugin session is not ready")
	}
	var out any
	switch req.Action {
	case "launch":
		var full pluginapi.SubsessionLaunchRequest
		_ = json.Unmarshal(req.Payload, &full)
		f.launches = append(f.launches, full)
		f.next++
		res := pluginapi.SubsessionLaunchResponse{OK: true, SessionID: fmt.Sprintf("sess-%d", f.next), CWD: in.CWD}
		if full.UseWorktree {
			res.WorktreeBranch = "plume/session-" + res.SessionID
		}
		out = res
	case "start":
		f.prompts[in.SessionID] = append(f.prompts[in.SessionID], in.Prompt)
		f.perms[in.SessionID] = append(f.perms[in.SessionID], in.PermissionMode)
		f.scopes[in.SessionID] = append(f.scopes[in.SessionID], in.ApprovalScope)
		f.models[in.SessionID] = in.Model
		delete(f.changed, in.SessionID)
		f.count[in.SessionID]++
		f.running[in.SessionID] = true
		f.idle[in.SessionID] = make(chan struct{})
		f.started <- in.SessionID
		out = pluginapi.SubsessionStartResponse{OK: true, SessionID: in.SessionID}
	case "report":
		status := "idle"
		if f.running[in.SessionID] {
			status = "running"
		}
		end := f.ends[in.SessionID]
		rep, _ := json.Marshal(map[string]any{
			"status": status, "messageCount": f.count[in.SessionID], "stopReason": end[0], "stopError": end[1],
		})
		out = pluginapi.SubsessionReportResponse{SessionID: in.SessionID, ResultText: f.text[in.SessionID], Report: rep, ChangedFiles: f.changed[in.SessionID]}
	case "wait":
		ch := f.idle[in.SessionID]
		f.mu.Unlock()
		if ch != nil {
			select {
			case <-ch:
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
		raw, _ := json.Marshal(pluginapi.SubsessionWaitResponse{SessionID: in.SessionID})
		return pluginapi.CapabilityResult{Data: raw}, nil
	}
	f.mu.Unlock()
	raw, _ := json.Marshal(out)
	return pluginapi.CapabilityResult{Data: raw}, nil
}

func (f *fakeMembers) write(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch req.Action {
	case "stop":
		f.stops = append(f.stops, req.SessionID)
		f.endLocked(req.SessionID, "", "aborted", "")
	case "archive":
		f.archived = append(f.archived, req.SessionID)
	}
	return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
}

// finish 让成员这一轮正常结束；text 为空表示这一轮没写出回复。
func (f *fakeMembers) finish(sid, text string) {
	f.end(sid, text, "done", "")
}

// finishChanged 让成员答完这一轮，并像宿主那样记下这一轮改动的文件。
func (f *fakeMembers) finishChanged(sid, text string, files ...string) {
	f.mu.Lock()
	f.changed[sid] = files
	f.mu.Unlock()
	f.finish(sid, text)
}

// end 让成员这一轮按 reason 结束，text 是结束前写出的部分。
func (f *fakeMembers) end(sid, text, reason, errText string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endLocked(sid, text, reason, errText)
}

func (f *fakeMembers) endLocked(sid, text, reason, errText string) {
	if !f.running[sid] {
		return
	}
	if text != "" {
		f.count[sid]++
		f.text[sid] = text
	}
	f.ends[sid] = [2]string{reason, errText}
	f.running[sid] = false
	close(f.idle[sid])
}

func (f *fakeMembers) awaitStart(t *testing.T) string {
	t.Helper()
	select {
	case sid := <-f.started:
		return sid
	case <-time.After(5 * time.Second):
		t.Fatal("等待成员开始回复超时")
		return ""
	}
}

func (f *fakeMembers) noMoreStarts(t *testing.T) {
	t.Helper()
	select {
	case sid := <-f.started:
		t.Fatalf("不应再有成员开始回复，got=%s", sid)
	case <-time.After(150 * time.Millisecond):
	}
}

type groupEnv struct {
	t    *testing.T
	h    *plugintest.Harness
	fake *fakeMembers
	kv   *sharedKV
	bots map[string]Bot
	root string
}

// groupHomeDir 返回拍档根目录。插件关闭后最后一轮回复可能还在落盘，清目录时等它写完再删，免得偶发「目录非空」。
func groupHomeDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "plume-bots-group-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		deadline := time.Now().Add(3 * time.Second)
		for {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("清理拍档根目录失败：%v", err)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	return dir
}

func newGroupEnv(t *testing.T, names ...string) *groupEnv {
	t.Helper()
	seed := &groupEnv{t: t, fake: newFakeMembers(), kv: &sharedKV{m: map[string]json.RawMessage{}}, bots: map[string]Bot{}, root: groupHomeDir(t)}
	env := seed.start()
	for _, n := range names {
		var res struct{ Bot Bot }
		if err := callRPC(t, env.h, "s1", RPCCreate, map[string]any{"name": n, "avatar": "fox", "model": "model-" + n}, &res); err != nil {
			t.Fatalf("create bot %s: %v", n, err)
		}
		env.bots[n] = res.Bot
	}
	return env
}

// start 用 e 的拍档根目录、记录和成员会话起一个插件实例。
func (e *groupEnv) start() *groupEnv {
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID}, Options{HomeRoot: e.root})
	next := *e
	next.h = plugintest.New(e.t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, e.fake.subsession),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsWrite, e.fake.write),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreRead, e.kv.handle),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreWrite, e.kv.handle),
		plugintest.WithModelCompleteHandler(e.fake.complete),
	)
	return &next
}

func (e *groupEnv) createGroup(name string, members ...string) Group {
	e.t.Helper()
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, e.bots[m].ID)
	}
	var res struct{ Group Group }
	if err := callRPC(e.t, e.h, "s1", RPCGroupCreate, map[string]any{"name": name, "members": ids}, &res); err != nil {
		e.t.Fatalf("create group: %v", err)
	}
	return res.Group
}

func (e *groupEnv) send(g Group, text string) SendResult {
	e.t.Helper()
	var res SendResult
	if err := callRPC(e.t, e.h, "s1", RPCGroupSend, map[string]any{"id": g.ID, "text": text}, &res); err != nil {
		e.t.Fatalf("send: %v", err)
	}
	return res
}

func (e *groupEnv) member(g Group, name string) string {
	m, _ := g.member(e.bots[name].ID)
	return m.SessionID
}

// messages 等到群里至少有 n 条消息后返回全部消息。
func (e *groupEnv) messages(g Group, n int) []GroupMessage {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var res struct{ Messages []GroupMessage }
		if err := callRPC(e.t, e.h, "s1", RPCGroupMessages, map[string]any{"id": g.ID}, &res); err != nil {
			e.t.Fatalf("messages: %v", err)
		}
		if len(res.Messages) >= n || time.Now().After(deadline) {
			if len(res.Messages) < n {
				e.t.Fatalf("等待 %d 条群消息超时，got=%+v", n, res.Messages)
			}
			return res.Messages
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *groupEnv) state(g Group) StateResult {
	e.t.Helper()
	var res StateResult
	if err := callRPC(e.t, e.h, "s1", RPCGroupState, map[string]any{"id": g.ID}, &res); err != nil {
		e.t.Fatalf("state: %v", err)
	}
	return res
}

// awaitIdle 等群里这一轮彻底收尾：消息先可见，运行状态稍后才清掉，紧接着编辑或重试会被当成「还在进行」。
func (e *groupEnv) awaitIdle(g Group) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for e.state(g).Active {
		if time.Now().After(deadline) {
			e.t.Fatal("群里这一轮迟迟没有收尾")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestGroupCreateNeedsTwoMembersAndLaunchesMemberSessions(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	err := callRPC(t, env.h, "s1", RPCGroupCreate, map[string]any{"name": "x", "members": []string{env.bots["A"].ID}}, nil)
	if errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("一个成员不能建群，err=%v", err)
	}
	bad := map[string]any{"name": "x", "members": []string{env.bots["A"].ID, env.bots["B"].ID}, "owner": "b000000000000"}
	if err := callRPC(t, env.h, "s1", RPCGroupCreate, bad, nil); errCode(err) != pluginapi.CodeInvalidArgument || len(env.fake.launches) != 2 {
		t.Fatalf("群主不在群里应拒绝且不建会话，err=%v launches=%d", err, len(env.fake.launches))
	}
	g := env.createGroup(" 周会\n ", "A", "B")
	if g.Name != "周会" || len(g.Members) != 2 || g.concurrency() != defaultConcurrency || g.Owner != env.bots["A"].ID {
		t.Fatalf("群记录异常: %+v", g)
	}
	launches := env.fake.launches[2:] // 前两次是私聊会话
	if len(launches) != 2 || launches[0].Title != "A · 周会" || launches[0].Owner != SessionOwnerID ||
		launches[0].Model != "model-A" || !strings.HasSuffix(launches[0].CWD, env.bots["A"].ID) {
		t.Fatalf("成员会话应在各自目录、用拍档自己的模型: %+v", launches)
	}
	var list struct{ Groups []Group }
	if err := callRPC(t, env.h, "s1", RPCGroupList, struct{}{}, &list); err != nil || len(list.Groups) != 1 {
		t.Fatalf("list=%+v err=%v", list, err)
	}
}

func TestGroupRepliesUseEachAgentsOwnModel(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("周会", "A", "B")
	env.send(g, "@A 看看")
	sa := env.fake.awaitStart(t)
	env.fake.finish(sa, "好了，@B 接着")
	sb := env.fake.awaitStart(t)
	env.fake.finish(sb, "收到")
	env.messages(g, 3)
	env.fake.mu.Lock()
	gotA, gotB := env.fake.models[sa], env.fake.models[sb]
	env.fake.mu.Unlock()
	if gotA != "model-A" || gotB != "model-B" {
		t.Fatalf("群里回复应用各自的模型，接力也一样: A=%q B=%q", gotA, gotB)
	}
	if err := callRPC(t, env.h, "s1", RPCUpdate, map[string]any{"id": env.bots["A"].ID, "model": "model-A2"}, nil); err != nil {
		t.Fatal(err)
	}
	env.send(g, "@A 再看看")
	sa = env.fake.awaitStart(t)
	env.fake.mu.Lock()
	gotA = env.fake.models[sa]
	env.fake.mu.Unlock()
	if gotA != "model-A2" {
		t.Fatalf("配置里换了模型，下一轮应用新模型: %q", gotA)
	}
	env.fake.finish(sa, "好")
	env.messages(g, 5)
}

func TestGroupSendRepliesThenRelays(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("周会", "A", "B")
	res := env.send(g, "@A 先看看")
	if !slices.Equal(res.Recipients, []string{env.bots["A"].ID}) {
		t.Fatalf("recipients=%v", res.Recipients)
	}
	sa := env.fake.awaitStart(t)
	if sa != env.member(g, "A") {
		t.Fatalf("应先唤起 A 的成员会话，got=%s", sa)
	}
	env.fake.mu.Lock()
	prompt := env.fake.prompts[sa][0]
	env.fake.mu.Unlock()
	if !strings.Contains(prompt, "现在请回复这条消息：\n【用户】@A 先看看") {
		t.Fatalf("成员输入缺少触发消息:\n%s", prompt)
	}
	env.fake.finish(sa, "看完了，@B 你来补充")
	sb := env.fake.awaitStart(t)
	if sb != env.member(g, "B") {
		t.Fatalf("A 的回复 @B 应接力唤起 B，got=%s", sb)
	}
	env.fake.mu.Lock()
	prompt = env.fake.prompts[sb][0]
	env.fake.mu.Unlock()
	if !strings.Contains(prompt, "【用户】@A 先看看") || !strings.Contains(prompt, "【A】看完了，@B 你来补充") {
		t.Fatalf("B 的输入应带上之前的群聊记录:\n%s", prompt)
	}
	env.fake.finish(sb, "补充完毕")
	msgs := env.messages(g, 3)
	if msgs[1].Author != env.bots["A"].ID || msgs[1].By != AuthorUser || msgs[1].Round != msgs[0].Seq ||
		msgs[2].Author != env.bots["B"].ID || msgs[2].By != env.bots["A"].ID || msgs[2].ReplyTo != msgs[1].Seq {
		t.Fatalf("群消息异常: %+v", msgs)
	}
	st := env.state(g)
	if len(st.Rounds) != 1 || len(st.Rounds[0].Jobs) != 2 || st.Rounds[0].Goal != "@A 先看看" {
		t.Fatalf("执行流程应记录一轮两个回复: %+v", st)
	}
	deadline := time.Now().Add(2 * time.Second)
	for env.state(g).Active && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if env.state(g).Active {
		t.Fatal("全部回复结束后这一轮不应再是进行中")
	}
	var list struct{ Groups []Group }
	_ = callRPC(t, env.h, "s1", RPCGroupList, struct{}{}, &list)
	if got := list.Groups[0]; got.LastSeq != 3 || got.LastAuthor != env.bots["B"].ID || got.LastText != "补充完毕" {
		t.Fatalf("群记录应记下最新一条: %+v", got)
	}
}

func TestRelayLimitsAndNoReplyMeansFailed(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("接力", "A", "B")
	env.send(g, "@A 开始")
	// A→B→A→B 共 3 次接力后停止；每个成员一轮最多被叫醒 2 次。
	sa := env.fake.awaitStart(t)
	env.fake.finish(sa, "@B 到你")
	sb := env.fake.awaitStart(t)
	env.fake.finish(sb, "@A 到你")
	sa2 := env.fake.awaitStart(t)
	if sa2 != sa {
		t.Fatalf("第二次应叫醒 A，got=%s", sa2)
	}
	env.fake.finish(sa2, "@B 又到你")
	sb2 := env.fake.awaitStart(t)
	env.fake.finish(sb2, "@A 再到你")
	env.fake.noMoreStarts(t)
	msgs := env.messages(g, 5)
	if len(msgs) != 5 {
		t.Fatalf("应有 1 条用户消息加 4 条回复: %+v", msgs)
	}

	env.send(g, "@B 这次别说话")
	sb3 := env.fake.awaitStart(t)
	env.fake.finish(sb3, "")
	msgs = env.messages(g, 7)
	if last := msgs[len(msgs)-1]; last.Status != StatusFailed || last.Text != "" || last.Reason != FailNoReply {
		t.Fatalf("没有新回复时应记为失败并说明原因: %+v", last)
	}
}

func TestFailedReplyKeepsReasonAndRetryAsksAgain(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("重试", "A", "B")
	env.send(g, "@A 开始")
	sa := env.fake.awaitStart(t)
	env.fake.end(sa, "", "error", "429 Too Many Requests")
	msgs := env.messages(g, 2)
	miss := msgs[1]
	if miss.Status != StatusFailed || miss.Reason != FailError || miss.Error != "429 Too Many Requests" {
		t.Fatalf("出错时应记下原因与原文: %+v", miss)
	}
	retry := func(seq int64) error {
		return callRPC(t, env.h, "s1", RPCGroupRetry, map[string]any{"id": g.ID, "seq": seq}, nil)
	}
	if err := retry(msgs[0].Seq); err == nil {
		t.Fatal("用户消息不能重试")
	}
	if err := retry(miss.Seq); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if again := env.fake.awaitStart(t); again != sa {
		t.Fatalf("应叫同一个成员再回复，got=%s", again)
	}
	env.fake.mu.Lock()
	prompt := env.fake.prompts[sa][len(env.fake.prompts[sa])-1]
	env.fake.mu.Unlock()
	if !strings.Contains(prompt, "开始") {
		t.Fatalf("重试时应把原来那条消息再发给它: %q", prompt)
	}
	if err := retry(miss.Seq); err != nil {
		t.Fatalf("回复进行中再点重试不应报错: %v", err)
	}
	env.fake.noMoreStarts(t)
	env.fake.finish(sa, "好的，开始")
	msgs = env.messages(g, 3)
	if last := msgs[2]; last.Status != "" || last.Text != "好的，开始" || last.ReplyTo != miss.ReplyTo || last.Round != miss.Round {
		t.Fatalf("重试的回复应针对同一条消息: %+v", last)
	}
	if err := retry(miss.Seq); err != nil {
		t.Fatalf("已经回过再点重试不应报错: %v", err)
	}
	env.fake.noMoreStarts(t)
	if jobs := env.state(g).Rounds[0].Jobs; len(jobs) != 2 || jobs[1].State != JobDone {
		t.Fatalf("这一轮应留下失败与重试成功两次回复: %+v", jobs)
	}
}

func TestPartialReplyBeforeStepLimitIsKeptAsFailed(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("步数", "A", "B")
	env.send(g, "@A 做个大活")
	sa := env.fake.awaitStart(t)
	env.fake.end(sa, "做了一半", "max_turns", "")
	msgs := env.messages(g, 2)
	if last := msgs[1]; last.Status != StatusFailed || last.Reason != FailMaxTurns || last.Text != "做了一半" {
		t.Fatalf("步数用完时应留下写出的部分并说明原因: %+v", last)
	}
}

func TestConcurrencyQueueAndStopAll(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	g := env.createGroup("并发", "A", "B", "C")
	one := 1
	if err := callRPC(t, env.h, "s1", RPCGroupUpdate, map[string]any{"id": g.ID, "concurrency": one}, nil); err != nil {
		t.Fatal(err)
	}
	env.send(g, "@所有人 报个到")
	first := env.fake.awaitStart(t)
	env.fake.noMoreStarts(t)
	if err := callRPC(t, env.h, "s1", RPCGroupStop, map[string]any{"id": g.ID}, nil); err != nil {
		t.Fatal(err)
	}
	msgs := env.messages(g, 2)
	if msgs[1].Status != StatusStopped || msgs[1].Author != env.bots["A"].ID {
		t.Fatalf("停止后正在回复的成员应记为已停止: %+v", msgs)
	}
	env.fake.noMoreStarts(t)
	env.fake.mu.Lock()
	stops := slices.Clone(env.fake.stops)
	env.fake.mu.Unlock()
	if !slices.Equal(stops, []string{first}) {
		t.Fatalf("应只停止正在回复的成员会话: %v", stops)
	}
	st := env.state(g)
	states := []string{}
	for _, j := range st.Rounds[0].Jobs {
		states = append(states, j.State)
	}
	if !slices.Equal(states, []string{JobStopped, JobStopped, JobStopped}) || st.Active {
		t.Fatalf("排队中的回复也应撤掉: %v active=%v", states, st.Active)
	}
}

func TestDefaultTurnsSequentialAndRelaySkipsQueued(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("轮流", "A", "B")
	if g.concurrency() != 1 {
		t.Fatalf("默认并发应为 1，got=%d", g.concurrency())
	}
	// 同一条消息点到 A 和 B：B 在 A 写进群之前不能开工；A 回复里 @ 了还在排队的 B 时，B 只说一次。
	env.send(g, "@A @B 聊聊")
	sa := env.fake.awaitStart(t)
	if sa != env.member(g, "A") {
		t.Fatalf("应先唤起 A，got=%s", sa)
	}
	env.fake.noMoreStarts(t)
	env.fake.finish(sa, "A 先说一段，@B 你接着")
	sb := env.fake.awaitStart(t)
	if sb != env.member(g, "B") {
		t.Fatalf("A 写完后应轮到 B，got=%s", sb)
	}
	msgs := env.messages(g, 2)
	if msgs[1].Author != env.bots["A"].ID || msgs[1].Text != "A 先说一段，@B 你接着" {
		t.Fatalf("B 开跑前 A 的回复应已写进群：%+v", msgs)
	}
	env.fake.finish(sb, "B 接上这段")
	env.fake.noMoreStarts(t)
	msgs = env.messages(g, 3)
	if len(msgs) != 3 || msgs[2].Author != env.bots["B"].ID {
		t.Fatalf("A @ 了还在排队的 B 后，B 应只说一次：%+v", msgs)
	}
	if jobs := env.state(g).Rounds[0].Jobs; len(jobs) != 2 {
		t.Fatalf("不应为排队的 B 再多排一条接力任务：%+v", jobs)
	}
}

func TestTurnInputAfterSectionZhAndEn(t *testing.T) {
	bots := []Bot{{ID: "ba", Name: "A"}, {ID: "bb", Name: "B"}}
	msgs := []GroupMessage{
		{Seq: 1, Author: AuthorUser, Text: "@A @B 来个双人相声"},
		{Seq: 2, Author: "ba", Text: "甲：今天聊个新鲜事"},
		{Seq: 3, Author: "bb", Text: "B自己的旧话"},
		{Seq: 4, Author: "ba", Text: "失败的草稿", Status: StatusFailed},
		{Seq: 5, Author: "ba", Text: "仅用户可见", Notice: NoticeProjectSuggest},
		{Seq: 6, Author: "ba", Text: "甲：补个包袱"},
		{Seq: 7, Author: AuthorUser, Text: "下一轮问题"},
		{Seq: 8, Author: "ba", Text: "下一轮回复"},
	}
	in := turnInput{
		group: Group{Name: "相声", Members: []GroupMember{{BotID: "ba"}, {BotID: "bb"}}},
		self:  bots[1],
		bots:  bots,
	}
	lastSeq, found := collectTurnInput(&in, msgs, 0, 1)
	if !found || lastSeq != 6 || len(in.after) != 2 {
		t.Fatalf("collectTurnInput 异常：found=%v lastSeq=%d after=%+v", found, lastSeq, in.after)
	}
	zh := in.render()
	wantZh := "轮到你之前，其他成员刚接着发了这些回复。请接着往下说，不要重复他们已经说过的内容：\n【A】甲：今天聊个新鲜事\n【A】甲：补个包袱"
	if !strings.Contains(zh, wantZh) || strings.Index(zh, wantZh) < strings.Index(zh, "【用户】@A @B 来个双人相声") {
		t.Fatalf("中文提示词缺少或位置不对：\n%s", zh)
	}
	for _, bad := range []string{"B自己的旧话", "失败的草稿", "仅用户可见", "下一轮问题", "下一轮回复"} {
		if strings.Contains(zh, bad) {
			t.Fatalf("中文提示词不应包含 %q：\n%s", bad, zh)
		}
	}
	in.locale = "en"
	for i := range maxContextMessages + 2 {
		in.after = append(in.after, GroupMessage{Seq: int64(10 + i), Author: "ba", Text: fmt.Sprintf("reply-%d", i)})
	}
	en := in.render()
	if !strings.Contains(en, "While you were waiting for your turn, other members already replied to this message. Please continue from what they said and do not repeat it:\n(4 earlier messages omitted)") {
		t.Fatalf("英文提示词缺少说明或省略提示：\n%s", en)
	}
}

func TestSecondMemberSeesFirstReplyAndAdvancesSeen(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("相声", "A", "B")
	// 第 0 轮先让 B 说一句，验证下一轮 B 的输入里不会重复带回它自己的上一条。
	env.send(g, "@B 热身")
	sb := env.fake.awaitStart(t)
	env.fake.finish(sb, "B 热身旧话")
	env.messages(g, 2)

	// 第 1 轮同时 @A @B：A 先说，B 开跑时能看到 A 刚说的正文，看不到自己的旧话。
	env.send(g, "@A @B 来个双人相声")
	sa := env.fake.awaitStart(t)
	env.fake.finish(sa, "逗哏第一句")
	sb = env.fake.awaitStart(t)
	env.fake.mu.Lock()
	firstPromptB := env.fake.prompts[sb][len(env.fake.prompts[sb])-1]
	env.fake.mu.Unlock()
	if !strings.Contains(firstPromptB, "轮到你之前，其他成员刚接着发了这些回复") || !strings.Contains(firstPromptB, "【A】逗哏第一句") {
		t.Fatalf("B 的输入应包含 A 刚发出的回复：\n%s", firstPromptB)
	}
	if strings.Contains(firstPromptB, "B 热身旧话") {
		t.Fatalf("B 的输入不应再出现它自己的上一条：\n%s", firstPromptB)
	}

	// B 失败后重试：重试时仍要看到 A 的回复，且不能混入 B 自己刚才那条失败消息。
	env.fake.end(sb, "半截失败", "error", "boom")
	msgs := env.messages(g, 5)
	env.awaitIdle(g)
	if err := callRPC(t, env.h, "s1", RPCGroupRetry, map[string]any{"id": g.ID, "seq": msgs[4].Seq}, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	sb = env.fake.awaitStart(t)
	env.fake.mu.Lock()
	retryPromptB := env.fake.prompts[sb][len(env.fake.prompts[sb])-1]
	env.fake.mu.Unlock()
	if !strings.Contains(retryPromptB, "【A】逗哏第一句") || strings.Contains(retryPromptB, "半截失败") {
		t.Fatalf("重试时应仍看到 A 的回复且排除自己失败的回复：\n%s", retryPromptB)
	}
	env.fake.finish(sb, "捧哏接上")
	env.messages(g, 6)

	// 下一轮：markSeat 已推进到 A 那条回复，B 的输入里不再出现它。
	env.send(g, "@B 再补充一句")
	sb = env.fake.awaitStart(t)
	env.fake.mu.Lock()
	nextPromptB := env.fake.prompts[sb][len(env.fake.prompts[sb])-1]
	env.fake.mu.Unlock()
	if strings.Contains(nextPromptB, "逗哏第一句") || strings.Contains(nextPromptB, "捧哏接上") {
		t.Fatalf("下一轮输入不应重复出现已读过的回复：\n%s", nextPromptB)
	}
	env.fake.finish(sb, "好的")
	env.messages(g, 8)
}

func TestDeletingBotLeavesGroupsAndGroupDeleteArchives(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	g := env.createGroup("三人", "A", "B", "C")
	update := map[string]any{"id": g.ID, "owner": env.bots["C"].ID}
	if err := callRPC(t, env.h, "s1", RPCGroupUpdate, update, nil); err != nil {
		t.Fatal(err)
	}
	if err := callRPC(t, env.h, "s1", RPCDelete, map[string]any{"id": env.bots["C"].ID}, nil); err != nil {
		t.Fatal(err)
	}
	var list struct{ Groups []Group }
	_ = callRPC(t, env.h, "s1", RPCGroupList, struct{}{}, &list)
	got := list.Groups[0]
	if len(got.Members) != 2 || got.Owner != env.bots["A"].ID {
		t.Fatalf("删掉的拍档应移出群，它是群主时由最早入群的成员接任: %+v", got)
	}
	env.fake.mu.Lock()
	archived := slices.Clone(env.fake.archived)
	env.fake.mu.Unlock()
	if !slices.Contains(archived, env.member(g, "C")) {
		t.Fatalf("被删拍档的群内会话应归档: %v", archived)
	}
	var del DeleteResult
	if err := callRPC(t, env.h, "s1", RPCGroupDelete, map[string]any{"id": g.ID}, &del); err != nil || !del.OK || !del.Archived {
		t.Fatalf("delete=%+v err=%v", del, err)
	}
	env.fake.mu.Lock()
	archived = slices.Clone(env.fake.archived)
	env.fake.mu.Unlock()
	if !slices.Contains(archived, env.member(g, "A")) || !slices.Contains(archived, env.member(g, "B")) {
		t.Fatalf("删群应归档全部成员会话: %v", archived)
	}
	err := callRPC(t, env.h, "s1", RPCGroupSend, map[string]any{"id": g.ID, "text": "hi"}, nil)
	if errCode(err) != pluginapi.CodeNotFound {
		t.Fatalf("删掉的群不能再发消息: %v", err)
	}
}
