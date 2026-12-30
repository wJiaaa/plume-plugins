package bots

import (
	"testing"

	"github.com/wJiaaa/plume/pkg/pluginapi"
)

// listOrders 读出全部拍档与群组的左栏位置。
func (e *groupEnv) listOrders() (bots, groups map[string]int) {
	e.t.Helper()
	var bl struct{ Bots []Bot }
	if err := callRPC(e.t, e.h, "s1", RPCList, map[string]any{}, &bl); err != nil {
		e.t.Fatalf("list bots: %v", err)
	}
	var gl struct{ Groups []Group }
	if err := callRPC(e.t, e.h, "s1", RPCGroupList, map[string]any{}, &gl); err != nil {
		e.t.Fatalf("list groups: %v", err)
	}
	bots, groups = map[string]int{}, map[string]int{}
	for _, b := range bl.Bots {
		bots[b.ID] = b.Order
	}
	for _, g := range gl.Groups {
		groups[g.ID] = g.Order
	}
	return bots, groups
}

func (e *groupEnv) readGroupRecord(id string) Group {
	e.t.Helper()
	var gl struct{ Groups []Group }
	if err := callRPC(e.t, e.h, "s1", RPCGroupList, map[string]any{}, &gl); err != nil {
		e.t.Fatalf("list groups: %v", err)
	}
	for _, g := range gl.Groups {
		if g.ID == id {
			return g
		}
	}
	e.t.Fatalf("群 %s 不在列表里", id)
	return Group{}
}

func TestReorderWritesSidebarPositions(t *testing.T) {
	env := newGroupEnv(t, "狐", "猫", "熊")
	g1 := env.createGroup("周会", "狐", "猫")
	g2 := env.createGroup("发布", "猫", "熊")
	fox, cat, bear := env.bots["狐"].ID, env.bots["猫"].ID, env.bots["熊"].ID

	if err := callRPC(t, env.h, "s1", RPCReorder, map[string]any{"kind": "bots", "ids": []string{bear, " " + fox, bear, ""}}, nil); err != nil {
		t.Fatalf("reorder bots: %v", err)
	}
	if err := callRPC(t, env.h, "s1", RPCReorder, map[string]any{"kind": "groups", "ids": []string{g2.ID, g1.ID}}, nil); err != nil {
		t.Fatalf("reorder groups: %v", err)
	}
	bots, groups := env.listOrders()
	// 重复的 ID 只算第一次，空白去掉；没拖到的猫保持 0。
	if bots[bear] != 1 || bots[fox] != 2 || bots[cat] != 0 {
		t.Fatalf("拍档位置不对：%v", bots)
	}
	if groups[g2.ID] != 1 || groups[g1.ID] != 2 {
		t.Fatalf("群组位置不对：%v", groups)
	}

	err := callRPC(t, env.h, "s1", RPCReorder, map[string]any{"kind": "skills", "ids": []string{fox}}, nil)
	if errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("未知的 kind 应报参数错误，got %v", err)
	}
}

func TestArchivedGroupComesBackWhenUserSends(t *testing.T) {
	env := newGroupEnv(t, "狐", "猫")
	g := env.createGroup("周会", "狐", "猫")
	if err := callRPC(t, env.h, "s1", RPCGroupUpdate, map[string]any{"id": g.ID, "archived": true}, nil); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if !env.readGroupRecord(g.ID).Archived {
		t.Fatal("归档后群记录应带 archived")
	}
	env.send(g, "@狐 在吗")
	if env.readGroupRecord(g.ID).Archived {
		t.Fatal("用户在群里发消息后应自动取消归档")
	}
	env.fake.finish(env.fake.awaitStart(t), "在")
	env.messages(g, 2)
}
