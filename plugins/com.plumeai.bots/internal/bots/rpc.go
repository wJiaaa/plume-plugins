// rpc.go 处理「拍档」界面 RPC：拍档的列出、读取、新建、修改、删除与技能管理，并把群组相关方法转给 handleGroupRPC。
package bots

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

type idArgs struct {
	ID string `json:"id"`
}

type createArgs struct {
	botFields
}

type updateArgs struct {
	ID string `json:"id"`
	botFields
}

// DeleteResult 是 bots.delete 的返回值；Archived 为 false 表示记录已删但私聊会话归档失败。
type DeleteResult struct {
	OK       bool `json:"ok"`
	Archived bool `json:"archived"`
}

// ListResult 是 bots.list 的返回值：精简后的拍档列表与归属私聊会话摘要映射。
type ListResult struct {
	Bots  []botListItem          `json:"bots"`
	Metas map[string]SessionMeta `json:"metas,omitempty"`
}

func (p *botsPlugin) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	host = p.bindHost(host)
	if host == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	var (
		out any
		err error
	)
	switch req.Method {
	case RPCList:
		out, err = p.rpcList(ctx, host)
	case RPCGet:
		out, err = p.rpcGet(ctx, host, req.Args)
	case RPCCreate:
		out, err = p.rpcCreate(ctx, host, req.Args)
	case RPCUpdate:
		out, err = p.rpcUpdate(ctx, host, req.Args)
	case RPCDelete:
		out, err = p.rpcDelete(ctx, host, req.Args)
	case RPCSkills:
		out, err = p.rpcSkills(ctx, host, req.Args)
	case RPCSkillSet, RPCSkillDraft, RPCSkillSave, RPCSkillDelete:
		out, err = p.rpcSkillChange(ctx, host, req.Method, req.Args)
	case RPCMemory:
		out, err = p.rpcMemory(ctx, host, req.Args)
	case RPCMemorySet:
		out, err = p.rpcMemorySet(ctx, host, req.Args)
	case RPCReorder:
		out, err = p.rpcReorder(ctx, host, req.Args)
	default:
		out, err = p.handleGroupRPC(ctx, host, req)
	}
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	switch {
	case isMutation(req.Method):
		p.notifyChanged(ctx, host, req.SurfaceID)
		if req.Method == RPCCreate || req.Method == RPCDelete {
			p.syncTools(ctx, host)
		}
	case req.Method == RPCGroupSend || req.Method == RPCGroupRetry || req.Method == RPCGroupProjectConfirm:
		var in idArgs
		// 此处仅提取已校验过的群组 ID 用于事件定向；缺失时退回全群刷新。
		_ = json.Unmarshal(req.Args, &in)
		p.notify(ctx, host, "", EventGroupActivity, strings.TrimSpace(in.ID))
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

// handleGroupRPC 分派群组相关的界面 RPC。
func (p *botsPlugin) handleGroupRPC(ctx context.Context, host *pluginsdk.Host, req pluginapi.UIRPCRequest) (any, error) {
	switch req.Method {
	case RPCGroupList:
		return p.rpcGroupList(ctx, host)
	case RPCGroupCreate:
		return p.rpcGroupCreate(ctx, host, req.Args)
	case RPCGroupUpdate:
		return p.rpcGroupUpdate(ctx, host, req.Args)
	case RPCGroupDelete:
		return p.rpcGroupDelete(ctx, host, req.Args)
	case RPCGroupMessages:
		return p.rpcGroupMessages(ctx, host, req.Args)
	case RPCGroupSend:
		return p.rpcGroupSend(ctx, host, req.Args)
	case RPCGroupStop:
		return p.rpcGroupStop(ctx, host, req.Args)
	case RPCGroupRetry:
		return p.rpcGroupRetry(ctx, host, req.Args)
	case RPCGroupState:
		return p.rpcGroupState(ctx, host, req.Args)
	case RPCGroupRoute:
		return p.rpcGroupRoute(ctx, host, req.Args)
	case RPCGroupProjectConfirm:
		return p.rpcGroupProjectConfirm(ctx, host, req.Args)
	default:
		return nil, pluginapi.NewError(pluginapi.CodeNotFound, "unknown ui rpc method")
	}
}

func isMutation(method string) bool {
	switch method {
	case RPCCreate, RPCUpdate, RPCDelete, RPCGroupCreate, RPCGroupUpdate, RPCGroupDelete, RPCSkillSet, RPCSkillDraft, RPCSkillSave, RPCSkillDelete,
		RPCMemorySet, RPCReorder:
		return true
	}
	return false
}

func decodeArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return invalid("invalid arguments: " + err.Error())
	}
	return nil
}

// botListItem 是 bots.list 的单项：记录本身，加上等用户确认的技能草稿数。
type botListItem struct {
	Bot
	PendingSkills int `json:"pendingSkills,omitempty"`
}

// buildBotListItems 构造不含指令正文的列表项；调用方须持有 p.opMu。
func buildBotListItems(root string, bots []Bot) []botListItem {
	pending := pendingDrafts(root, bots)
	out := make([]botListItem, len(bots))
	for i, b := range bots {
		b.Instructions = ""
		out[i] = botListItem{Bot: b, PendingSkills: pending[b.ID]}
	}
	return out
}

// rpcList 返回全部拍档与会话摘要；为控制载荷大小，列表不带指令正文，配置页另经 bots.get 读取。
func (p *botsPlugin) rpcList(ctx context.Context, host *pluginsdk.Host) (ListResult, error) {
	// 因为 pendingDrafts 扫描 <homeRoot> 技能草稿目录，须在 opMu 内与技能写入/目录清理串行化。
	p.opMu.Lock()
	bots, err := p.loadRecords(ctx, host)
	var out []botListItem
	if err == nil {
		out = buildBotListItems(p.workRoot(host), bots)
	}
	p.opMu.Unlock()
	if err != nil {
		return ListResult{}, err
	}
	metas := p.collectBotMetas(ctx, host, bots)
	return ListResult{Bots: out, Metas: metas}, nil
}

func (p *botsPlugin) rpcGet(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string]Bot, error) {
	var in idArgs
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return nil, err
	}
	i := indexOfBot(bots, strings.TrimSpace(in.ID))
	if i < 0 {
		return nil, pluginapi.NewError(pluginapi.CodeNotFound, "bot not found")
	}
	return map[string]Bot{"bot": bots[i]}, nil
}

// rpcCreate 依次建目录、写文件、建私聊会话、保存记录；任一步失败都回滚已完成的步骤。
func (p *botsPlugin) rpcCreate(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string]Bot, error) {
	var in createArgs
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	if in.Name == nil || in.Avatar == nil || in.Model == nil {
		return nil, invalid("name, avatar and model are required")
	}
	root := p.workRoot(host)
	if root == "" {
		return nil, errHomeUnavailable()
	}
	id, err := newBotID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	b := Bot{ID: id, CreatedAt: now, UpdatedAt: now}
	if err := in.apply(&b); err != nil {
		return nil, err
	}
	// 所有 <homeRoot> 目录写入与回滚清理均经 opMu 串行化，避免与并发扫描/修改竞态。
	p.opMu.Lock()
	home, err := writeHome(root, b)
	if err != nil {
		removeHome(root, id)
	}
	p.opMu.Unlock()
	if err != nil {
		return nil, err
	}
	res, err := host.Subsessions().Launch(ctx, pluginapi.SubsessionLaunchRequest{
		CWD:          home,
		Owner:        p.ownerID(),
		Role:         RoleDMID,
		Title:        b.Name,
		Model:        b.Model,
		ToolDenylist: []string{learnToolName},
		PeerInbound:  seatLaunchPeerInbound(b),
	})
	if err == nil && strings.TrimSpace(res.SessionID) == "" {
		err = pluginapi.NewError(pluginapi.CodeInvalidResult, "launch returned empty session id")
	}
	if err != nil {
		p.removeHomeSafe(root, id)
		return nil, err
	}
	b.SessionID = strings.TrimSpace(res.SessionID)

	p.opMu.Lock()
	bots, err := p.loadRecords(ctx, host)
	if err == nil {
		err = p.saveRecords(ctx, host, append(bots, b))
	}
	p.opMu.Unlock()
	if err != nil {
		p.archiveSession(context.WithoutCancel(ctx), host, b.SessionID)
		p.removeHomeSafe(root, id)
		return nil, err
	}
	return map[string]Bot{"bot": b}, nil
}

// rpcUpdate 只修改传入的字段，同步跨会话入网策略并重写目录内 .plume/config.json，目录缺失时顺带补建。
func (p *botsPlugin) rpcUpdate(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string]Bot, error) {
	var in updateArgs
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	p.opMu.Lock()
	defer p.opMu.Unlock()
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return nil, err
	}
	i := indexOfBot(bots, strings.TrimSpace(in.ID))
	if i < 0 {
		return nil, pluginapi.NewError(pluginapi.CodeNotFound, "bot not found")
	}
	b := bots[i]
	prevAllow := b.AllowPeerContact
	if err := in.apply(&b); err != nil {
		return nil, err
	}
	// 先将最新入网策略写回拍档既有私聊与群席位会话；宿主拒绝或同步失败直接向上透传错误，不静默吞错也不落盘不一致记录。
	if in.AllowPeerContact != nil || prevAllow != b.AllowPeerContact {
		syncTargets := p.collectBotSessionIDsLocked(ctx, host, b)
		if err := p.syncBotSessionsPeerInbound(ctx, host, syncTargets, seatStartPeerInbound(b)); err != nil {
			return nil, err
		}
	}
	b.UpdatedAt = time.Now().UnixMilli()
	if _, err := writeHome(p.workRoot(host), b); err != nil {
		return nil, err
	}
	bots[i] = b
	if err := p.saveRecords(ctx, host, bots); err != nil {
		return nil, err
	}
	return map[string]Bot{"bot": b}, nil
}

func (p *botsPlugin) collectBotSessionIDsLocked(ctx context.Context, host *pluginsdk.Host, b Bot) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		if sid := strings.TrimSpace(raw); sid != "" && !seen[sid] {
			seen[sid] = true
			out = append(out, sid)
		}
	}
	add(b.SessionID)
	if groups, err := p.loadGroups(ctx, host); err == nil {
		for _, g := range groups {
			if m, ok := g.member(b.ID); ok {
				for _, sid := range m.sessionIDs() {
					add(sid)
				}
			}
		}
	}
	return out
}

func (p *botsPlugin) syncBotSessionsPeerInbound(ctx context.Context, host *pluginsdk.Host, sessionIDs []string, policy string) error {
	if host == nil || len(sessionIDs) == 0 {
		return nil
	}
	for _, sid := range sessionIDs {
		payload, err := json.Marshal(map[string]string{
			"sessionId":   sid,
			"peerInbound": policy,
		})
		if err != nil {
			return err
		}
		if err := pluginsdk.RetryQuota(ctx, func() error {
			_, callErr := host.Capability(ctx, pluginapi.CapSessionsWrite, "set_peer_inbound", "", sid, payload)
			return callErr
		}); err != nil {
			return err
		}
	}
	return nil
}

// rpcDelete 先删记录再停止并归档私聊会话；目录留在磁盘上，不做硬删。
func (p *botsPlugin) rpcDelete(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (DeleteResult, error) {
	var in idArgs
	if err := decodeArgs(raw, &in); err != nil {
		return DeleteResult{}, err
	}
	p.opMu.Lock()
	bots, err := p.loadRecords(ctx, host)
	var removed Bot
	if err == nil {
		i := indexOfBot(bots, strings.TrimSpace(in.ID))
		if i < 0 {
			err = pluginapi.NewError(pluginapi.CodeNotFound, "bot not found")
		} else {
			removed = bots[i]
			err = p.saveRecords(ctx, host, append(bots[:i:i], bots[i+1:]...))
		}
	}
	p.opMu.Unlock()
	if err != nil {
		return DeleteResult{}, err
	}
	// 删除拍档后尽力清理其私聊记忆，清记忆失败不影响删档结果。
	_ = p.saveMemory(ctx, host, removed.ID, nil)
	p.dropBotFromGroups(ctx, host, removed.ID)
	return DeleteResult{OK: true, Archived: p.archiveSession(ctx, host, removed.SessionID)}, nil
}

// archiveSession 尽力停止并归档拍档自己的私聊会话，返回归档是否成功。
func (p *botsPlugin) archiveSession(ctx context.Context, host *pluginsdk.Host, sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return true
	}
	payload, err := json.Marshal(map[string]string{"sessionId": sid})
	if err != nil {
		return false
	}
	// 归档前尽力停止运行中的回合，未在运行返回错误可安全忽略。
	_, _ = host.Capability(ctx, pluginapi.CapSessionsWrite, "stop", "", sid, payload)
	_, err = host.Capability(ctx, pluginapi.CapSessionsWrite, "archive", "", sid, payload)
	return err == nil
}
