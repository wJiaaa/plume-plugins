// memory_test.go 验证拍档自己的记忆：remember 只认拍档的会话、按拍档隔离并经 model.context 贡献生效（不污染 PLUME.md），
// 配置页的增删改与并发保护、开关关掉后不记也不注入记忆，以及会话不再拿到核心的 learn 工具。
package bots

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (e *groupEnv) remember(sessionID, entry, replace string) pluginapi.ToolResult {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := e.h.CallToolContext(ctx, pluginapi.ToolCall{
		Tool:      ToolRemember,
		SessionID: sessionID,
		Input:     mustJSON(e.t, map[string]string{"entry": entry, "replace": replace}),
	})
	if err != nil {
		e.t.Fatalf("remember: %v", err)
	}
	return out.Result
}

func (e *groupEnv) memory(id string) MemoryState {
	e.t.Helper()
	var st MemoryState
	if err := callRPC(e.t, e.h, "s1", RPCMemory, map[string]any{"id": id}, &st); err != nil {
		e.t.Fatalf("memory: %v", err)
	}
	return st
}

func (e *groupEnv) instructions(b Bot) string {
	e.t.Helper()
	if _, err := os.Stat(filepath.Join(e.root, b.ID, "PLUME.md")); !errors.Is(err, os.ErrNotExist) {
		e.t.Fatalf("拍档记忆与角色职责不得写入 PLUME.md: err=%v", err)
	}
	return interceptBotContext(e.t, e.h, b.SessionID)
}

func TestRememberKeepsMemoryPerAgentAndRewritesItsInstructions(t *testing.T) {
	e := newGroupEnv(t, "Fox", "Bob")
	fox, bob := e.bots["Fox"], e.bots["Bob"]

	if res := e.remember("someone-else", "likes tea", ""); !res.IsError || !strings.Contains(res.Content, "partner chat") {
		t.Fatalf("不是拍档的会话应被拒绝: %+v", res)
	}
	if res := e.remember(fox.SessionID, "The user likes short answers.", ""); res.IsError {
		t.Fatalf("remember 失败: %+v", res)
	}
	if res := e.remember(fox.SessionID, "  the user LIKES short answers. ", ""); res.IsError || !strings.Contains(res.Content, "already") {
		t.Fatalf("同样的内容不应重复记: %+v", res)
	}
	if got := e.memory(fox.ID); !got.Enabled || !slices.Equal(got.Entries, []string{"The user likes short answers."}) {
		t.Fatalf("Fox 的记忆不对: %+v", got)
	}
	if got := e.memory(bob.ID); len(got.Entries) != 0 {
		t.Fatalf("记忆不应串到 Bob: %+v", got)
	}
	if md := e.instructions(fox); !strings.Contains(md, "- The user likes short answers.") || !strings.Contains(md, "remember") {
		t.Fatalf("Fox 的 model.context 记忆贡献应列出记得的事:\n%s", md)
	}
	if md := e.instructions(bob); strings.Contains(md, "short answers") {
		t.Fatalf("Bob 的 model.context 记忆贡献不应出现 Fox 的记忆:\n%s", md)
	}

	g := e.createGroup("Team", "Fox", "Bob")
	if res := e.remember(e.member(g, "Fox"), "Meetings are on Monday.", ""); res.IsError {
		t.Fatalf("群里的成员会话也应记到同一个拍档: %+v", res)
	}
	if res := e.remember(fox.SessionID, "Meetings are on Tuesday.", "meetings are on monday."); res.IsError {
		t.Fatalf("replace 应改掉旧的一条: %+v", res)
	}
	if res := e.remember(fox.SessionID, "", "nothing like this"); !res.IsError {
		t.Fatalf("replace 对不上时应报错: %+v", res)
	}
	if res := e.remember(fox.SessionID, "", "The user likes short answers."); res.IsError {
		t.Fatalf("entry 为空时应忘掉那一条: %+v", res)
	}
	if got := e.memory(fox.ID).Entries; !slices.Equal(got, []string{"Meetings are on Tuesday."}) {
		t.Fatalf("改与忘之后的记忆不对: %v", got)
	}
	if res := e.remember(fox.SessionID, strings.Repeat("长", maxMemoryRunes+1), ""); !res.IsError {
		t.Fatalf("超长的一条应被拒绝: %+v", res)
	}
}

func TestMemoryEditsFromSettingsAndToggle(t *testing.T) {
	e := newGroupEnv(t, "Fox")
	fox := e.bots["Fox"]
	set := func(args map[string]any) (MemoryState, error) {
		args["id"] = fox.ID
		var st MemoryState
		err := callRPC(t, e.h, "s1", RPCMemorySet, args, &st)
		return st, err
	}
	if _, err := set(map[string]any{"op": "add", "text": "Prefers Chinese."}); err != nil {
		t.Fatal(err)
	}
	if _, err := set(map[string]any{"op": "add", "text": "Works at night."}); err != nil {
		t.Fatal(err)
	}
	if _, err := set(map[string]any{"op": "edit", "index": 0, "old": "stale text", "text": "x"}); errCode(err) != pluginapi.CodeBusy {
		t.Fatalf("序号对不上时应拒绝，got %v", err)
	}
	st, err := set(map[string]any{"op": "edit", "index": 1, "old": "Works at night.", "text": "Works in the morning."})
	if err != nil || !slices.Equal(st.Entries, []string{"Prefers Chinese.", "Works in the morning."}) {
		t.Fatalf("修改应保持原位: %+v %v", st, err)
	}
	if st, err = set(map[string]any{"op": "delete", "index": 0, "old": "Prefers Chinese."}); err != nil || len(st.Entries) != 1 {
		t.Fatalf("删除失败: %+v %v", st, err)
	}
	if _, err := set(map[string]any{"op": "add", "text": "  "}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("空内容应被拒绝，got %v", err)
	}

	if err := callRPC(t, e.h, "s1", RPCUpdate, map[string]any{"id": fox.ID, "memoryOff": true}, nil); err != nil {
		t.Fatal(err)
	}
	if got := e.memory(fox.ID); got.Enabled || len(got.Entries) != 1 {
		t.Fatalf("关掉后应保留已记的内容但标为关闭: %+v", got)
	}
	if md := e.instructions(fox); strings.Contains(md, "Works in the morning.") || !strings.Contains(md, "关掉了你的记忆") {
		t.Fatalf("关掉后 model.context 贡献不应再列出记忆:\n%s", md)
	}
	if res := e.remember(fox.SessionID, "New fact.", ""); !res.IsError {
		t.Fatalf("关掉后 remember 应拒绝: %+v", res)
	}
	if err := callRPC(t, e.h, "s1", RPCUpdate, map[string]any{"id": fox.ID, "memoryOff": false}, nil); err != nil {
		t.Fatal(err)
	}
	if md := e.instructions(fox); !strings.Contains(md, "- Works in the morning.") {
		t.Fatalf("重新打开后 model.context 贡献应恢复列出记得的事:\n%s", md)
	}

	if err := callRPC(t, e.h, "s1", RPCDelete, map[string]any{"id": fox.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if raw, found := e.h.StoreValue(memoryKey(fox.ID)); found {
		t.Fatalf("删除拍档后应清掉它的记忆: %s", raw)
	}
}

func TestAgentSessionsDoNotGetCoreLearnTool(t *testing.T) {
	e := newGroupEnv(t, "Fox", "Bob")
	e.createGroup("Team", "Fox", "Bob")
	e.fake.mu.Lock()
	launches := slices.Clone(e.fake.launches)
	e.fake.mu.Unlock()
	if len(launches) != 4 {
		t.Fatalf("应有两个私聊加两个群成员会话，got %d", len(launches))
	}
	for _, l := range launches {
		if !slices.Equal(l.ToolDenylist, []string{"learn"}) {
			t.Fatalf("拍档的会话都应屏蔽 learn: %+v", l)
		}
	}
}

func TestRememberChangeLimits(t *testing.T) {
	full := make([]string, maxMemoryEntries)
	for i := range full {
		full[i] = "fact " + strings.Repeat("x", i+1)
	}
	if _, _, err := rememberChange(full, "one more", ""); err == nil {
		t.Fatal("记满后应拒绝新增")
	}
	next, _, err := rememberChange(full, "replacement", full[3])
	if err != nil || len(next) != maxMemoryEntries || next[3] != "replacement" {
		t.Fatalf("记满时仍可替换: %v %v", err, next[3])
	}
	if got, _, _ := rememberChange([]string{"a", "b"}, "b", "a"); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("替换成已有内容时应只删旧条: %v", got)
	}
}
