// group_paths_test.go 补齐群聊全路径：@所有人时几位拍档同时回复，附件随消息送到成员手里。
package bots

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEveryoneRepliesTogether(t *testing.T) {
	env := newGroupEnv(t, "A", "B", "C")
	g := env.createGroup("站会", "A", "B", "C")
	if err := callRPC(t, env.h, "s1", RPCGroupUpdate, map[string]any{"id": g.ID, "concurrency": 3}, nil); err != nil {
		t.Fatal(err)
	}
	if res := env.send(g, "@所有人 报个到"); len(res.Recipients) != 3 {
		t.Fatalf("@所有人应排上三位：%v", res.Recipients)
	}
	// 显式开启并发 3 时三位同时回复，不必等前一位说完。
	started := []string{env.fake.awaitStart(t), env.fake.awaitStart(t), env.fake.awaitStart(t)}
	want := []string{env.member(g, "A"), env.member(g, "B"), env.member(g, "C")}
	slices.Sort(started)
	slices.Sort(want)
	if !slices.Equal(started, want) {
		t.Fatalf("三位应同时开始回复：started=%v want=%v", started, want)
	}
	for _, sid := range started {
		env.fake.finish(sid, "到")
	}
	msgs := env.messages(g, 4)
	var authors []string
	for _, m := range msgs[1:] {
		if m.By != AuthorUser || m.ReplyTo != msgs[0].Seq {
			t.Fatalf("三条回复都应针对用户那条消息：%+v", m)
		}
		authors = append(authors, m.Author)
	}
	ids := []string{env.bots["A"].ID, env.bots["B"].ID, env.bots["C"].ID}
	slices.Sort(authors)
	slices.Sort(ids)
	if !slices.Equal(authors, ids) {
		t.Fatalf("三位各回一条：%v", authors)
	}
}

func TestGroupSendDeliversAttachments(t *testing.T) {
	env := newGroupEnv(t, "A", "B")
	g := env.createGroup("评审", "A", "B")
	dir := t.TempDir()
	img, doc := filepath.Join(dir, "设计稿.png"), filepath.Join(dir, "需求.md")
	args := map[string]any{"id": g.ID, "text": "@A 看下附件", "attachments": []string{img, doc, img, " "}}
	if err := callRPC(t, env.h, "s1", RPCGroupSend, args, nil); err != nil {
		t.Fatal(err)
	}
	sa := env.fake.awaitStart(t)
	env.fake.mu.Lock()
	prompt := env.fake.prompts[sa][0]
	env.fake.mu.Unlock()
	if !strings.Contains(prompt, "【用户】@A 看下附件\n附件（本机文件，用工具读取）："+img+"、"+doc) {
		t.Fatalf("成员输入应带上去重后的附件路径:\n%s", prompt)
	}
	env.fake.finish(sa, "看过了")
	if msgs := env.messages(g, 2); !slices.Equal(msgs[0].Attachments, []string{img, doc}) {
		t.Fatalf("群消息应记下附件：%+v", msgs[0])
	}
	bad := map[string]any{"id": g.ID, "text": "再看", "attachments": []string{"相对/路径.md"}}
	if err := callRPC(t, env.h, "s1", RPCGroupSend, bad, nil); err == nil {
		t.Fatal("相对路径的附件应拒收，免得成员按自己的工作目录读错文件")
	}
}

// 只发附件、没 @ 人时正文是空的：群主的判断请求里要写明附带了哪些文件。
func TestRouteRequestListsAttachedFiles(t *testing.T) {
	g := Group{ID: "g1", Name: "评审", Owner: "b1", Members: []GroupMember{{BotID: "b1"}, {BotID: "b2"}}}
	bots := []Bot{{ID: "b1", Name: "小狐"}, {ID: "b2", Name: "小猫"}}
	req := routeRequest(routeInput{
		locale: "zh-Hans", group: g, bots: bots, owner: "b1",
		trigger: GroupMessage{Author: AuthorUser, Attachments: []string{"/tmp/a/设计稿.png", "/tmp/a/需求.md"}},
	})
	if got := req.Messages[0].Content; !strings.Contains(got, "附带的文件：设计稿.png、需求.md") {
		t.Fatalf("判断请求应列出附件文件名:\n%s", got)
	}
}
