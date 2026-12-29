// route_test.go 验证没人被 @ 时群主的判断：按判断派人、出错或选不出人由群主回答、判断中停止、群主的设置与接任，以及判断结果的解析。
package bots

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// answer 让假的群主判断固定回一段文字。
func answer(text string) func(context.Context, pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
	return func(context.Context, pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
		return pluginsdk.ModelCompleteResult{Text: text}, nil
	}
}

// lastRoute 等到最近一轮的判断结束（或到点），返回那一轮。
func (e *groupEnv) lastRoute(g Group, want string) Round {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := e.state(g)
		if n := len(st.Rounds); n > 0 && st.Rounds[n-1].Route != nil && st.Rounds[n-1].Route.State == want {
			return st.Rounds[n-1]
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("等待判断进入 %s 超时，got=%+v", want, st.Rounds)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOwnerJudgesUnmentionedMessage(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	env.fake.judge = answer("好的。\n{\"pick\":[2],\"reason\":\"B 熟悉排期\"} 以上")
	g := env.createGroup("周会", "A", "B", "C")
	if res := env.send(g, "下周的排期怎么定"); len(res.Recipients) != 0 {
		t.Fatalf("没 @ 人时发送当下还没排人，got=%v", res.Recipients)
	}
	sid := env.fake.awaitStart(t)
	if sid != env.member(g, "B") {
		t.Fatalf("群主选了 B，应由 B 回答，got=%s", sid)
	}
	env.fake.noMoreStarts(t)
	r := env.lastRoute(g, RouteDone)
	if r.Route.Owner != env.bots["A"].ID || !slices.Equal(r.Route.Picked, []string{env.bots["B"].ID}) || r.Route.Reason != "B 熟悉排期" || r.Route.Error != "" {
		t.Fatalf("回复进度里应记下群主、选中的人与理由: %+v", r.Route)
	}
	if len(r.Jobs) != 1 || r.Jobs[0].BotID != env.bots["B"].ID {
		t.Fatalf("这一轮只排 B: %+v", r.Jobs)
	}
	env.fake.mu.Lock()
	reqs := slices.Clone(env.fake.judged)
	env.fake.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("一条消息只判断一次，got=%d", len(reqs))
	}
	req := reqs[0]
	body := req.Messages[0].Content
	if req.Model != "model-A" || req.MaxTokens != routeMaxTokens || !strings.Contains(req.System, "周会") || !strings.Contains(req.System, "「A」") {
		t.Fatalf("判断应用群主自己的模型，并说明群名与群主: %+v", req)
	}
	if !strings.Contains(body, "1. A（群主，就是你）") || !strings.Contains(body, "2. B\n") || !strings.Contains(body, "3. C\n") || !strings.HasSuffix(body, "下周的排期怎么定") {
		t.Fatalf("判断请求应列出带编号的成员与新消息: %q", body)
	}
	env.fake.finish(sid, "我来排")
	env.messages(g, 2)
	if st := env.state(g); st.Active {
		t.Fatalf("B 回复完这一轮就结束了: %+v", st.Rounds)
	}

	// 第二条消息的判断能看到前面的群消息。
	env.fake.judge = answer(`{"pick":["@C"],"reason":"轮到 C"}`)
	env.send(g, "那预算呢")
	if sid := env.fake.awaitStart(t); sid != env.member(g, "C") {
		t.Fatalf("按名字选中的 C 应回答，got=%s", sid)
	}
	env.fake.mu.Lock()
	body = env.fake.judged[1].Messages[0].Content
	env.fake.mu.Unlock()
	if !strings.Contains(body, "最近的群消息：\n用户：下周的排期怎么定\nB：我来排\n") {
		t.Fatalf("判断请求应带上最近的群消息: %q", body)
	}
}

func TestOwnerAnswersWhenJudgingFailsOrPicksNobody(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("周会", "A", "B")
	update := map[string]any{"id": g.ID, "owner": env.bots["B"].ID}
	if err := callRPC(t, env.h, "s1", RPCGroupUpdate, update, nil); err != nil {
		t.Fatal(err)
	}

	// 选不出人：群主自己回答，进度里不写错误。
	env.send(g, "随便聊聊")
	sid := env.fake.awaitStart(t)
	if sid != env.member(g, "B") {
		t.Fatalf("没选出人时由群主 B 回答，got=%s", sid)
	}
	r := env.lastRoute(g, RouteFailed)
	if r.Route.Error != "" || !slices.Equal(r.Route.Picked, []string{env.bots["B"].ID}) {
		t.Fatalf("没选出人不算出错: %+v", r.Route)
	}
	env.fake.finish(sid, "嗯")
	env.messages(g, 2)

	// 判断出错：群主自己回答，进度里写原因。
	env.fake.judge = func(context.Context, pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
		return pluginsdk.ModelCompleteResult{}, errors.New("provider down")
	}
	env.send(g, "再说一句")
	if sid := env.fake.awaitStart(t); sid != env.member(g, "B") {
		t.Fatalf("判断出错时由群主 B 回答，got=%s", sid)
	}
	env.fake.noMoreStarts(t)
	r = env.lastRoute(g, RouteFailed)
	if !strings.Contains(r.Route.Error, "provider down") || !slices.Equal(r.Route.Picked, []string{env.bots["B"].ID}) {
		t.Fatalf("判断出错应记下原因并交给群主: %+v", r.Route)
	}
}

func TestStoppingWhileOwnerJudgesDispatchesNobody(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	release := make(chan struct{})
	env.fake.judge = func(ctx context.Context, _ pluginsdk.ModelCompleteRequest) (pluginsdk.ModelCompleteResult, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return pluginsdk.ModelCompleteResult{Text: `{"pick":[2]}`}, nil
	}
	g := env.createGroup("周会", "A", "B")
	env.send(g, "在吗")
	r := env.lastRoute(g, RouteJudging)
	if st := env.state(g); !st.Active || len(r.Jobs) != 0 || r.Route.Owner != env.bots["A"].ID {
		t.Fatalf("判断中这一轮算进行中，还没排人: active=%v round=%+v", st.Active, r)
	}
	if err := callRPC(t, env.h, "s1", RPCGroupStop, map[string]any{"id": g.ID}, nil); err != nil {
		t.Fatal(err)
	}
	r = env.lastRoute(g, RouteStopped)
	// 判断在停止之后才回来（停止会撤掉它的上下文，这里再放行一次兜底），回来的结果也不再派人。
	close(release)
	env.fake.noMoreStarts(t)
	if st := env.state(g); st.Active || len(st.Rounds[len(st.Rounds)-1].Jobs) != 0 {
		t.Fatalf("停止后谁也不派: %+v", st)
	}
	if r.Route.State != RouteStopped {
		t.Fatalf("进度里记为已停止: %+v", r.Route)
	}
}

func TestGroupOwnerIsSetAndHandedOver(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	g := env.createGroup("周会", "A", "B", "C")
	set := func(args map[string]any) (Group, error) {
		args["id"] = g.ID
		var res struct{ Group Group }
		err := callRPC(t, env.h, "s1", RPCGroupUpdate, args, &res)
		return res.Group, err
	}
	if _, err := set(map[string]any{"owner": "b000000000000"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("群主只能是群里的成员，err=%v", err)
	}
	got, err := set(map[string]any{"owner": env.bots["C"].ID})
	if err != nil || got.Owner != env.bots["C"].ID {
		t.Fatalf("群主应改成 C，got=%+v err=%v", got, err)
	}
	var preview struct{ Recipients []string }
	if err := callRPC(t, env.h, "s1", RPCGroupRoute, map[string]any{"id": g.ID, "text": "大家好"}, &preview); err != nil || preview.Recipients == nil || len(preview.Recipients) != 0 {
		t.Fatalf("没 @ 人时预览不列人（发出后由群主判断），got=%+v err=%v", preview, err)
	}
	if err := callRPC(t, env.h, "s1", RPCGroupRoute, map[string]any{"id": g.ID, "text": "@B 你看"}, &preview); err != nil || !slices.Equal(preview.Recipients, []string{env.bots["B"].ID}) {
		t.Fatalf("@ 了人时预览只列被 @ 的人，got=%+v err=%v", preview, err)
	}
	got, err = set(map[string]any{"members": []string{env.bots["B"].ID, env.bots["A"].ID}})
	if err != nil || got.Owner != env.bots["B"].ID {
		t.Fatalf("群主 C 被移出后由排在最前的 B 接任，got=%+v err=%v", got, err)
	}
	got, err = set(map[string]any{"members": []string{env.bots["A"].ID, env.bots["C"].ID}, "owner": env.bots["C"].ID})
	if err != nil || got.Owner != env.bots["C"].ID {
		t.Fatalf("同一次修改里加回 C 并设为群主应生效，got=%+v err=%v", got, err)
	}
}

func TestParseRoute(t *testing.T) {
	bots := []Bot{{ID: "ba", Name: "Alice"}, {ID: "bb", Name: "小狐"}, {ID: "bx", Name: "局外人"}}
	g := Group{Members: []GroupMember{{BotID: "ba"}, {BotID: "bb"}}}
	cases := []struct {
		name, text string
		want       []string
		reason     string
	}{
		{"编号", `{"pick":[2],"reason":"她懂"}`, []string{"bb"}, "她懂"},
		{"前后有字且去重", "想了想 {\"pick\":[\"@小狐\", \"1\", 2, \"alice\"],\"reason\":\" 两个人\\n都要说 \"} 完毕}", []string{"bb", "ba"}, "两个人 都要说"},
		{"群外的人与越界编号不算", `{"pick":["局外人", 3, 0, "＠Alice"]}`, []string{"ba"}, ""},
		{"空选", `{"pick":[],"reason":"不知道"}`, nil, "不知道"},
		{"不是 JSON", "交给小狐吧", nil, ""},
		{"格式不对", `{"pick":"2"}`, nil, ""},
	}
	for _, c := range cases {
		got, dirs, reason := parseRoute(c.text, g, bots)
		if !slices.Equal(got, c.want) || reason != c.reason || len(dirs) != 0 {
			t.Errorf("%s：got=%v %v %q，want=%v %q", c.name, got, dirs, reason, c.want, c.reason)
		}
	}
	// 群里有工作项目时，群主可以给人指定项目：编号、名字、目录都认，对不上的项目不算，只写编号的照旧。
	g.Projects = []GroupProject{{Dir: "/w/plume", Name: "plume"}, {Dir: "/w/web", Name: "Web"}}
	got, dirs, _ := parseRoute(`{"pick":[{"member":2,"project":1},{"member":"Alice","project":"web"},3],"reason":"分头干"}`, g, bots)
	if !slices.Equal(got, []string{"bb", "ba"}) || dirs["bb"] != "/w/plume" || dirs["ba"] != "/w/web" {
		t.Fatalf("派活应带上项目：%v %v", got, dirs)
	}
	got, dirs, _ = parseRoute(`{"pick":[{"member":1,"project":9},{"member":2,"project":"/w/plume"}]}`, g, bots)
	if !slices.Equal(got, []string{"ba", "bb"}) || dirs["ba"] != "" || dirs["bb"] != "/w/plume" {
		t.Fatalf("越界的项目编号不算，按目录也认：%v %v", got, dirs)
	}
	if got := routeError(fmt.Errorf("complete: %w", context.DeadlineExceeded)); got != RouteTimedOut {
		t.Errorf("超时应写成固定代码，got=%q", got)
	}
	long := `{"pick":[1],"reason":"` + strings.Repeat("长", routeReasonRunes+10) + `"}`
	if _, _, reason := parseRoute(long, g, bots); len([]rune(reason)) > routeReasonRunes+1 {
		t.Errorf("理由应截短，got %d 字", len([]rune(reason)))
	}
}
