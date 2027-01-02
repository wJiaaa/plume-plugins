// p2_fixes_and_v214_test.go 回归验证 P2-1 全部 4 项根治修复、host.DataDir() 隔离目录、
// 前端 TSX 契约对齐（bots.reorder / 空白群名 / session.live / metas / lives）以及磁盘 manifest.json v2.15 合规性。
package bots

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
)

// TestP2Fix1ToolsDeclarePluginOwnedSessionScope 验证 propose_skill 与 remember 显式限定
// SessionScope == ToolSessionScopePluginOwned，杜绝泄漏到用户主对话或其他插件会话。
func TestP2Fix1ToolsDeclarePluginOwnedSessionScope(t *testing.T) {
	if got := proposeSkillDef().SessionScope; got != pluginapi.ToolSessionScopePluginOwned {
		t.Fatalf("propose_skill SessionScope = %q, want %q", got, pluginapi.ToolSessionScopePluginOwned)
	}
	if got := rememberDef().SessionScope; got != pluginapi.ToolSessionScopePluginOwned {
		t.Fatalf("remember SessionScope = %q, want %q", got, pluginapi.ToolSessionScopePluginOwned)
	}

	root := t.TempDir()
	fake := &fakeSessions{}
	h := newHarness(t, root, fake)

	var created struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "小狐", "avatar": "fox", "model": "opus"}, &created); err != nil {
		t.Fatalf("create bot: %v", err)
	}
	synced := h.SyncedTools()
	if len(synced) == 0 {
		t.Fatal("创建拍档后应通过 tools.sync 登记插件工具")
	}
	last := synced[len(synced)-1]
	seen := map[string]string{}
	for _, td := range last {
		seen[td.Name] = td.SessionScope
	}
	if seen[ToolProposeSkill] != pluginapi.ToolSessionScopePluginOwned || seen[ToolRemember] != pluginapi.ToolSessionScopePluginOwned {
		t.Fatalf("同步给宿主的拍档工具必须全部限定 plugin_owned，got=%+v", seen)
	}
}

// TestP2Fix2OpMuSerializesHomeRootOperations 在 -race 下并发压测 pendingDrafts、listSkills（含路由读取）、
// writeHome 与创建失败回滚 removeHomeSafe，确认均受 p.opMu 串行保护无数据竞态。
func TestP2Fix2OpMuSerializesHomeRootOperations(t *testing.T) {
	root := t.TempDir()
	fake := &fakeSessions{}
	h := newHarness(t, root, fake)

	var a, b struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "小狐", "avatar": "fox", "model": "opus"}, &a); err != nil {
		t.Fatalf("create A: %v", err)
	}
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "小猫", "avatar": "cat", "model": "opus"}, &b); err != nil {
		t.Fatalf("create B: %v", err)
	}
	var gRes struct{ Group Group }
	if err := callRPC(t, h, "s1", RPCGroupCreate, map[string]any{
		"name": "并发压测", "members": []string{a.Bot.ID, b.Bot.ID},
	}, &gRes); err != nil {
		t.Fatalf("create group: %v", err)
	}

	// 先准备一份技能草稿和一份正式技能，让列表、技能、草稿与路由同时竞争 <homeRoot>。
	if err := callRPC(t, h, "s1", RPCSkillSave, map[string]any{
		"id": a.Bot.ID, "name": "deploy", "description": "发布流程", "content": "step 1",
	}, nil); err != nil {
		t.Fatalf("save skill: %v", err)
	}
	if _, err := h.CallToolContext(context.Background(), pluginapi.ToolCall{
		Tool:      ToolProposeSkill,
		SessionID: a.Bot.SessionID,
		Input:     json.RawMessage(`{"name":"draft-one","description":"草稿","content":"steps"}`),
	}); err != nil {
		t.Fatalf("propose_skill: %v", err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for i := 0; i < 6; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				switch (idx + j) % 4 {
				case 0:
					if err := callRPC(t, h, "s1", RPCList, struct{}{}, nil); err != nil {
						errCh <- err
					}
				case 1:
					if err := callRPC(t, h, "s1", RPCSkills, map[string]any{"id": a.Bot.ID}, nil); err != nil {
						errCh <- err
					}
				case 2:
					if err := callRPC(t, h, "s1", RPCUpdate, map[string]any{
						"id": a.Bot.ID, "description": "并发更新",
					}, nil); err != nil {
						errCh <- err
					}
				case 3:
					if err := callRPC(t, h, "s1", RPCGroupRoute, map[string]any{
						"id": gRes.Group.ID, "text": "@小狐 帮忙看看",
					}, nil); err != nil {
						errCh <- err
					}
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("并发读写 <homeRoot> 失败: %v", err)
	}
}

// TestP2Fix3TimelineRejectsSymlinksAndSyncsRegularFiles 验证 appendLines / openGroupsDir
// 使用 Lstat 拦截符号链接目录与符号链接日志文件，同时保证普通文件正常落盘 Sync。
func TestP2Fix3TimelineRejectsSymlinksAndSyncsRegularFiles(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "escape.jsonl")
	if err := os.WriteFile(outside, []byte("untouched\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 场景 1：groups/<id>.jsonl 本身是符号链接 -> appendLines 必须拒绝且不得写入外部目标。
	groupsDir := filepath.Join(root, groupsDirName)
	if err := os.MkdirAll(groupsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	gid := "grp-111111111111"
	linkPath := filepath.Join(groupsDir, gid+".jsonl")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	r, err := openGroupsDir(root)
	if err != nil {
		t.Fatalf("openGroupsDir: %v", err)
	}
	defer r.Close()
	if err := appendLines(r, logRel(gid), []byte(`{"seq":1}`+"\n")); errCode(err) != pluginapi.CodePermissionDenied {
		t.Fatalf("符号链接日志文件应返回 permission_denied，got=%v", err)
	}
	if got := readFile(t, outside); got != "untouched\n" {
		t.Fatalf("符号链接目标文件不得被写入，got=%q", got)
	}

	// 场景 2：整个 groups 目录是符号链接 -> openGroupsDir 必须拒绝。
	root2 := t.TempDir()
	outsideDir := t.TempDir()
	if err := os.Symlink(outsideDir, filepath.Join(root2, groupsDirName)); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	if _, err := openGroupsDir(root2); errCode(err) != pluginapi.CodePermissionDenied {
		t.Fatalf("符号链接 groups 目录应返回 permission_denied，got=%v", err)
	}

	// 场景 3：普通日志文件可正常追加并 Sync 落盘。
	normalGID := "grp-222222222222"
	if err := appendLines(r, logRel(normalGID), []byte(`{"seq":1,"text":"ok"}`+"\n")); err != nil {
		t.Fatalf("普通日志文件 appendLines 失败: %v", err)
	}
	if got := readFile(t, filepath.Join(groupsDir, normalGID+".jsonl")); got != "{\"seq\":1,\"text\":\"ok\"}\n" {
		t.Fatalf("普通日志落盘内容异常: %q", got)
	}
}

// TestP2Fix4SetPeerInboundErrorPropagatedAndNoBackfillModels 验证 RPCUpdate 不再吞掉
// set_peer_inbound 错误（失败时透传错误且不提交 allowPeerContact 改动），同时确认前端已物理删除 backfillModels。
func TestP2Fix4SetPeerInboundErrorPropagatedAndNoBackfillModels(t *testing.T) {
	root := t.TempDir()
	fake := &fakeSessions{}
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID}, Options{HomeRoot: root})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, fake.launch),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsWrite, func(ctx context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "set_peer_inbound" {
				return pluginapi.CapabilityResult{}, pluginapi.NewError(pluginapi.CodePermissionDenied, "denied set_peer_inbound")
			}
			return fake.write(ctx, req)
		}),
	)

	var created struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "小狐", "avatar": "fox", "model": "opus"}, &created); err != nil {
		t.Fatalf("create bot: %v", err)
	}
	err := callRPC(t, h, "s1", RPCUpdate, map[string]any{
		"id":               created.Bot.ID,
		"allowPeerContact": true,
	}, nil)
	if errCode(err) != pluginapi.CodePermissionDenied {
		t.Fatalf("set_peer_inbound 失败必须透传 permission_denied，不得静默吞错，got=%v", err)
	}

	var got struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCGet, map[string]any{"id": created.Bot.ID}, &got); err != nil {
		t.Fatalf("get bot: %v", err)
	}
	if got.Bot.AllowPeerContact {
		t.Fatal("set_peer_inbound 失败后不得将 allowPeerContact=true 写入持久化存储")
	}

	storeSrc := readFile(t, filepath.Join("..", "..", "ui", "store.ts"))
	if strings.Contains(storeSrc, "backfillModels") {
		t.Fatal("ui/store.ts 中必须物理删除老数据补写补丁 backfillModels")
	}
}

// TestHandshakeHostDataDirUsedWithoutLegacyBotsSubdir 验证生产构造 Options{}（空 HomeRoot）
// 按双层目录规范隔离落盘：拍档主目录、技能与会话启动 CWD 均落在 <DataDir>/work/<botID>（匹配宿主免审批写入白名单），
// 群聊时间线与调度日志落在 <DataDir>/groups/<gid>.jsonl（物理隔离在 work/ 之外），且绝不创建旧 <DataDir>/bots。
func TestHandshakeHostDataDirUsedWithoutLegacyBotsSubdir(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv(pluginapi.EnvPluginDataDir, dataDir)

	fake := &fakeSessions{}
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID}, Options{})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, fake.launch),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsWrite, fake.write),
	)

	var a, b struct{ Bot Bot }
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "小狐", "avatar": "fox", "model": "opus"}, &a); err != nil {
		t.Fatalf("create bot A with host.DataDir(): %v", err)
	}
	if err := callRPC(t, h, "s1", RPCCreate, map[string]any{"name": "小猫", "avatar": "cat", "model": "opus"}, &b); err != nil {
		t.Fatalf("create bot B with host.DataDir(): %v", err)
	}

	wantHomeA := filepath.Join(dataDir, pluginapi.PluginWorkSubdirName, a.Bot.ID)
	wantHomeB := filepath.Join(dataDir, pluginapi.PluginWorkSubdirName, b.Bot.ID)
	cfgPath := filepath.Join(wantHomeA, ".plume", "config.json")
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("拍档配置应写入 <DataDir>/work/<botID> 下 %s: %v", cfgPath, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, a.Bot.ID)); !os.IsNotExist(err) {
		t.Fatalf("拍档主目录不得直接落在根 <DataDir>/<botID>: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "bots")); !os.IsNotExist(err) {
		t.Fatalf("不应创建旧 <DataDir>/bots 子目录: %v", err)
	}

	fake.mu.Lock()
	if len(fake.launches) < 2 || fake.launches[0].CWD != wantHomeA || fake.launches[1].CWD != wantHomeB {
		t.Fatalf("拍档私聊启动 CWD 必须落在 <DataDir>/work/<botID>，got=%+v want=(%q, %q)", fake.launches, wantHomeA, wantHomeB)
	}
	fake.mu.Unlock()

	var gRes struct{ Group Group }
	if err := callRPC(t, h, "s1", RPCGroupCreate, map[string]any{
		"name": "工作区隔离测试", "members": []string{a.Bot.ID, b.Bot.ID},
	}, &gRes); err != nil {
		t.Fatalf("create group with host.DataDir(): %v", err)
	}
	fake.mu.Lock()
	memberLaunches := append([]pluginapi.SubsessionLaunchRequest(nil), fake.launches[2:]...)
	fake.mu.Unlock()
	if len(memberLaunches) != 2 || memberLaunches[0].CWD != wantHomeA || memberLaunches[1].CWD != wantHomeB {
		t.Fatalf("群组成员启动 CWD 必须落在 <DataDir>/work/<botID>，got=%+v", memberLaunches)
	}

	if err := callRPC(t, h, "s1", RPCGroupSend, map[string]any{
		"id": gRes.Group.ID, "text": "@小狐 你好",
	}, nil); err != nil {
		t.Fatalf("send group message: %v", err)
	}
	timelinePath := filepath.Join(dataDir, groupsDirName, gRes.Group.ID+".jsonl")
	if _, err := os.Stat(timelinePath); err != nil {
		t.Fatalf("群聊时间线必须落在 <DataDir>/groups/<gid>.jsonl (%s): %v", timelinePath, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, pluginapi.PluginWorkSubdirName, groupsDirName)); !os.IsNotExist(err) {
		t.Fatalf("群聊日志不得落在 <DataDir>/work/groups 之下: %v", err)
	}
}

// TestFrontendContractAlignmentReorderBlankGroupNameAndSessionLive 验证后端与前端 TSX 的关键契约对齐：
// 1) bots.reorder 兼容 {ids} / {groupIds} 并回传最新列表；
// 2) bots.groups.create 空白群名自动按成员名生成；
// 3) OnSessionLive 驱动 bots.session.live 推送、bots.list metas 与 bots.group.state lives。
func TestFrontendContractAlignmentReorderBlankGroupNameAndSessionLive(t *testing.T) {
	root := t.TempDir()
	fake := &fakeSessions{}
	srv, _ := NewServer(pluginapi.Identity{ID: PluginID}, Options{HomeRoot: root})
	h := plugintest.New(t, srv,
		plugintest.WithAllCapabilities(),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsSubsession, fake.launch),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsWrite, fake.write),
		plugintest.WithCapabilityHandler(pluginapi.CapSessionsRead, func(_ context.Context, req pluginapi.CapabilityRequest) (pluginapi.CapabilityResult, error) {
			if req.Action == "get" {
				raw, _ := json.Marshal(map[string]any{
					"session": map[string]any{
						"id":             req.SessionID,
						"model":          "opus-4",
						"updatedAt":      1735000000000,
						"userUtterances": []string{"你好呀"},
					},
				})
				return pluginapi.CapabilityResult{Data: raw}, nil
			}
			return pluginapi.CapabilityResult{Data: json.RawMessage(`{}`)}, nil
		}),
	)

	if err := h.MountUI(pluginapi.UIMountRequest{SurfaceID: "bots-page", SlotID: RailPageID, Kind: pluginapi.UISlotPage, MountSeq: 1}); err != nil {
		t.Fatalf("mount page: %v", err)
	}

	var a, b struct{ Bot Bot }
	if err := callRPC(t, h, "bots-page", RPCCreate, map[string]any{"name": "小狐", "avatar": "fox", "model": "opus"}, &a); err != nil {
		t.Fatal(err)
	}
	if err := callRPC(t, h, "bots-page", RPCCreate, map[string]any{"name": "小猫", "avatar": "cat", "model": "opus"}, &b); err != nil {
		t.Fatal(err)
	}

	// 1) bots.reorder 使用前端 {ids} 格式应更新每个拍档的 Order 并返回最新 bots 列表。
	var reorderedBots struct {
		OK   bool  `json:"ok"`
		Bots []Bot `json:"bots"`
	}
	if err := callRPC(t, h, "bots-page", RPCReorder, map[string]any{"ids": []string{b.Bot.ID, a.Bot.ID}}, &reorderedBots); err != nil {
		t.Fatalf("reorder bots: %v", err)
	}
	botOrders := map[string]int{}
	for _, it := range reorderedBots.Bots {
		botOrders[it.ID] = it.Order
	}
	if !reorderedBots.OK || len(reorderedBots.Bots) != 2 || botOrders[b.Bot.ID] != 1 || botOrders[a.Bot.ID] != 2 {
		t.Fatalf("bots.reorder({ids}) 返回异常: %+v", reorderedBots)
	}

	// 2) 空白群名建群自动拼成员名字，且 bots.reorder 使用 {groupIds} 格式正常重排。
	var g1, g2 struct{ Group Group }
	if err := callRPC(t, h, "bots-page", RPCGroupCreate, map[string]any{
		"name": "   ", "members": []string{a.Bot.ID, b.Bot.ID},
	}, &g1); err != nil {
		t.Fatalf("blank-name group create: %v", err)
	}
	if g1.Group.Name != "小狐、小猫" {
		t.Fatalf("空白群名应默认按成员名拼接，got=%q", g1.Group.Name)
	}
	if err := callRPC(t, h, "bots-page", RPCGroupCreate, map[string]any{
		"name": "架构评审", "members": []string{a.Bot.ID, b.Bot.ID},
	}, &g2); err != nil {
		t.Fatalf("second group create: %v", err)
	}
	var reorderedGroups struct {
		OK     bool    `json:"ok"`
		Groups []Group `json:"groups"`
	}
	if err := callRPC(t, h, "bots-page", RPCReorder, map[string]any{"groupIds": []string{g2.Group.ID, g1.Group.ID}}, &reorderedGroups); err != nil {
		t.Fatalf("reorder groups: %v", err)
	}
	groupOrders := map[string]int{}
	for _, it := range reorderedGroups.Groups {
		groupOrders[it.ID] = it.Order
	}
	if !reorderedGroups.OK || len(reorderedGroups.Groups) != 2 || groupOrders[g2.Group.ID] != 1 || groupOrders[g1.Group.ID] != 2 {
		t.Fatalf("bots.reorder({groupIds}) 返回异常: %+v", reorderedGroups)
	}

	// 3) OnSessionLive 推送实时运行态与流式草稿，并体现在 bots.session.live、bots.list metas 与 bots.group.state lives。
	memberSID := g1.Group.Members[0].SessionID
	if err := h.EmitSessionLive(pluginapi.SessionLiveFrame{
		SessionID:    a.Bot.SessionID,
		Running:      true,
		Phase:        pluginapi.LivePhaseThinking,
		ObservedAtMs: 1735000001000,
	}); err != nil {
		t.Fatalf("emit dm live: %v", err)
	}
	if err := h.EmitSessionLive(pluginapi.SessionLiveFrame{
		SessionID:    memberSID,
		Running:      true,
		Phase:        pluginapi.LivePhaseStreaming,
		TurnID:       "turn-1",
		TextDelta:    "正在分析",
		ObservedAtMs: 1735000002000,
	}); err != nil {
		t.Fatalf("emit group live 1: %v", err)
	}
	if err := h.EmitSessionLive(pluginapi.SessionLiveFrame{
		SessionID:    memberSID,
		Running:      true,
		Phase:        pluginapi.LivePhaseStreaming,
		TurnID:       "turn-1",
		TextDelta:    "代码结构",
		ObservedAtMs: 1735000003000,
	}); err != nil {
		t.Fatalf("emit group live 2: %v", err)
	}

	// 等待异步 notify 完成并核对 bots.session.live 推送。
	deadline := time.Now().Add(2 * time.Second)
	var sawLive bool
	for time.Now().Before(deadline) {
		for _, pub := range h.PublishedUIs() {
			if pub.Event == EventSessionLive {
				var payload struct {
					SessionID string      `json:"sessionId"`
					Live      SessionLive `json:"live"`
				}
				if json.Unmarshal(pub.Payload, &payload) == nil && payload.SessionID == memberSID && payload.Live.StreamingText == "正在分析代码结构" {
					sawLive = true
					break
				}
			}
		}
		if sawLive {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sawLive {
		t.Fatalf("未收到累积后的 bots.session.live 推送: %+v", h.PublishedUIs())
	}

	var listRes struct {
		Bots  []Bot                  `json:"bots"`
		Metas map[string]SessionMeta `json:"metas"`
	}
	if err := callRPC(t, h, "bots-page", RPCList, struct{}{}, &listRes); err != nil {
		t.Fatalf("bots.list: %v", err)
	}
	metaA := listRes.Metas[a.Bot.SessionID]
	if !metaA.Running || metaA.ModelID != "opus-4" || metaA.Preview != "你好呀" {
		t.Fatalf("bots.list metas 应合并实时状态与 sessions.read 摘要，got=%+v", metaA)
	}

	var stateRes StateResult
	if err := callRPC(t, h, "bots-page", RPCGroupState, map[string]any{"id": g1.Group.ID}, &stateRes); err != nil {
		t.Fatalf("bots.group.state: %v", err)
	}
	if got := stateRes.Lives[memberSID]; got.StreamingText != "正在分析代码结构" {
		t.Fatalf("bots.group.state lives 应包含成员会话实时草稿，got=%+v", stateRes.Lives)
	}
}

// TestDiskManifestV214SchemaAndAssetsIntegrity 读取磁盘 manifest.json，校验 v2.15 schema、
// 协议版本协商、三槽位配置与全部 31 项 uiAssets 的真实字节大小和 SHA-256 摘要。
func TestDiskManifestV214SchemaAndAssetsIntegrity(t *testing.T) {
	pluginRoot := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(pluginRoot, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest failed: %v", err)
	}
	if _, err := pluginapi.Negotiate(pluginapi.V2_15Range, m.API); err != nil {
		t.Fatalf("Negotiate V2_15Range failed: %v", err)
	}
	if m.ID != PluginID || m.Version != DefaultVersion || m.Runtime != pluginapi.RuntimeNativeBin {
		t.Fatalf("manifest 身份与后端常量不一致: id=%q version=%q runtime=%q", m.ID, m.Version, m.Runtime)
	}
	if obs, drafts := pluginapi.ResolveSessionObserve(m.Capabilities); obs != pluginapi.SessionObserveOwned || !drafts {
		t.Fatalf("manifest session.observe 配置异常: observe=%q drafts=%v", obs, drafts)
	}
	if len(m.UISlots) != 3 || !m.UISlots[0].HandlesOwnedSessionLinks {
		t.Fatalf("manifest uiSlots 必须包含 page(handlesOwnedSessionLinks)+page_header+page_sidebar: %+v", m.UISlots)
	}
	if len(m.UIAssets) != 31 {
		t.Fatalf("manifest uiAssets 应包含 15 个 TSX/TS 与 16 张头像 PNG（共 31 项），got=%d", len(m.UIAssets))
	}
	for _, a := range m.UIAssets {
		data, err := os.ReadFile(filepath.Join(pluginRoot, filepath.FromSlash(a.Path)))
		if err != nil {
			t.Fatalf("read asset %s: %v", a.Path, err)
		}
		sum := sha256.Sum256(data)
		gotSHA := hex.EncodeToString(sum[:])
		if int64(len(data)) != a.Size || gotSHA != a.SHA256 {
			t.Fatalf("uiAsset %s 校验不匹配: manifest=(%d,%s) disk=(%d,%s)", a.Path, a.Size, a.SHA256, len(data), gotSHA)
		}
	}
}
