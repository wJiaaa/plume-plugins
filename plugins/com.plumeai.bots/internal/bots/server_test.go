// server_test.go 验证「拍档」插件的清单、新建/修改/删除全链路、目录文件内容、失败回滚与变化通知。
package bots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

type fakeSessions struct {
	mu           sync.Mutex
	launches     []pluginapi.SubsessionLaunchRequest
	writes       []string
	peerInbounds map[string]string
	launchErr    error
}

func (f *fakeSessions) launch(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.launchErr != nil {
		return pluginapi.CapabilityResult{}, f.launchErr
	}
	var in pluginapi.SubsessionLaunchRequest
	if err := json.Unmarshal(req.Payload, &in); err != nil {
		return pluginapi.CapabilityResult{}, err
	}
	f.launches = append(f.launches, in)
	sid := fmt.Sprintf("sess-bot-%d", len(f.launches))
	raw, _ := json.Marshal(pluginapi.SubsessionLaunchResponse{OK: true, SessionID: sid, CWD: in.CWD})
	return pluginapi.CapabilityResult{Data: raw}, nil
}

func (f *fakeSessions) write(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, req.Action+":"+req.SessionID)
	if req.Action == "set_peer_inbound" {
		var in struct {
			SessionID   string `json:"sessionId"`
			PeerInbound string `json:"peerInbound"`
		}
		if json.Unmarshal(req.Payload, &in) == nil {
			if f.peerInbounds == nil {
				f.peerInbounds = map[string]string{}
			}
			sid := in.SessionID
			if sid == "" {
				sid = req.SessionID
			}
			f.peerInbounds[sid] = in.PeerInbound
		}
	}
	return pluginapi.CapabilityResult{Data: json.RawMessage(`{"ok":true}`)}, nil
}

func newHarness(t *testing.T, homeRoot string, fake *fakeSessions) *plugintest.Harness {
	t.Helper()
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID}, Options{HomeRoot: homeRoot})
	return plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, fake.launch),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsWrite, fake.write),
	)
}

func callRPC(t *testing.T, h *plugintest.Harness, surface, method string, args any, out any) error {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := h.CallUIRPC(pluginapi.UIRPCRequest{SurfaceID: surface, Method: method, Args: raw})
	if err != nil {
		return err
	}
	if out != nil {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			t.Fatalf("decode %s result: %v", method, err)
		}
	}
	return nil
}

func errCode(err error) pluginapi.Code {
	var apiErr *pluginapi.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func TestManifestDeclaresPageSidebarAndScopedCapabilities(t *testing.T) {
	m := buildManifest(normalizeIdentity(pluginapi.Identity{}))
	if m.ID != PluginID || m.Runtime != pluginapi.RuntimeNativeBin || m.API != pluginapi.V2_15Range {
		t.Fatalf("清单身份异常: id=%q runtime=%q api=%+v", m.ID, m.Runtime, m.API)
	}
	if len(m.Roles) != 2 || m.Roles[0].ID != RoleDMID || m.Roles[1].ID != RoleGroupMemberID {
		t.Fatalf("拍档清单应声明 dm 与 group-member 角色: %+v", m.Roles)
	}
	if len(m.Interceptors) != 1 || m.Interceptors[0].Hook != pluginapi.InterceptModelContext {
		t.Fatalf("拍档清单应声明 model.context 拦截器: %+v", m.Interceptors)
	}
	if len(m.UISlots) != 3 ||
		m.UISlots[0].Kind != pluginapi.UISlotPage || m.UISlots[0].ID != RailPageID || !m.UISlots[0].HandlesOwnedSessionLinks ||
		m.UISlots[1].Kind != pluginapi.UISlotPageHeader || m.UISlots[1].ID != HeaderSlotID || m.UISlots[1].PageID != RailPageID ||
		m.UISlots[2].Kind != pluginapi.UISlotPageSidebar || m.UISlots[2].ID != SidebarSlotID || m.UISlots[2].PageID != RailPageID {
		t.Fatalf("槽位声明异常: %+v", m.UISlots)
	}
	if obs, drafts := pluginapi.ResolveSessionObserve(m.Capabilities); obs != pluginapi.SessionObserveOwned || !drafts {
		t.Fatalf("拍档清单应声明 session.observe=owned-drafts: observe=%q drafts=%v", obs, drafts)
	}
	if page := m.UISlots[0]; page.DefaultNavSlot != pluginapi.NavSlotShortcutList || page.NavPlacement != "" {
		t.Fatalf("入口应默认出现在快捷列表、且不锁定位置，用户可以挪走: %+v", page)
	}
	for _, c := range m.Capabilities {
		if c.Name == pluginapi.CapSessionsWrite && c.Scope != "owned-lifecycle" {
			t.Fatalf("sessions.write 必须限定为 owned-lifecycle，got=%q", c.Scope)
		}
		if c.Name == pluginapi.CapSessionsRead && c.Scope != "owned" {
			t.Fatalf("sessions.read 必须限定为 owned，got=%q", c.Scope)
		}
	}
}

func TestCreateWritesHomeLaunchesSessionAndStoresRecord(t *testing.T) {
	root := t.TempDir()
	fake := &fakeSessions{}
	h := newHarness(t, root, fake)

	var created struct{ Bot Bot }
	err := callRPC(t, h, "s1", RPCCreate, map[string]any{
		"name": "  狐狸 \n", "avatar": "fox", "description": "帮我看代码",
		"instructions": "回答要简短。\r\n先给结论。", "permission": "ask", "model": "opus",
	}, &created)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	b := created.Bot
	if !validBotID(b.ID) || b.Name != "狐狸" || b.SessionID != "sess-bot-1" || b.Instructions != "回答要简短。\n先给结论。" {
		t.Fatalf("新建记录异常: %+v", b)
	}
	if len(fake.launches) != 1 {
		t.Fatalf("应只建一个私聊会话，got=%d", len(fake.launches))
	}
	l := fake.launches[0]
	home := filepath.Join(root, b.ID)
	if l.CWD != home || l.Owner != SessionOwnerID || l.Title != "狐狸" || l.Model != "opus" || l.ParentSessionID != "" {
		t.Fatalf("launch 请求异常: %+v", l)
	}
	if _, err := os.Stat(filepath.Join(home, "PLUME.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("拍档角色职责已迁出 PLUME.md，不应再写入 PLUME.md: err=%v", err)
	}
	if cfg := readFile(t, filepath.Join(home, ".plume", "config.json")); !strings.Contains(cfg, `"permissionMode": "ask"`) {
		t.Fatalf("config.json 未写入权限: %s", cfg)
	}
	ctxText := interceptBotContext(t, h, b.SessionID)
	for _, want := range []string{"# 狐狸", "「狐狸」", "> 帮我看代码", "回答要简短。\n先给结论。"} {
		if !strings.Contains(ctxText, want) {
			t.Fatalf("model.context 贡献缺少 %q:\n%s", want, ctxText)
		}
	}

	var listed struct{ Bots []Bot }
	if err := callRPC(t, h, "s1", RPCList, map[string]any{}, &listed); err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(listed.Bots) != 1 || listed.Bots[0].ID != b.ID || listed.Bots[0].Instructions != "" {
		t.Fatalf("列表应含新记录且不带指令正文: %+v", listed.Bots)
	}
	var got struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCGet, map[string]string{"id": b.ID}, &got); err != nil || got.Bot.Instructions != b.Instructions {
		t.Fatalf("get 应返回完整指令: err=%v bot=%+v", err, got.Bot)
	}
}

func TestCreateRejectsBadInputAndMissingHome(t *testing.T) {
	fake := &fakeSessions{}
	h := newHarness(t, t.TempDir(), fake)
	for name, args := range map[string]map[string]any{
		"缺名字":     {"avatar": "fox", "model": "opus"},
		"空名字":     {"name": "  ", "avatar": "fox", "model": "opus"},
		"坏头像":     {"name": "a", "avatar": "../x", "model": "opus"},
		"坏权限":     {"name": "a", "avatar": "fox", "model": "opus", "permission": "full"},
		"禁bypass": {"name": "a", "avatar": "fox", "model": "opus", "permission": "bypass"},
		"名字过长":    {"name": strings.Repeat("长", maxNameRunes+1), "avatar": "fox", "model": "opus"},
		"缺模型":     {"name": "a", "avatar": "fox"},
		"空模型":     {"name": "a", "avatar": "fox", "model": "  "},
	} {
		if err := callRPC(t, h, "s1", RPCCreate, args, nil); errCode(err) != pluginapi.CodeInvalidArgument {
			t.Fatalf("%s 应返回参数错误，got=%v", name, err)
		}
	}
	noHome := newHarness(t, "", fake)
	if err := callRPC(t, noHome, "s1", RPCCreate, map[string]any{"name": "a", "avatar": "fox", "model": "opus"}, nil); errCode(err) != pluginapi.CodeDependencyMissing {
		t.Fatalf("未配置目录时应返回 dependency_missing，got=%v", err)
	}
	if len(fake.launches) != 0 {
		t.Fatalf("参数错误时不应建会话，got=%d", len(fake.launches))
	}
}

func TestCreateRollsBackHomeWhenLaunchFails(t *testing.T) {
	root := t.TempDir()
	fake := &fakeSessions{launchErr: pluginapi.NewError(pluginapi.CodeBusy, "busy")}
	h := newHarness(t, root, fake)
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "a", "avatar": "fox", "model": "opus"}, nil); err == nil {
		t.Fatal("launch 失败时新建应报错")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatalf("launch 失败后应删掉刚建的目录: err=%v entries=%d", err, len(entries))
	}
	var listed struct{ Bots []Bot }
	if err := callRPC(t, h, "s1", RPCList, nil, &listed); err != nil || len(listed.Bots) != 0 {
		t.Fatalf("launch 失败后不应留下记录: err=%v bots=%+v", err, listed.Bots)
	}
}

func TestUpdatePatchesFieldsAndRewritesFiles(t *testing.T) {
	root := t.TempDir()
	h := newHarness(t, root, &fakeSessions{})
	var created struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{
		"name": "狐狸", "avatar": "fox", "model": "opus", "instructions": "保留这段指令", "permission": "ask",
	}, &created); err != nil {
		t.Fatalf("create: %v", err)
	}
	id := created.Bot.ID

	// 只改名字时，指令和权限保持不变。
	var updated struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{"id": id, "name": "小狐"}, &updated); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if updated.Bot.Name != "小狐" || updated.Bot.Instructions != "保留这段指令" || updated.Bot.Permission != PermissionAsk {
		t.Fatalf("局部修改不应影响其他字段: %+v", updated.Bot)
	}
	if _, err := os.Stat(filepath.Join(root, id, "PLUME.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("改名后不应生成 PLUME.md: err=%v", err)
	}
	ctxText := interceptBotContext(t, h, updated.Bot.SessionID)
	if !strings.Contains(ctxText, "# 小狐") || !strings.Contains(ctxText, "保留这段指令") {
		t.Fatalf("改名后 model.context 贡献未同步更新:\n%s", ctxText)
	}

	// 验证用户手写的 PLUME.md 绝不会被 writeHome 触碰或覆盖。
	userInstructionsPath := filepath.Join(root, id, "PLUME.md")
	if err := os.WriteFile(userInstructionsPath, []byte("# User custom project notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{"id": id, "name": "小狐"}, nil); err != nil {
		t.Fatalf("preserve user PLUME.md update: %v", err)
	}
	if got := readFile(t, userInstructionsPath); !strings.Contains(got, "User custom project notes") {
		t.Fatalf("用户手写 PLUME.md 绝不可被删除或覆盖: %q", got)
	}

	// 改回跟随全局时 config.json 不再写 permissionMode。
	if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{"id": id, "permission": ""}, nil); err != nil {
		t.Fatalf("permission: %v", err)
	}
	if cfg := readFile(t, filepath.Join(root, id, ".plume", "config.json")); strings.Contains(cfg, "permissionMode") {
		t.Fatalf("跟随全局时不应写 permissionMode: %s", cfg)
	}

	// 置顶、静音与换模型只改各自的字段；模型不能清空。
	var flags struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{"id": id, "pinned": true, "muted": true, "model": "sonnet"}, &flags); err != nil {
		t.Fatalf("pin/mute: %v", err)
	}
	if !flags.Bot.Pinned || !flags.Bot.Muted || flags.Bot.Model != "sonnet" || flags.Bot.Name != "小狐" {
		t.Fatalf("置顶、静音或模型没写进记录: %+v", flags.Bot)
	}
	if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{"id": id, "model": " "}, nil); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("模型不能改成空，got=%v", err)
	}

	if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{"id": "b000000000000", "name": "x"}, nil); errCode(err) != pluginapi.CodeNotFound {
		t.Fatalf("未知拍档应返回 not_found，got=%v", err)
	}
	if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{"id": id, "avatar": "Fox!"}, nil); errCode(err) != pluginapi.CodeInvalidArgument {
		t.Fatalf("坏头像应返回参数错误，got=%v", err)
	}
}

func TestDeleteRemovesRecordArchivesSessionAndKeepsHome(t *testing.T) {
	root := t.TempDir()
	fake := &fakeSessions{}
	h := newHarness(t, root, fake)
	var created struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "狐狸", "avatar": "fox", "model": "opus"}, &created); err != nil {
		t.Fatalf("create: %v", err)
	}
	var res DeleteResult
	if err := callRPC(t, h, "s1", RPCDelete, map[string]string{"id": created.Bot.ID}, &res); err != nil || !res.OK || !res.Archived {
		t.Fatalf("delete: err=%v res=%+v", err, res)
	}
	if strings.Join(fake.writes, ",") != "stop:sess-bot-1,archive:sess-bot-1" {
		t.Fatalf("删除应先停止再归档私聊会话: %v", fake.writes)
	}
	if _, err := os.Stat(filepath.Join(root, created.Bot.ID, ".plume", "config.json")); err != nil {
		t.Fatalf("删除后目录与配置应保留: %v", err)
	}
	var listed struct{ Bots []Bot }
	if err := callRPC(t, h, "s1", RPCList, nil, &listed); err != nil || len(listed.Bots) != 0 {
		t.Fatalf("删除后列表应为空: err=%v bots=%+v", err, listed.Bots)
	}
	if err := callRPC(t, h, "s1", RPCDelete, map[string]string{"id": created.Bot.ID}, nil); errCode(err) != pluginapi.CodeNotFound {
		t.Fatalf("重复删除应返回 not_found，got=%v", err)
	}
}

func TestMutationsNotifyOtherMountedSurfacesOnly(t *testing.T) {
	h := newHarness(t, t.TempDir(), &fakeSessions{})
	for _, req := range []pluginapi.UIMountRequest{
		{SurfaceID: "page", SlotID: RailPageID, Kind: pluginapi.UISlotPage, MountSeq: 1},
		{SurfaceID: "side", SlotID: SidebarSlotID, Kind: pluginapi.UISlotPageSidebar, MountSeq: 2},
	} {
		if err := h.MountUI(req); err != nil {
			t.Fatalf("mount %s: %v", req.SurfaceID, err)
		}
	}
	if err := callRPC(t, h, "page", RPCCreate, map[string]any{"name": "狐狸", "avatar": "fox", "model": "opus"}, nil); err != nil {
		t.Fatalf("create: %v", err)
	}
	pubs := waitPublished(t, h, 1)
	if pubs[0].SurfaceID != "side" || pubs[0].Event != EventChanged || pubs[0].MountSeq != 2 || pubs[0].Revision != 1 {
		t.Fatalf("应只通知另一个已挂载界面: %+v", pubs)
	}

	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: "side", MountSeq: 2}); err != nil {
		t.Fatalf("unmount: %v", err)
	}
	if err := callRPC(t, h, "page", RPCList, nil, nil); err != nil {
		t.Fatalf("list: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := len(h.PublishedUIs()); n != 1 {
		t.Fatalf("卸载后与只读调用都不应再推送，got=%d", n)
	}
}

func waitPublished(t *testing.T, h *plugintest.Harness, n int) []pluginapi.UIPublishBody {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		pubs := h.PublishedUIs()
		if len(pubs) >= n {
			return pubs
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 %d 条推送超时，got=%d", n, len(pubs))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func interceptBotContext(t *testing.T, h *plugintest.Harness, sessionID string) string {
	t.Helper()
	resp, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptModelContext,
		Phase:     pluginapi.PhaseBefore,
		SessionID: sessionID,
		Payload:   json.RawMessage(`{"sessionId":"` + sessionID + `"}`),
	})
	if err != nil {
		t.Fatalf("InterceptModelContext(%s): %v", sessionID, err)
	}
	patch, err := pluginapi.DecodeModelContextPatch(resp.Patch)
	if err != nil {
		t.Fatalf("DecodeModelContextPatch(%s): %v raw=%s", sessionID, err, string(resp.Patch))
	}
	parts := make([]string, 0, len(patch.Upsert))
	for _, c := range patch.Upsert {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n\n")
}

func TestRenderRoleDutyFollowsLocaleAndOmitsEmptyParts(t *testing.T) {
	b := Bot{ID: "b000000000001", Name: "Fox"}
	en := renderRoleDuty(b, "en-US")
	if !strings.Contains(en, "You are \"Fox\"") || strings.Contains(en, "> ") {
		t.Fatalf("英文模板异常:\n%s", en)
	}
	// 「智能体」在主干里指子智能体，人设里自称错了，模型会在对话里把自己说成子智能体。
	if !strings.Contains(en, "a partner the user created in Plume") || strings.Contains(strings.ToLower(en), "agent") {
		t.Fatalf("英文人设应自称 partner、不出现 agent:\n%s", en)
	}
	zh := renderRoleDuty(b, "")
	if !strings.Contains(zh, "你是「Fox」") {
		t.Fatalf("默认应使用中文模板:\n%s", zh)
	}
	if !strings.Contains(zh, "创建的拍档") || strings.Contains(zh, "智能体") {
		t.Fatalf("中文人设应自称拍档、不出现智能体:\n%s", zh)
	}
	if got := singleLine(" a\n\tb  c "); got != "a b c" {
		t.Fatalf("singleLine 应折叠空白，got=%q", got)
	}
}

func TestBotLongInstructionsAndLargeMemoryUseMultiChunkAndThinIndex(t *testing.T) {
	fake := &fakeSessions{}
	h := newHarness(t, t.TempDir(), fake)
	longInst := strings.Repeat("严谨核对每一条边界条件并附带出处。", 1000) + "TAIL_MARKER_20K"
	var created struct{ Bot Bot }
	if err := callRPC(t, h, "page", RPCCreate, map[string]any{
		"name":         "长指令拍档",
		"avatar":       "fox",
		"model":        "m1",
		"instructions": longInst,
	}, &created); err != nil {
		t.Fatalf("create bot: %v", err)
	}
	if len(fake.launches) != 1 || fake.launches[0].Role != RoleDMID {
		t.Fatalf("私聊拍档启动应显式携带 Role=%q，实际 %+v", RoleDMID, fake.launches)
	}

	// 1. 超过 8 KiB 的显式用户指令按 <= 8 KiB 多段 UTF-8 无损发出，尾部标记绝不被静默裁掉。
	resp, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptModelContext,
		Phase:     pluginapi.PhaseBefore,
		SessionID: created.Bot.SessionID,
		Payload:   json.RawMessage(`{"sessionId":"` + created.Bot.SessionID + `"}`),
	})
	if err != nil {
		t.Fatalf("InterceptModelContext: %v", err)
	}
	patch, err := pluginapi.DecodeModelContextPatch(resp.Patch)
	if err != nil {
		t.Fatalf("DecodeModelContextPatch: %v", err)
	}
	var dutyJoined strings.Builder
	dutyChunks := 0
	for _, c := range patch.Upsert {
		if len(c.Text) > pluginapi.MaxContextContributionBytes {
			t.Fatalf("单段贡献超出 8 KiB 上限: key=%s len=%d", c.Key, len(c.Text))
		}
		if c.Key == ContextKeyRoleDuty || strings.HasPrefix(c.Key, ContextKeyRoleDuty+".") {
			dutyChunks++
			dutyJoined.WriteString(c.Text)
		}
	}
	if dutyChunks < 3 || !strings.Contains(dutyJoined.String(), "TAIL_MARKER_20K") {
		t.Fatalf("20k 字以内用户长指令应完整分片送达，chunks=%d hasTail=%v", dutyChunks, strings.Contains(dutyJoined.String(), "TAIL_MARKER_20K"))
	}

	// 2. 缩短指令后，旧的尾部 chunk 键应通过 patch.Remove 清理，避免残留旧段落。
	if err := callRPC(t, h, "page", RPCUpdate, map[string]any{
		"id":           created.Bot.ID,
		"instructions": "简短指令",
	}, nil); err != nil {
		t.Fatalf("update bot: %v", err)
	}
	shrinkPayload, _ := json.Marshal(pluginapi.ModelContextView{
		SessionID: created.Bot.SessionID,
		OwnSections: []pluginapi.ContextSectionView{
			{Key: ContextKeyRoleDuty},
			{Key: ContextKeyRoleDuty + ".2"},
			{Key: ContextKeyRoleDuty + ".3"},
		},
	})
	shrinkResp, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptModelContext,
		Phase:     pluginapi.PhaseBefore,
		SessionID: created.Bot.SessionID,
		Payload:   shrinkPayload,
	})
	if err != nil {
		t.Fatalf("InterceptModelContext after shrink: %v", err)
	}
	shrinkPatch, err := pluginapi.DecodeModelContextPatch(shrinkResp.Patch)
	if err != nil {
		t.Fatalf("DecodeModelContextPatch after shrink: %v", err)
	}
	if !slices.Contains(shrinkPatch.Remove, ContextKeyRoleDuty+".2") || !slices.Contains(shrinkPatch.Remove, ContextKeyRoleDuty+".3") {
		t.Fatalf("指令缩短后应移除旧分段键，实际 Remove=%v", shrinkPatch.Remove)
	}

	// 3. 超过 8 KiB 的大体积拍档私人记忆按 <= 8 KiB 多段无损发出，包含首末全部条目且不引用未注册/未授权的 memory://role URI。
	for i := range 25 {
		text := fmt.Sprintf("第 %02d 条偏好：%s", i+1, strings.Repeat("详细约定内容", 30))
		if err := callRPC(t, h, "page", RPCMemorySet, map[string]any{
			"id": created.Bot.ID, "op": "add", "text": text,
		}, nil); err != nil {
			t.Fatalf("add memory %d: %v", i, err)
		}
	}
	memResp, err := h.Intercept(pluginapi.HookInterceptRequest{
		Hook:      pluginapi.InterceptModelContext,
		Phase:     pluginapi.PhaseBefore,
		SessionID: created.Bot.SessionID,
		Payload:   json.RawMessage(`{"sessionId":"` + created.Bot.SessionID + `"}`),
	})
	if err != nil {
		t.Fatalf("InterceptModelContext large memory: %v", err)
	}
	memPatch, err := pluginapi.DecodeModelContextPatch(memResp.Patch)
	if err != nil {
		t.Fatalf("DecodeModelContextPatch large memory: %v", err)
	}
	var memJoined strings.Builder
	memChunks := 0
	for _, c := range memPatch.Upsert {
		if len(c.Text) > pluginapi.MaxContextContributionBytes {
			t.Fatalf("记忆单段超出 8 KiB 上限: key=%s len=%d", c.Key, len(c.Text))
		}
		if c.Key == ContextKeyMemory || strings.HasPrefix(c.Key, ContextKeyMemory+".") {
			memChunks++
			memJoined.WriteString(c.Text)
		}
	}
	memAll := memJoined.String()
	if memChunks < 2 || !strings.Contains(memAll, "第 01 条偏好") || !strings.Contains(memAll, "第 25 条偏好") || strings.Contains(memAll, "memory://role") {
		t.Fatalf("大体积私人记忆应多段完整发出且不输出无效 memory://role，chunks=%d textLen=%d", memChunks, len(memAll))
	}

	// 4. 超出分段绝对上限时，末段必须附带显式可见截断提示，严禁静默丢弃。
	clipped := splitContributionChunksUTF8(ContextKeyMemory, strings.Repeat("超长测试记忆段落。", 5000), pluginapi.MaxContextContributionBytes, 2, false)
	if len(clipped) != 2 || !strings.Contains(clipped[1].Text, "[已截断：超出上下文分段上限") {
		t.Fatalf("超出分段上限必须输出显式截断提示，got chunks=%d tail=%q", len(clipped), clipped[len(clipped)-1].Text)
	}
}

func TestBotAllowPeerContactDefaultsOffAndSetsModeParity(t *testing.T) {
	env := &fakeSessions{}
	h := newHarness(t, t.TempDir(), env)

	var createdOff struct{ Bot Bot }
	if err := callRPC(t, h, "page", RPCCreate, map[string]any{
		"name": "Silent", "avatar": "bot", "model": "anthropic/claude",
	}, &createdOff); err != nil {
		t.Fatalf("create default bot: %v", err)
	}
	if createdOff.Bot.AllowPeerContact {
		t.Fatal("AllowPeerContact must default to false")
	}
	if got := env.launches[len(env.launches)-1].PeerInbound; got != "" {
		t.Fatalf("default bot launch must omit PeerInbound, got %q", got)
	}
	if seatStartPeerInbound(createdOff.Bot) != "refuse" {
		t.Fatalf("default bot start PeerInbound must be refuse, got %q", seatStartPeerInbound(createdOff.Bot))
	}

	var createdOn struct{ Bot Bot }
	if err := callRPC(t, h, "page", RPCCreate, map[string]any{
		"name": "Reachable", "avatar": "bot", "model": "anthropic/claude", "allowPeerContact": true,
	}, &createdOn); err != nil {
		t.Fatalf("create opted-in bot: %v", err)
	}
	if !createdOn.Bot.AllowPeerContact {
		t.Fatal("expected AllowPeerContact=true after create")
	}
	if got := env.launches[len(env.launches)-1].PeerInbound; got != "mode_parity" {
		t.Fatalf("opted-in bot launch must set PeerInbound=mode_parity, got %q", got)
	}
	if seatStartPeerInbound(createdOn.Bot) != "mode_parity" {
		t.Fatalf("opted-in bot start PeerInbound must be mode_parity, got %q", seatStartPeerInbound(createdOn.Bot))
	}

	// 存量默认关闭拍档拉进群组后，在设置页开启 AllowPeerContact 须立即把私聊会话与群席位会话同步为 mode_parity；
	// 再次关闭须立即把两处存量会话收紧为 refuse。
	var grpOut struct{ Group Group }
	if err := callRPC(t, h, "page", RPCGroupCreate, map[string]any{
		"name": "Dev Squad", "members": []string{createdOff.Bot.ID, createdOn.Bot.ID},
	}, &grpOut); err != nil {
		t.Fatalf("create group for default bot: %v", err)
	}
	groupSeatSID := grpOut.Group.Members[0].SessionID
	var enabledOff struct{ Bot Bot }
	if err := callRPC(t, h, "page", RPCUpdate, map[string]any{
		"id": createdOff.Bot.ID, "allowPeerContact": true,
	}, &enabledOff); err != nil {
		t.Fatalf("enable AllowPeerContact on existing bot: %v", err)
	}
	if env.peerInbounds[createdOff.Bot.SessionID] != "mode_parity" || env.peerInbounds[groupSeatSID] != "mode_parity" {
		t.Fatalf("expected existing DM & group sessions synced to mode_parity, got %+v", env.peerInbounds)
	}

	var updated struct{ Bot Bot }
	if err := callRPC(t, h, "page", RPCUpdate, map[string]any{
		"id": createdOff.Bot.ID, "allowPeerContact": false,
	}, &updated); err != nil {
		t.Fatalf("update bot AllowPeerContact=false: %v", err)
	}
	if updated.Bot.AllowPeerContact || seatStartPeerInbound(updated.Bot) != "refuse" {
		t.Fatalf("expected AllowPeerContact=false after update, got %+v", updated.Bot)
	}
	if env.peerInbounds[createdOff.Bot.SessionID] != "refuse" || env.peerInbounds[groupSeatSID] != "refuse" {
		t.Fatalf("expected existing DM & group sessions immediately revoked to refuse, got %+v", env.peerInbounds)
	}
}
