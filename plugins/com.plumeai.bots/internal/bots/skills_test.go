// skills_test.go 验证技能：propose_skill 的会话校验与草稿落盘、确认/丢弃/启停的目录变化、列表计数与工具登记。
package bots

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

func (e *groupEnv) propose(sessionID, name, desc, content string) pluginapi.ToolResult {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := e.h.CallToolContext(ctx, pluginapi.ToolCall{
		Tool:      ToolProposeSkill,
		SessionID: sessionID,
		Input:     mustJSON(e.t, map[string]string{"name": name, "description": desc, "content": content}),
	})
	if err != nil {
		e.t.Fatalf("propose_skill: %v", err)
	}
	return out.Result
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (e *groupEnv) skills(method string, args map[string]any) SkillsResult {
	e.t.Helper()
	var res SkillsResult
	if err := callRPC(e.t, e.h, "s1", method, args, &res); err != nil {
		e.t.Fatalf("%s: %v", method, err)
	}
	return res
}

func TestProposeSkillDraftThenAcceptToggleAndReject(t *testing.T) {
	e := newGroupEnv(t, "Fox", "Bob")
	fox := e.bots["Fox"]

	if res := e.propose("someone-else", "weekly-report", "Write the weekly report.", "1. Collect"); !res.IsError || !strings.Contains(res.Content, "partner chat") {
		t.Fatalf("非 Bots 会话应被拒绝: %+v", res)
	}
	if res := e.propose(fox.SessionID, "Weekly Report", "x", "y"); !res.IsError {
		t.Fatalf("非法名字应被拒绝: %+v", res)
	}
	desc := "Write the weekly report: collect 'done' items, then #summarize."
	if res := e.propose(fox.SessionID, "weekly-report", desc+"\n", "1. Collect\n2. Summarize\n"); res.IsError {
		t.Fatalf("propose_skill 失败: %+v", res)
	}
	raw, err := os.ReadFile(filepath.Join(e.root, fox.ID, ".plume", "skill-drafts", "weekly-report", "SKILL.md"))
	if err != nil || !strings.HasPrefix(string(raw), "---\nname: weekly-report\ndescription: 'Write the weekly report: collect ''done''") {
		t.Fatalf("草稿文件异常: err=%v\n%s", err, raw)
	}

	var list struct {
		Bots []struct {
			ID            string `json:"id"`
			PendingSkills int    `json:"pendingSkills"`
		} `json:"bots"`
	}
	if err := callRPC(t, e.h, "s1", RPCList, map[string]any{}, &list); err != nil {
		t.Fatal(err)
	}
	for _, b := range list.Bots {
		if want := map[bool]int{true: 1, false: 0}[b.ID == fox.ID]; b.PendingSkills != want {
			t.Fatalf("待确认数异常: %+v", list.Bots)
		}
	}

	res := e.skills(RPCSkills, map[string]any{"id": fox.ID})
	if len(res.Skills) != 0 || len(res.Drafts) != 1 || res.Drafts[0].Description != desc ||
		res.Drafts[0].Content != "1. Collect\n2. Summarize" || res.Drafts[0].Replaces {
		t.Fatalf("草稿列表异常: %+v", res)
	}

	res = e.skills(RPCSkillDraft, map[string]any{"id": fox.ID, "name": "weekly-report", "accept": true})
	if len(res.Drafts) != 0 || len(res.Skills) != 1 || !res.Skills[0].Enabled || res.Skills[0].Description != desc {
		t.Fatalf("确认后应启用: %+v", res)
	}
	enabledFile := filepath.Join(e.root, fox.ID, ".plume", "skills", "weekly-report", "SKILL.md")
	if _, err := os.Stat(enabledFile); err != nil {
		t.Fatalf("确认后技能应在 .plume/skills: %v", err)
	}

	res = e.skills(RPCSkillSet, map[string]any{"id": fox.ID, "name": "weekly-report", "enabled": false})
	if len(res.Skills) != 1 || res.Skills[0].Enabled {
		t.Fatalf("停用失败: %+v", res)
	}
	if _, err := os.Stat(enabledFile); !os.IsNotExist(err) {
		t.Fatalf("停用后不应留在 .plume/skills: %v", err)
	}

	// 群成员会话也能提；同名草稿标记为替换，确认后启用新版本并清掉停用区里的旧版本。
	g := e.createGroup("群", "Fox", "Bob")
	if res := e.propose(e.member(g, "Fox"), "weekly-report", "A better weekly report.", "v2"); res.IsError {
		t.Fatalf("群成员会话 propose_skill 失败: %+v", res)
	}
	res = e.skills(RPCSkills, map[string]any{"id": fox.ID})
	if len(res.Drafts) != 1 || !res.Drafts[0].Replaces {
		t.Fatalf("同名草稿应标记替换: %+v", res)
	}
	res = e.skills(RPCSkillDraft, map[string]any{"id": fox.ID, "name": "weekly-report", "accept": true})
	if len(res.Skills) != 1 || !res.Skills[0].Enabled || res.Skills[0].Description != "A better weekly report." {
		t.Fatalf("替换后应只有新版本且已启用: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(e.root, fox.ID, ".plume", "skills-off", "weekly-report")); !os.IsNotExist(err) {
		t.Fatalf("停用区的旧版本应被清掉: %v", err)
	}

	if res := e.propose(fox.SessionID, "translate", "Translate between Chinese and English.", "Keep terms."); res.IsError {
		t.Fatal(res.Content)
	}
	res = e.skills(RPCSkillDraft, map[string]any{"id": fox.ID, "name": "translate", "accept": false})
	if len(res.Drafts) != 0 || len(res.Skills) != 1 {
		t.Fatalf("丢弃后草稿应消失: %+v", res)
	}
	if err := callRPC(t, e.h, "s1", RPCSkillDraft, map[string]any{"id": fox.ID, "name": "translate", "accept": true}, nil); errCode(err) != pluginapi.CodeNotFound {
		t.Fatalf("草稿不存在应返回 NotFound，got %v", err)
	}
	if err := callRPC(t, e.h, "s1", RPCSkills, map[string]any{"id": "b000000000000"}, nil); errCode(err) != pluginapi.CodeNotFound {
		t.Fatalf("拍档不存在应返回 NotFound，got %v", err)
	}
}

func TestManualSkillAddEditRenameAndDelete(t *testing.T) {
	e := newGroupEnv(t, "Fox")
	fox := e.bots["Fox"]
	save := func(args map[string]any) error {
		args["id"] = fox.ID
		return callRPC(t, e.h, "s1", RPCSkillSave, args, nil)
	}
	if err := save(map[string]any{"name": "Weekly Report", "description": "d", "content": "c"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("非法名字应被拒绝: %v", err)
	}
	if err := save(map[string]any{"name": "weekly", "description": " ", "content": "c"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("描述为空应被拒绝: %v", err)
	}
	res := e.skills(RPCSkillSave, map[string]any{"id": fox.ID, "name": "weekly", "description": "Weekly notes.\n", "content": " 1. Collect \n"})
	if len(res.Skills) != 1 || !res.Skills[0].Enabled || res.Skills[0].Description != "Weekly notes." || res.Skills[0].Content != "1. Collect" {
		t.Fatalf("手写的技能应直接启用: %+v", res)
	}
	if err := save(map[string]any{"name": "weekly", "description": "d", "content": "c"}); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("新增同名技能应被拒绝: %v", err)
	}
	// 停用后改名改内容：启停不变，目录里的其他文件跟着走。
	e.skills(RPCSkillSet, map[string]any{"id": fox.ID, "name": "weekly", "enabled": false})
	extra := filepath.Join(e.root, fox.ID, ".plume", "skills-off", "weekly", "template.md")
	if err := os.WriteFile(extra, []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = e.skills(RPCSkillSave, map[string]any{"id": fox.ID, "original": "weekly", "name": "weekly-report", "description": "Better.", "content": "v2"})
	if len(res.Skills) != 1 || res.Skills[0].Name != "weekly-report" || res.Skills[0].Enabled || res.Skills[0].Content != "v2" {
		t.Fatalf("改名后应保持停用、内容更新: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(e.root, fox.ID, ".plume", "skills-off", "weekly-report", "template.md")); err != nil {
		t.Fatalf("改名时目录里的其他文件应跟着走: %v", err)
	}
	res = e.skills(RPCSkillDelete, map[string]any{"id": fox.ID, "name": "weekly-report"})
	if len(res.Skills) != 0 {
		t.Fatalf("删除后应没有技能: %+v", res)
	}
	if err := callRPC(t, e.h, "s1", RPCSkillDelete, map[string]any{"id": fox.ID, "name": "weekly-report"}, nil); errCode(err) != pluginapi.CodeNotFound {
		t.Fatalf("删除不存在的技能应返回 NotFound，got %v", err)
	}
}

func TestProposeSkillToolFollowsBotCount(t *testing.T) {
	e := newGroupEnv(t)
	if got := e.h.SyncedTools(); len(got) != 0 {
		t.Fatalf("没有拍档时不应登记工具: %+v", got)
	}
	var res struct{ Bot Bot }
	if err := callRPC(t, e.h, "s1", RPCCreate, map[string]any{"name": "Fox", "avatar": "fox", "model": "opus"}, &res); err != nil {
		t.Fatal(err)
	}
	waitTools(t, e, func(defs []pluginapi.ToolDef) bool {
		return len(defs) == 2 && defs[0].Name == ToolProposeSkill && defs[1].Name == ToolRemember
	})
	if err := callRPC(t, e.h, "s1", RPCDelete, map[string]any{"id": res.Bot.ID}, nil); err != nil {
		t.Fatal(err)
	}
	waitTools(t, e, func(defs []pluginapi.ToolDef) bool { return len(defs) == 0 })
}

func waitTools(t *testing.T, e *groupEnv, ok func([]pluginapi.ToolDef) bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		synced := e.h.SyncedTools()
		if len(synced) > 0 && ok(synced[len(synced)-1]) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("工具登记不符合预期: %+v", synced)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestParseSkillReadsWhatRenderSkillWrites(t *testing.T) {
	desc := `It's "quoted": a # b`
	got, body := parseSkill(renderSkill("x", desc, "Body\n\n- step"))
	if got != desc || body != "Body\n\n- step" {
		t.Fatalf("round trip: desc=%q body=%q", got, body)
	}
	if d, b := parseSkill("\uFEFF---\r\ndescription: \"a \\\"b\\\"\"\r\n---\r\ntext"); d != `a "b"` || b != "text" {
		t.Fatalf("双引号与 CRLF: desc=%q body=%q", d, b)
	}
	if d, b := parseSkill("no front matter"); d != "" || b != "no front matter" {
		t.Fatalf("无头部: desc=%q body=%q", d, b)
	}
}
