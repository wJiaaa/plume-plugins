// group_edit_test.go 验证拍档群聊原地编辑的后端契约：资格与并发校验、连续编辑与幂等、
// 逻辑撤回与游标替换、Start/route/team 实际输入隔离、接力与项目工作树会话重建、
// 早轮工具卡归属，以及各阶段故障与重启恢复。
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
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

type editEnv struct {
	*groupEnv
	kvMu        sync.Mutex
	onKVSet     func(key string, val json.RawMessage) error
	launchMu    sync.Mutex
	onLaunch    func(req pluginapi.SubsessionLaunchRequest) error
	launchedIDs []string
}

func newEditEnv(t *testing.T, names ...string) *editEnv {
	t.Helper()
	e := &editEnv{groupEnv: &groupEnv{t: t, fake: newFakeMembers(), kv: &sharedKV{m: map[string]json.RawMessage{}}, bots: map[string]Bot{}, root: groupHomeDir(t)}}
	e.groupEnv = e.startEdit()
	for _, n := range names {
		var res struct{ Bot Bot }
		if err := callRPC(t, e.h, "s1", RPCCreate, map[string]any{"name": n, "avatar": "fox", "model": "model-" + n}, &res); err != nil {
			t.Fatalf("create bot %s: %v", n, err)
		}
		e.bots[n] = res.Bot
	}
	return e
}

func (e *editEnv) startEdit() *groupEnv {
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID}, Options{HomeRoot: e.root})
	next := *e.groupEnv
	next.h = plugintest.New(e.t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, e.handleSubsession),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsWrite, e.fake.write),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreRead, e.kv.handle),
		plugintest.WithCapabilityHandler(pluginapi.CapStoreWrite, e.handleKVWrite),
		plugintest.WithModelCompleteHandler(e.fake.complete),
	)
	e.groupEnv = &next
	return &next
}

func (e *editEnv) restartEdit(between func()) {
	e.t.Helper()
	e.h.Close()
	if between != nil {
		between()
	}
	e.startEdit()
}

func (e *editEnv) handleSubsession(ctx context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	if req.Action == "launch" {
		e.launchMu.Lock()
		fn := e.onLaunch
		e.launchMu.Unlock()
		if fn != nil {
			var lr pluginapi.SubsessionLaunchRequest
			_ = json.Unmarshal(req.Payload, &lr)
			if err := fn(lr); err != nil {
				return pluginapi.CapabilityResult{}, err
			}
		}
	}
	res, err := e.fake.subsession(ctx, req)
	if req.Action == "launch" && err == nil {
		var lr pluginapi.SubsessionLaunchResponse
		if json.Unmarshal(res.Data, &lr) == nil && lr.SessionID != "" {
			e.launchMu.Lock()
			e.launchedIDs = append(e.launchedIDs, lr.SessionID)
			e.launchMu.Unlock()
		}
	}
	return res, err
}

func (e *editEnv) handleKVWrite(ctx context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	if req.Action == "set" {
		var in struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(req.Payload, &in); err == nil {
			e.kvMu.Lock()
			fn := e.onKVSet
			e.kvMu.Unlock()
			if fn != nil {
				if err := fn(in.Key, in.Value); err != nil {
					return pluginapi.CapabilityResult{}, err
				}
			}
		}
	}
	return e.kv.handle(ctx, req)
}

func (e *editEnv) edit(args map[string]any) (SendResult, error) {
	var res SendResult
	err := callRPC(e.t, e.h, "s1", RPCGroupSend, args, &res)
	return res, err
}

func (e *editEnv) messagesRes(g Group, after, epoch int64) MessagesResult {
	e.t.Helper()
	var res MessagesResult
	if err := callRPC(e.t, e.h, "s1", RPCGroupMessages, map[string]any{"id": g.ID, "after": after, "epoch": epoch}, &res); err != nil {
		e.t.Fatalf("messages: %v", err)
	}
	return res
}

func (e *editEnv) getGroup(id string) Group {
	e.t.Helper()
	var res struct{ Groups []Group }
	if err := callRPC(e.t, e.h, "s1", RPCGroupList, nil, &res); err != nil {
		e.t.Fatalf("group list: %v", err)
	}
	for _, g := range res.Groups {
		if g.ID == id {
			return g
		}
	}
	e.t.Fatalf("group %s not found", id)
	return Group{}
}

func (e *editEnv) waitGroup(id string, ok func(Group) bool) Group {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		g := e.getGroup(id)
		if ok(g) || time.Now().After(deadline) {
			return g
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e *editEnv) hasArchived(sid string) bool {
	e.fake.mu.Lock()
	defer e.fake.mu.Unlock()
	return slices.Contains(e.fake.archived, sid)
}

func (e *editEnv) lastPrompt(sid string) string {
	e.fake.mu.Lock()
	defer e.fake.mu.Unlock()
	list := e.fake.prompts[sid]
	if len(list) == 0 {
		return ""
	}
	return list[len(list)-1]
}

func TestGroupEditValidationAndAttachments(t *testing.T) {
	e := newEditEnv(t, "A", "B")
	g := e.createGroup("编辑校验", "A", "B")

	// 第 1 轮：1(u) -> 2(A)
	m1 := e.send(g, "@A 第一轮")
	s1 := e.fake.awaitStart(t)
	e.fake.finish(s1, "第一轮回复")
	e.messages(g, 2)

	// 第 2 轮：3(u) -> 4(A)（运行中时拒绝编辑）
	m3 := e.send(g, "@A 第二轮")
	s2 := e.fake.awaitStart(t)
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m3.Message.Seq, "text": "@A 改写"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("运行中必须拒绝编辑，err=%v", err)
	}
	e.fake.finish(s2, "第二轮回复")
	e.messages(g, 4)

	// 校验早轮、伪造序号、负数、空内容均拒绝
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"早轮", map[string]any{"id": g.ID, "editSeq": m1.Message.Seq, "text": "x"}},
		{"伪造序号", map[string]any{"id": g.ID, "editSeq": 999, "text": "x"}},
		{"负数序号", map[string]any{"id": g.ID, "editSeq": -1, "text": "x"}},
		{"空文字无附件", map[string]any{"id": g.ID, "editSeq": m3.Message.Seq, "text": "   "}},
	} {
		if _, err := e.edit(tc.args); errCode(err) != pluginapi.CodeInvalidArgument {
			t.Fatalf("%s 应被拒绝，got err=%v", tc.name, err)
		}
	}

	// 判断中拒绝编辑
	blockJudge := make(chan struct{})
	judgeEntered := make(chan struct{})
	var enterOnce sync.Once
	e.fake.mu.Lock()
	e.fake.judge = func(ctx context.Context, _ pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
		enterOnce.Do(func() { close(judgeEntered) })
		select {
		case <-blockJudge:
			return pluginsdk.ModelCompleteResult{Text: `{"pick":[1],"reason":"ok"}`}, nil
		case <-ctx.Done():
			return pluginsdk.ModelCompleteResult{}, ctx.Err()
		}
	}
	e.fake.mu.Unlock()
	m5 := e.send(g, "没有提及任何人")
	<-judgeEntered
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m5.Message.Seq, "text": "改掉"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("判断中必须拒绝编辑，err=%v", err)
	}
	close(blockJudge)
	s3 := e.fake.awaitStart(t)
	e.fake.finish(s3, "判断后回复")
	e.messages(g, 6)

	// 排队中拒绝编辑：将并发设为 1，同时 @A 和 @B，A 运行中、B 排队中
	e.update(g, map[string]any{"concurrency": 1})
	m7 := e.send(g, "@A @B 并行排队")
	s4 := e.fake.awaitStart(t)
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m7.Message.Seq, "text": "改掉"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("排队中必须拒绝编辑，err=%v", err)
	}
	e.fake.finish(s4, "A 回复")
	s5 := e.fake.awaitStart(t)
	e.fake.finish(s5, "B 回复")
	e.messages(g, 9)

	// 纯附件编辑保留附件并清空 LastPreview
	att := filepath.Join(t.TempDir(), "spec.txt")
	if err := os.WriteFile(att, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitIdle(g)
	res, err := e.edit(map[string]any{"id": g.ID, "editSeq": m7.Message.Seq, "text": "   ", "attachments": []string{att}})
	if err != nil {
		t.Fatalf("纯附件编辑失败: %v", err)
	}
	if len(res.Message.Attachments) != 1 || res.Message.Attachments[0] != att || res.Message.Text != "" || res.Epoch != res.Message.Seq {
		t.Fatalf("纯附件编辑结果异常: %+v", res)
	}
	if got := e.getGroup(g.ID); got.LastText != "" {
		t.Fatalf("纯附件编辑后 LastText 应清空，got=%q", got.LastText)
	}
}

func TestGroupEditDoubleIdempotencyAndConcurrency(t *testing.T) {
	e := newEditEnv(t, "A", "B")
	g := e.createGroup("连续编辑", "A", "B")

	e.send(g, "@A 早轮")
	s1 := e.fake.awaitStart(t)
	e.fake.finish(s1, "早轮答案")
	e.messages(g, 2)

	m3 := e.send(g, "@A 旧问题")
	s2 := e.fake.awaitStart(t)
	e.fake.finish(s2, "旧答案")
	e.messages(g, 4)

	// 第一次编辑：3 -> 5
	e.awaitIdle(g)
	r1, err := e.edit(map[string]any{"id": g.ID, "editSeq": m3.Message.Seq, "text": "@B 第一次改写", "requestId": "req-1"})
	if err != nil || r1.Message.Seq != 5 || r1.Epoch != 5 {
		t.Fatalf("第一次编辑异常: res=%+v err=%v", r1, err)
	}
	s3 := e.fake.awaitStart(t)
	e.fake.finish(s3, "B 第一次答复")
	e.messages(g, 4) // 1,2,5,6

	// 同 RequestID 重试：幂等返回原消息，不重复追加也不重复调度
	r1Dup, err := e.edit(map[string]any{"id": g.ID, "editSeq": m3.Message.Seq, "text": "@B 第一次改写", "requestId": "req-1"})
	if err != nil || r1Dup.Message.Seq != r1.Message.Seq || r1Dup.Epoch != 5 {
		t.Fatalf("同 RequestID 应幂等返回: res=%+v err=%v", r1Dup, err)
	}
	e.fake.noMoreStarts(t)
	// 同 RequestID 复用在别的 editSeq 上必须拒绝
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": 5, "text": "x", "requestId": "req-1"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("同 RequestID 不同 editSeq 应拒绝，err=%v", err)
	}
	// 已被替换的旧序号再次编辑必须拒绝
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m3.Message.Seq, "text": "再改3"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("旧序号再次编辑应拒绝，err=%v", err)
	}

	// 第二次编辑：5 -> 7（因为 6 是 B 的回复），然后验证并发无 RequestID 的两次同 editSeq 仅生效一次
	e.awaitIdle(g)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	results := make([]SendResult, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = e.edit(map[string]any{"id": g.ID, "editSeq": 5, "text": "@A 第二次改写"})
		}(i)
	}
	wg.Wait()
	okCount := 0
	var win SendResult
	for i := 0; i < 2; i++ {
		if errs[i] == nil {
			okCount++
			win = results[i]
		}
	}
	if okCount != 1 {
		t.Fatalf("并发无 RequestID 同 editSeq 应恰好成功 1 次，okCount=%d errs=%v", okCount, errs)
	}
	s4 := e.fake.awaitStart(t)
	e.fake.finish(s4, "A 最终答复")
	msgs := e.messages(g, 4) // 1,2,7,8
	if len(msgs) != 4 || msgs[0].Seq != 1 || msgs[1].Seq != 2 || msgs[2].Seq != win.Message.Seq || msgs[2].Text != "@A 第二次改写" {
		t.Fatalf("有效历史异常: %+v", msgs)
	}

	// 验证游标失效判定
	if r := e.messagesRes(g, 5, 5); !r.Replace || r.Epoch != win.Epoch || len(r.Messages) != 4 {
		t.Fatalf("after=5,epoch=5 应返回 replace=true 和权威窗口，got=%+v", r)
	}
	if r := e.messagesRes(g, 6, win.Epoch); !r.Replace || r.Epoch != win.Epoch {
		t.Fatalf("after=6 落在撤回区间内即使 epoch 最新也应 replace=true，got=%+v", r)
	}
	if r := e.messagesRes(g, 999, win.Epoch); !r.Replace || len(r.Messages) != 4 {
		t.Fatalf("after>lastSeq 应返回 replace=true，got=%+v", r)
	}
	if r := e.messagesRes(g, msgs[len(msgs)-1].Seq, win.Epoch); r.Replace || len(r.Messages) != 0 {
		t.Fatalf("最新游标应返回 replace=false 空增量，got=%+v", r)
	}
	if st := e.state(g); st.Epoch != win.Epoch {
		t.Fatalf("state.Epoch=%d 应等于 %d", st.Epoch, win.Epoch)
	}
}

func TestGroupEditPromptRouteTeamAndRestartNoResurrect(t *testing.T) {
	e := newEditEnv(t, "A", "B")
	g := e.createGroup("上下文隔离", "A", "B")

	// 第 1 轮：1(u) -> 2(A) 带有效交接记录
	e.send(g, "@A 早轮问题")
	a1 := e.fake.awaitStart(t)
	e.fake.finish(a1, "早轮有效回答\n<handoff>\n做了：早轮完成\n决定：保留早轮约定\n</handoff>")
	e.messages(g, 2)

	// 第 2 轮：3(u) -> 4(A) 带将被撤回的旧问题/答案/交接记录
	m3 := e.send(g, "@A 旧秘密问题")
	e.fake.awaitStart(t)
	e.fake.finish(a1, "旧秘密答案\n<handoff>\n做了：旧秘密交接\n决定：旧秘密决定\n</handoff>")
	e.messages(g, 4)

	// 编辑 3 为 @A 新问题：A 被重建（Seen=0），新 Start prompt 不含旧内容但含自己早轮有效发言！
	e.awaitIdle(g)
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m3.Message.Seq, "text": "@A 新任务"}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	a2 := e.fake.awaitStart(t)
	if a2 == a1 {
		t.Fatalf("受影响成员 A 应重建会话，仍是 %s", a1)
	}
	prompt := e.lastPrompt(a2)
	for _, bad := range []string{"旧秘密问题", "旧秘密答案", "旧秘密交接", "旧秘密决定"} {
		if strings.Contains(prompt, bad) {
			t.Fatalf("新 Start prompt 不应含 %q:\n%s", bad, prompt)
		}
	}
	for _, want := range []string{"早轮问题", "早轮有效回答", "保留早轮约定"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("新 Start prompt 应保留早轮有效内容（含自己发言） %q:\n%s", want, prompt)
		}
	}
	e.fake.finish(a2, "新任务完成")
	e.messages(g, 4)

	// 无人 @ 触发 route 判断，断言 route 请求上下文不含旧轮内容且含早轮有效内容
	e.fake.mu.Lock()
	e.fake.judge = func(_ context.Context, _ pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
		return pluginsdk.ModelCompleteResult{Text: `{"pick":[2],"reason":"B 跟进"}`}, nil
	}
	e.fake.mu.Unlock()
	e.send(g, "谁来汇总一下")
	b1 := e.fake.awaitStart(t)
	e.fake.finish(b1, "汇总好")
	e.messages(g, 6)
	e.fake.mu.Lock()
	routeContent := e.fake.judged[len(e.fake.judged)-1].Messages[0].Content
	e.fake.mu.Unlock()
	for _, bad := range []string{"旧秘密问题", "旧秘密答案", "旧秘密交接"} {
		if strings.Contains(routeContent, bad) {
			t.Fatalf("route 上下文不应含 %q:\n%s", bad, routeContent)
		}
	}
	if !strings.Contains(routeContent, "早轮问题") || !strings.Contains(routeContent, "早轮有效回答") {
		t.Fatalf("route 上下文应含早轮有效内容:\n%s", routeContent)
	}

	// 验证重启后旧消息、旧计划、旧判断不复活，且早轮工具卡仍指向早轮真实会话 a1
	e.restartEdit(nil)
	msgs := e.messages(g, 6)
	for _, m := range msgs {
		if strings.Contains(m.Text, "旧秘密") {
			t.Fatalf("重启后旧消息复活: %+v", m)
		}
	}
	st := e.state(g)
	if st.Epoch != 5 {
		t.Fatalf("重启后 state.Epoch 应为 5，got=%d", st.Epoch)
	}
	var round1 *Round
	for i := range st.Rounds {
		if st.Rounds[i].Seq == 1 {
			round1 = &st.Rounds[i]
		}
		if st.Rounds[i].Seq == 3 {
			t.Fatalf("重启后已撤回轮次 3 不应出现在 state: %+v", st.Rounds)
		}
	}
	if round1 == nil || len(round1.Jobs) != 1 || round1.Jobs[0].SessionID != a1 {
		t.Fatalf("早轮工具卡应仍指向早轮真实会话 %s，got=%+v", a1, round1)
	}
}

func TestGroupEditRelayMentionSwitchProjectWorktreeAndIsolation(t *testing.T) {
	e := newEditEnv(t, "A", "B", "C")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	g := e.createGroup("接力隔离", "A", "B", "C")
	other := e.createGroup("其他群", "A", "B")
	aPrivate := e.bots["A"].SessionID
	aOther := e.member(other, "A")

	// 1. C 在早轮发言；2. A->B->A 接力
	e.send(g, "@C 早轮任务")
	c1 := e.fake.awaitStart(t)
	e.fake.finish(c1, "C 早轮完成")
	e.messages(g, 2)

	m3 := e.send(g, "@A 开始接力")
	a1 := e.fake.awaitStart(t)
	e.fake.finish(a1, "@B 你接着处理")
	b1 := e.fake.awaitStart(t)
	e.fake.finish(b1, "@A 再交回给你")
	a1Relay := e.fake.awaitStart(t)
	if a1Relay != a1 {
		t.Fatalf("接力回 A 应复用 a1")
	}
	e.fake.finish(a1, "接力完毕")
	e.messages(g, 6)

	// 编辑 3 改 @ 为 B（原先 A 收到旧消息即使新消息不 @A 也必须重建）
	e.awaitIdle(g)
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m3.Message.Seq, "text": "@B 改由你独自处理"}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	b2 := e.fake.awaitStart(t)
	e.fake.finish(b2, "B 独自完成")
	e.messages(g, 4)

	after := e.getGroup(g.ID)
	mA, _ := after.member(e.bots["A"].ID)
	mB, _ := after.member(e.bots["B"].ID)
	mC, _ := after.member(e.bots["C"].ID)
	if mA.SessionID == a1 || mA.Seen != 0 || !e.hasArchived(a1) {
		t.Fatalf("改 @ 后 A 应重建、Seen 归零且旧会话归档: mA=%+v archived=%v", mA, e.hasArchived(a1))
	}
	if mB.SessionID == b1 || !e.hasArchived(b1) {
		t.Fatalf("接力受影响的 B 应重建且旧会话归档: mB=%+v", mB)
	}
	if mC.SessionID != c1 || e.hasArchived(c1) {
		t.Fatalf("早轮未受影响的 C 会话不应重建: mC=%+v", mC)
	}
	if e.bots["A"].SessionID != aPrivate || e.hasArchived(aPrivate) || e.member(e.getGroup(other.ID), "A") != aOther {
		t.Fatalf("私聊和其他群不应受影响")
	}

	// 项目会话与工作树会话重建（下次开工时重新 openSeat，沿用模型、工具限制、权限与批准共享域）
	e.update(g, map[string]any{"projects": []GroupProject{{Dir: dir, Name: "demo"}}, "concurrency": 3})
	mProj := e.send(g, "@A @B 在 demo 里并行干活")
	sa := e.fake.awaitStart(t)
	sb := e.fake.awaitStart(t)
	e.fake.finish(sa, "A 项目完成")
	e.fake.finish(sb, "B 工作树完成")
	// B 在工作树里干完会触发群主 A 的合回任务，完成它再进入编辑
	mergeSID := e.fake.awaitStart(t)
	e.fake.finish(mergeSID, "合回完成")
	e.waitState(g, func(st StateResult) bool { return !st.Active })

	// 先拿到项目/工作树会话 ID
	gProj := e.getGroup(g.ID)
	var projSIDs []string
	for _, id := range []string{e.bots["A"].ID, e.bots["B"].ID} {
		mm, _ := gProj.member(id)
		for _, s := range mm.Sessions {
			projSIDs = append(projSIDs, s.SessionID)
		}
	}
	if len(projSIDs) < 2 {
		t.Fatalf("应已创建项目与工作树会话，got=%+v", gProj.Members)
	}
	e.awaitIdle(g)
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": mProj.Message.Seq, "text": "@A 重做 demo 任务"}); err != nil {
		t.Fatalf("edit project turn: %v", err)
	}
	newProjSID := e.fake.awaitStart(t)
	e.fake.finish(newProjSID, "重做完成")
	if slices.Contains(projSIDs, newProjSID) {
		t.Fatalf("项目会话应被重建，旧=%v 新=%s", projSIDs, newProjSID)
	}
	for _, oldSID := range projSIDs {
		if !e.hasArchived(oldSID) {
			t.Fatalf("旧项目/工作树会话 %s 应被归档", oldSID)
		}
	}
	e.fake.mu.Lock()
	lastLaunch := e.fake.launches[len(e.fake.launches)-1]
	lastPerms := e.fake.perms[newProjSID]
	lastScopes := e.fake.scopes[newProjSID]
	e.fake.mu.Unlock()
	if lastLaunch.Model != "model-A" || !slices.Contains(lastLaunch.ToolDenylist, learnToolName) || lastLaunch.ApprovalScope != groupApprovalScope(g.ID) {
		t.Fatalf("重建项目会话参数不完整: %+v", lastLaunch)
	}
	if len(lastPerms) == 0 || lastPerms[0] == "" || len(lastScopes) == 0 || lastScopes[0] != groupApprovalScope(g.ID) {
		t.Fatalf("重建项目会话 Start 权限/批准共享域丢失: perms=%v scopes=%v", lastPerms, lastScopes)
	}
}

func TestGroupEditFailuresRecoveryAndLateWriteBlock(t *testing.T) {
	// 场景 A：创建新会话失败保留原群
	e := newEditEnv(t, "A", "B")
	g := e.createGroup("异常恢复", "A", "B")
	m1 := e.send(g, "@A 原消息")
	a1 := e.fake.awaitStart(t)
	e.fake.finish(a1, "原回复")
	e.messages(g, 2)

	e.awaitIdle(g)
	e.onLaunch = func(_ pluginapi.SubsessionLaunchRequest) error { return errors.New("launch boom") }
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m1.Message.Seq, "text": "@A 失败编辑"}); err == nil {
		t.Fatal("launch 失败应返回错误")
	}
	e.onLaunch = nil
	if cur := e.getGroup(g.ID); e.member(cur, "A") != a1 || cur.PendingEdit != nil {
		t.Fatalf("launch 失败后原群不应变动: %+v", cur)
	}

	// 场景 B：KV 写 PendingEdit 失败保留原群并归档新建会话
	e.launchMu.Lock()
	prevLaunches := len(e.launchedIDs)
	e.launchMu.Unlock()
	e.onKVSet = func(key string, val json.RawMessage) error {
		if key == GroupsKVKey && strings.Contains(string(val), `"pendingEdit"`) {
			return errors.New("kv pending boom")
		}
		return nil
	}
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m1.Message.Seq, "text": "@A KV失败"}); err == nil {
		t.Fatal("阶段 2 KV 失败应返回错误")
	}
	e.onKVSet = nil
	e.launchMu.Lock()
	abortedSID := e.launchedIDs[prevLaunches]
	e.launchMu.Unlock()
	if !e.hasArchived(abortedSID) || e.member(e.getGroup(g.ID), "A") != a1 {
		t.Fatalf("阶段 2 KV 失败应归档新会话 %s 并保留 %s", abortedSID, a1)
	}

	// 场景 C：日志写失败（改日志文件为只读）保留原群、清 PendingEdit 并归档新建会话
	logPath := filepath.Join(e.root, groupsDirName, g.ID+".jsonl")
	if err := os.Chmod(logPath, 0o400); err != nil {
		t.Fatal(err)
	}
	e.launchMu.Lock()
	prevLaunches = len(e.launchedIDs)
	e.launchMu.Unlock()
	_, logErr := e.edit(map[string]any{"id": g.ID, "editSeq": m1.Message.Seq, "text": "@A 日志失败"})
	_ = os.Chmod(logPath, 0o600)
	if logErr == nil {
		t.Fatal("阶段 3 日志写失败应返回错误")
	}
	e.launchMu.Lock()
	logFailSID := e.launchedIDs[prevLaunches]
	e.launchMu.Unlock()
	if !e.hasArchived(logFailSID) || e.getGroup(g.ID).PendingEdit != nil || e.member(e.getGroup(g.ID), "A") != a1 {
		t.Fatalf("阶段 3 日志写失败应归档新会话、清 PendingEdit 并保留原群")
	}

	// 场景 D：阶段 4 KV 写失败后模拟重启 reconcile（JSONL 已写、Committed=false），验证前滚提交、归档旧会话、不复活
	e.onKVSet = func(key string, val json.RawMessage) error {
		if key == GroupsKVKey && strings.Contains(string(val), `"committed":true`) {
			return errors.New("stage4 boom")
		}
		return nil
	}
	if _, err := e.edit(map[string]any{"id": g.ID, "editSeq": m1.Message.Seq, "text": "@A 阶段四崩溃", "requestId": "req-s4"}); err == nil {
		t.Fatal("阶段 4 KV 失败应返回错误")
	}
	e.onKVSet = nil
	e.restartEdit(nil)
	afterS4 := e.waitGroup(g.ID, func(cur Group) bool { return cur.PendingEdit == nil })
	if afterS4.PendingEdit != nil || e.member(afterS4, "A") == a1 || !e.hasArchived(a1) {
		t.Fatalf("阶段 4 重启恢复后应前滚提交新会话、归档旧会话 %s、清 PendingEdit: %+v", a1, afterS4)
	}
	msgsS4 := e.messages(g, 1)
	if len(msgsS4) != 1 || msgsS4[0].Text != "@A 阶段四崩溃" {
		t.Fatalf("阶段 4 重启恢复后旧消息不应复活: %+v", msgsS4)
	}

	// 场景 E：阶段 2 与阶段 3 之间崩溃（PendingEdit 已写、JSONL 无替换消息），重启后新建会话被归档、原群完好
	curA := e.member(afterS4, "A")
	orphan := "sess-orphan-999"
	e.restartEdit(func() {
		raw := e.kv.m[GroupsKVKey]
		var doc groupsDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		for i := range doc.Groups {
			if doc.Groups[i].ID == g.ID {
				doc.Groups[i].PendingEdit = &PendingEdit{
					RequestID: "req-crash23", EditSeq: msgsS4[0].Seq, Text: "未落日志", At: time.Now().UnixMilli(),
					Replacements: []MemberReplacement{{BotID: e.bots["A"].ID, SessionID: orphan}},
					NewSessions:  []string{orphan},
					OldSessions:  []string{curA},
				}
			}
		}
		e.kv.m[GroupsKVKey], _ = json.Marshal(doc)
	})
	afterS23 := e.waitGroup(g.ID, func(cur Group) bool { return cur.PendingEdit == nil })
	if afterS23.PendingEdit != nil || !e.hasArchived(orphan) || e.hasArchived(curA) || e.member(afterS23, "A") != curA {
		t.Fatalf("阶段 2→3 崩溃重启应归档新建会话 %s 并保留原群 %s: %+v", orphan, curA, afterS23)
	}

	// 场景 F：失效任务迟到 appendLog 与 finishJob 被拦截不污染新历史
	p := &botsPlugin{homeRoot: e.root, logSeq: map[string]int64{}, runtimes: map[string]*groupRuntime{}}
	if _, err := p.appendLog(g.ID, GroupMessage{Author: e.bots["A"].ID, Text: "迟到幽灵回复", Round: m1.Message.Seq}); !errors.Is(err, errRoundRevoked) {
		t.Fatalf("已撤回轮次的迟到 appendLog 应返回 errRoundRevoked，got=%v", err)
	}
	staleJob := &ReplyJob{ID: 77, Round: m1.Message.Seq, BotID: e.bots["A"].ID, editEpoch: 0}
	p.mu.Lock()
	rt := p.runtimeLocked(g.ID)
	rt.editEpoch = msgsS4[0].Seq
	rt.running[staleJob.BotID] = staleJob
	p.mu.Unlock()
	p.finishJob(context.Background(), nil, g.ID, staleJob, jobOutcome{state: JobDone, text: "迟到 finishJob"})
	if got := e.messages(g, 1); len(got) != 1 || got[0].Text != "@A 阶段四崩溃" {
		t.Fatalf("失效任务迟到 finishJob 不得污染历史: %+v", got)
	}
}

func TestGroupEditSeqJumpKeepsEarlyHistoryForTeamAndRoute(t *testing.T) {
	e := newEditEnv(t, "A", "B")
	g := e.createGroup("序号跳跃", "A", "B")
	e.send(g, "@A 很早的有效需求")
	a1 := e.fake.awaitStart(t)
	e.fake.finish(a1, "早轮答复\n<handoff>\n做了：打好地基\n决定：保留跳跃测试约定\n</handoff>")
	e.messages(g, 2)

	// 在 JSONL 末尾模拟多次被撤回编辑，使最大序号跳跃超过 teamWindow(200) 和 routeHistory(8)
	p := &botsPlugin{homeRoot: e.root, logSeq: map[string]int64{}}
	prev := int64(3)
	for i := 0; i < 220; i++ {
		m, err := p.appendLog(g.ID, GroupMessage{Author: AuthorUser, Text: "废弃草稿", ReplacesFrom: prev})
		if err != nil {
			t.Fatal(err)
		}
		prev = m.Seq
	}
	e.restartEdit(nil)
	e.fake.mu.Lock()
	e.fake.judge = func(_ context.Context, _ pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
		return pluginsdk.ModelCompleteResult{Text: `{"pick":[2],"reason":"B 接力"}`}, nil
	}
	e.fake.mu.Unlock()
	e.send(g, "继续下一步")
	b1 := e.fake.awaitStart(t)
	e.fake.finish(b1, "已继续")
	e.messages(g, 5) // 1,2,222(废弃草稿),223(继续下一步),224(已继续)

	e.fake.mu.Lock()
	routeContent := e.fake.judged[len(e.fake.judged)-1].Messages[0].Content
	e.fake.mu.Unlock()
	if !strings.Contains(routeContent, "很早的有效需求") || !strings.Contains(routeContent, "早轮答复") {
		t.Fatalf("序号跳跃后 route 仍应看到早轮有效历史:\n%s", routeContent)
	}
	prompt := e.lastPrompt(b1)
	if !strings.Contains(prompt, "保留跳跃测试约定") || !strings.Contains(prompt, "打好地基") {
		t.Fatalf("序号跳跃后 team 交接上下文仍应看到早轮约定:\n%s", prompt)
	}
}
