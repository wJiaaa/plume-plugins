// groups.go 定义群组记录、字段校验与插件 KV 读写，以及群组的列出、新建、修改与删除。
// 每个成员在每个群里有一个在拍档自己目录里的成员会话，群里的上下文不会混进它的私聊；在工作项目里干活时另开项目会话（见 project.go）。
package bots

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// GroupsKVKey 为群组记录在插件 KV 中的持久键名。
	GroupsKVKey = "bots.groups.v1"

	// ReplyEveryone 是提及解析里「@所有人」的目标标识。
	ReplyEveryone = "all"

	minGroupMembers    = 2
	maxGroupMembers    = 12
	defaultConcurrency = 1
	maxConcurrency     = 4
	maxPreviewRunes    = 80
)

// Group 是单个群组的持久记录。
type Group struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Members []GroupMember `json:"members"`
	// Owner 是群主（某个成员的 botId）：没人被 @ 时由它判断该谁回答。读取时已归一：空串或已不在群里时，
	// 由排在最前、也就是最早入群的成员接任。
	Owner string `json:"owner,omitempty"`
	// Concurrency 是同时回复的成员上限（1–4），0 表示默认 1。
	Concurrency int  `json:"concurrency,omitempty"`
	Pinned      bool `json:"pinned,omitempty"`
	Muted       bool `json:"muted,omitempty"`
	// Order 是用户在左栏拖出来的位置，从 1 起；0 表示没拖过（见 bots.reorder）。
	Order int `json:"order,omitempty"`
	// Archived 表示收进左栏的「已归档」里，只影响左栏；用户在群里发消息时自动取消。
	Archived   bool   `json:"archived,omitempty"`
	CreatedAt  int64  `json:"createdAt"`
	UpdatedAt  int64  `json:"updatedAt"`
	LastSeq    int64  `json:"lastSeq,omitempty"`
	LastAt     int64  `json:"lastAt,omitempty"`
	LastAuthor string `json:"lastAuthor,omitempty"`
	// LastText 是最新一条可见消息的单行摘要，供前端左栏群组预览使用。
	LastText string `json:"lastText,omitempty"`
	// Projects 是群的工作项目，按加入顺序；空表示没有项目，成员都在自己的目录里干活。
	Projects []GroupProject `json:"projects,omitempty"`
	// ActiveProject 是群里最近有成员开工的项目目录，没提项目时用来回退（见 place）。
	ActiveProject string `json:"activeProject,omitempty"`
	// PendingProject 是等用户确认要不要加进来的项目，对应的那条用户消息先挂起不派（见 recognize.go）。
	PendingProject *PendingProject `json:"pendingProject,omitempty"`
	// PendingEdit 是尚未收尾的群聊原地编辑记录，供重启后幂等恢复（见 group_edit.go）。
	PendingEdit *PendingEdit `json:"pendingEdit,omitempty"`
}

// GroupMember 是群里的一个成员：拍档，加上它在这个群里专用的成员会话。
type GroupMember struct {
	BotID string `json:"botId"`
	// SessionID 是成员在拍档自己目录里的会话。
	SessionID string `json:"sessionId"`
	// Seen 是已经喂给这个会话的最后一条群消息序号，下次只补发之后的消息。
	Seen int64 `json:"seen,omitempty"`
	// Sessions 是成员在各工作项目里的会话，第一次在某个项目里干活时才开。
	Sessions []MemberSession `json:"sessions,omitempty"`
	// Project 是成员在这个群里最近一次开工所在的项目目录，没提项目时优先回到这里。
	Project string `json:"project,omitempty"`
}

type groupsDoc struct {
	Groups []Group `json:"groups"`
}

// groupPatch 是 bots.groups.update 的请求体；指针为 nil 表示不改该字段。
type groupPatch struct {
	ID          string    `json:"id"`
	Name        *string   `json:"name,omitempty"`
	Members     *[]string `json:"members,omitempty"`
	Owner       *string   `json:"owner,omitempty"`
	Concurrency *int      `json:"concurrency,omitempty"`
	Pinned      *bool     `json:"pinned,omitempty"`
	Muted       *bool     `json:"muted,omitempty"`
	Archived    *bool     `json:"archived,omitempty"`
	// Projects 是整份新的工作项目列表，空列表表示不要项目；移出的项目里已开的会话留着，再加回来时接着用。
	Projects *[]GroupProject `json:"projects,omitempty"`

	projects []GroupProject // rpcGroupUpdate 规整过的 Projects
}

type groupCreateArgs struct {
	Name     string         `json:"name"`
	Members  []string       `json:"members"`
	Owner    string         `json:"owner,omitempty"`
	Projects []GroupProject `json:"projects,omitempty"`
}

func (g Group) concurrency() int {
	if g.Concurrency < 1 || g.Concurrency > maxConcurrency {
		return defaultConcurrency
	}
	return g.Concurrency
}

func (g Group) member(botID string) (GroupMember, bool) {
	for _, m := range g.Members {
		if m.BotID == botID {
			return m, true
		}
	}
	return GroupMember{}, false
}

// owner 返回群主；记录里的群主已不在群里时，由排在最前（最早入群）的成员接任，没有成员时为空。
func (g Group) owner() string {
	if _, ok := g.member(g.Owner); ok {
		return g.Owner
	}
	if len(g.Members) > 0 {
		return g.Members[0].BotID
	}
	return ""
}

// memberBySession 按会话找成员：拍档自己目录里的会话和各项目里的会话都算。
func (g Group) memberBySession(sessionID string) (GroupMember, bool) {
	for _, m := range g.Members {
		if m.owns(sessionID) {
			return m, true
		}
	}
	return GroupMember{}, false
}

// newGroupID 生成 "g" 加 12 位十六进制的随机标识，同时用作群消息文件名。
func newGroupID() (string, error) {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return "g" + hex.EncodeToString(buf[:]), nil
}

// validGroupID 只接受 newGroupID 生成的格式，杜绝把外部输入拼进文件路径。
func validGroupID(id string) bool {
	if len(id) != 13 || id[0] != 'g' {
		return false
	}
	_, err := hex.DecodeString(id[1:])
	return err == nil && strings.ToLower(id) == id
}

func groupName(raw string) (string, error) {
	name := singleLine(raw)
	if name == "" {
		return "", invalid("group name is required")
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		return "", invalid("group name is too long")
	}
	return name, nil
}

// defaultGroupName 在用户留空群名时按成员顺序拼接默认名称，与新建弹窗占位提示一致。
func defaultGroupName(ids []string, bots []Bot, locale string) string {
	sep := groupNameJoin
	if pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn {
		sep = sepListEN
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if i := indexOfBot(bots, id); i >= 0 && bots[i].Name != "" {
			names = append(names, bots[i].Name)
		}
	}
	return clipRunes(strings.Join(names, sep), maxNameRunes)
}

// memberIDs 去重并校验成员列表：都得是现存的拍档，人数在 2–12 之间。
func memberIDs(raw []string, bots []Bot) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if slices.Contains(out, id) {
			continue
		}
		if indexOfBot(bots, id) < 0 {
			return nil, pluginapi.NewError(pluginapi.CodeNotFound, "bot not found: "+id)
		}
		out = append(out, id)
	}
	if len(out) < minGroupMembers {
		return nil, invalid("a group needs at least two members")
	}
	if len(out) > maxGroupMembers {
		return nil, invalid("too many members")
	}
	return out, nil
}

func (p *botsPlugin) loadGroups(ctx context.Context, host *pluginsdk.Host) ([]Group, error) {
	raw, found, err := p.kv.get(ctx, host, GroupsKVKey)
	if err != nil {
		return nil, err
	}
	if !found || len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var doc groupsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, pluginapi.NewError(pluginapi.CodeHandlerError, "group records are corrupted: "+err.Error())
	}
	out := doc.Groups[:0]
	for _, g := range doc.Groups {
		if validGroupID(g.ID) {
			g.Owner = g.owner()
			out = append(out, g)
		}
	}
	return out, nil
}

func (p *botsPlugin) saveGroups(ctx context.Context, host *pluginsdk.Host, groups []Group) error {
	if groups == nil {
		groups = []Group{}
	}
	return p.kv.set(ctx, host, GroupsKVKey, groupsDoc{Groups: groups})
}

func indexOfGroup(groups []Group, id string) int {
	return slices.IndexFunc(groups, func(g Group) bool { return g.ID == id })
}

// mutateGroup 在 opMu 内读改写单个群组；fn 返回错误时不落盘。
func (p *botsPlugin) mutateGroup(ctx context.Context, host *pluginsdk.Host, id string, fn func(*Group) error) (Group, error) {
	p.opMu.Lock()
	defer p.opMu.Unlock()
	groups, err := p.loadGroups(ctx, host)
	if err != nil {
		return Group{}, err
	}
	i := indexOfGroup(groups, strings.TrimSpace(id))
	if i < 0 {
		return Group{}, pluginapi.NewError(pluginapi.CodeNotFound, "group not found")
	}
	g := groups[i]
	if err := fn(&g); err != nil {
		return Group{}, err
	}
	groups[i] = g
	if err := p.saveGroups(ctx, host, groups); err != nil {
		return Group{}, err
	}
	return g, nil
}

// readGroup 读取单个群组与全部拍档记录，供回复调度使用。
func (p *botsPlugin) readGroup(ctx context.Context, host *pluginsdk.Host, id string) (Group, []Bot, error) {
	groups, err := p.loadGroups(ctx, host)
	if err != nil {
		return Group{}, nil, err
	}
	i := indexOfGroup(groups, id)
	if i < 0 {
		return Group{}, nil, pluginapi.NewError(pluginapi.CodeNotFound, "group not found")
	}
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return Group{}, nil, err
	}
	return groups[i], bots, nil
}

func (p *botsPlugin) rpcGroupList(ctx context.Context, host *pluginsdk.Host) (map[string][]Group, error) {
	groups, err := p.loadGroups(ctx, host)
	if err != nil {
		return nil, err
	}
	if groups == nil {
		groups = []Group{}
	}
	return map[string][]Group{"groups": groups}, nil
}

// rpcGroupCreate 先为每个成员建好群内会话，再保存记录；留空名称时用成员名拼接，没指定群主时由第一个成员当。
func (p *botsPlugin) rpcGroupCreate(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string]Group, error) {
	var in groupCreateArgs
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return nil, err
	}
	ids, err := memberIDs(in.Members, bots)
	if err != nil {
		return nil, err
	}
	var name string
	if singleLine(in.Name) == "" {
		name = defaultGroupName(ids, bots, host.Locale())
	} else {
		name, err = groupName(in.Name)
		if err != nil {
			return nil, err
		}
	}
	draft := Group{Owner: strings.TrimSpace(in.Owner), Members: make([]GroupMember, 0, len(ids))}
	for _, id := range ids {
		draft.Members = append(draft.Members, GroupMember{BotID: id})
	}
	if _, ok := draft.member(draft.Owner); draft.Owner != "" && !ok {
		return nil, invalid("owner must be one of the members")
	}
	projects, err := cleanProjects(in.Projects)
	if err != nil {
		return nil, err
	}
	id, err := newGroupID()
	if err != nil {
		return nil, err
	}
	members, err := p.launchMembers(ctx, host, id, name, ids, bots)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	g := Group{ID: id, Name: name, Members: members, Owner: draft.owner(), CreatedAt: now, UpdatedAt: now}
	if len(projects) > 0 {
		g.Projects = projects
	}
	p.opMu.Lock()
	groups, err := p.loadGroups(ctx, host)
	if err == nil {
		err = p.saveGroups(ctx, host, append(groups, g))
	}
	p.opMu.Unlock()
	if err != nil {
		p.archiveMembers(context.WithoutCancel(ctx), host, members)
		return nil, err
	}
	return map[string]Group{"group": g}, nil
}

// launchMembers 为各成员在拍档自己的目录里新建群内会话，用该成员自己的模型，身份与记忆经 RoleDecl 与 model.context 注入，
// 与群里其他拍档共用批准共享域；项目里的会话等第一次在项目里干活时再开。
func (p *botsPlugin) launchMembers(ctx context.Context, host *pluginsdk.Host, groupID, group string, ids []string, bots []Bot) ([]GroupMember, error) {
	if p.workRoot(host) == "" {
		return nil, errHomeUnavailable()
	}
	out := make([]GroupMember, 0, len(ids))
	for _, id := range ids {
		b := bots[indexOfBot(bots, id)]
		home, err := p.writeHomeFor(ctx, host, b)
		if err == nil {
			var res pluginapi.SubsessionLaunchResponse
			res, err = host.Subsessions().Launch(ctx, pluginapi.SubsessionLaunchRequest{
				CWD: home, Owner: p.ownerID(), Role: RoleGroupMemberID, Title: b.Name + " · " + group, Model: b.Model, ToolDenylist: []string{learnToolName},
				ApprovalScope: groupApprovalScope(groupID), PeerInbound: seatLaunchPeerInbound(b),
			})
			if err == nil && strings.TrimSpace(res.SessionID) == "" {
				err = pluginapi.NewError(pluginapi.CodeInvalidResult, "launch returned empty session id")
			}
			if err == nil {
				out = append(out, GroupMember{BotID: id, SessionID: strings.TrimSpace(res.SessionID)})
				continue
			}
		}
		p.archiveMembers(context.WithoutCancel(ctx), host, out)
		return nil, err
	}
	return out, nil
}

// archiveMembers 归档成员在这个群里的全部会话：自己目录里的和各项目里的；返回是否都归档成功。
func (p *botsPlugin) archiveMembers(ctx context.Context, host *pluginsdk.Host, members []GroupMember) bool {
	ok := true
	for _, m := range members {
		for _, sid := range m.sessionIDs() {
			ok = p.archiveSession(ctx, host, sid) && ok
		}
	}
	return ok
}

// rpcGroupUpdate 修改名称、成员、群主、并发、置顶静音与工作项目；新成员建会话，移出的成员归档会话，群主被移出时由最早入群的成员接任。
func (p *botsPlugin) rpcGroupUpdate(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string]Group, error) {
	var in groupPatch
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	if in.Projects != nil {
		projects, err := cleanProjects(*in.Projects)
		if err != nil {
			return nil, err
		}
		in.projects = projects
	}
	var added, removed []GroupMember
	if in.Members != nil {
		cur, bots, err := p.readGroup(ctx, host, strings.TrimSpace(in.ID))
		if err != nil {
			return nil, err
		}
		if added, err = p.launchFresh(ctx, host, *in.Members, cur, bots); err != nil {
			return nil, err
		}
	}
	g, err := p.mutateGroup(ctx, host, in.ID, func(g *Group) error {
		if err := in.apply(g, added, &removed); err != nil {
			return err
		}
		g.UpdatedAt = time.Now().UnixMilli()
		return nil
	})
	if err != nil {
		p.archiveMembers(context.WithoutCancel(ctx), host, added)
		return nil, err
	}
	for _, m := range removed {
		p.stopReplies(ctx, host, g.ID, m.BotID)
	}
	p.archiveMembers(ctx, host, removed)
	if in.Concurrency != nil {
		p.mu.Lock()
		if rt := p.runtimes[g.ID]; rt != nil {
			rt.concurrency = g.concurrency()
		}
		p.mu.Unlock()
		p.pump(g.ID)
	}
	return map[string]Group{"group": g}, nil
}

// launchFresh 校验新的成员列表，只给新加入的成员开会话。
func (p *botsPlugin) launchFresh(ctx context.Context, host *pluginsdk.Host, members []string, cur Group, bots []Bot) ([]GroupMember, error) {
	ids, err := memberIDs(members, bots)
	if err != nil {
		return nil, err
	}
	var fresh []string
	for _, id := range ids {
		if _, ok := cur.member(id); !ok {
			fresh = append(fresh, id)
		}
	}
	return p.launchMembers(ctx, host, cur.ID, cur.Name, fresh, bots)
}

// apply 校验并写入补丁；成员列表按补丁顺序重排，沿用已有成员的会话与进度。
func (in groupPatch) apply(g *Group, added []GroupMember, removed *[]GroupMember) error {
	next := *g
	if in.Name != nil {
		name, err := groupName(*in.Name)
		if err != nil {
			return err
		}
		next.Name = name
	}
	if in.Projects != nil {
		next.Projects = nil
		if len(in.projects) > 0 {
			next.Projects = in.projects
		}
	}
	if in.Members != nil {
		keep := make([]GroupMember, 0, len(*in.Members))
		for _, id := range *in.Members {
			id = strings.TrimSpace(id)
			if m, ok := g.member(id); ok {
				keep = append(keep, m)
			} else if i := slices.IndexFunc(added, func(m GroupMember) bool { return m.BotID == id }); i >= 0 {
				keep = append(keep, added[i])
			}
		}
		for _, m := range g.Members {
			if !slices.ContainsFunc(keep, func(k GroupMember) bool { return k.BotID == m.BotID }) {
				*removed = append(*removed, m)
			}
		}
		next.Members = keep
	}
	if in.Owner != nil {
		id := strings.TrimSpace(*in.Owner)
		if _, ok := next.member(id); !ok {
			return invalid("owner must be one of the members")
		}
		next.Owner = id
	}
	// 群主被移出时，由最早入群（排在最前）的成员接任。
	next.Owner = next.owner()
	if in.Concurrency != nil {
		if *in.Concurrency < 1 || *in.Concurrency > maxConcurrency {
			return invalid("concurrency must be between 1 and 4")
		}
		next.Concurrency = *in.Concurrency
	}
	if in.Pinned != nil {
		next.Pinned = *in.Pinned
	}
	if in.Muted != nil {
		next.Muted = *in.Muted
	}
	if in.Archived != nil {
		next.Archived = *in.Archived
	}
	*g = next
	return nil
}

// rpcGroupDelete 停掉全部回复、删记录与消息文件，再归档成员会话。
func (p *botsPlugin) rpcGroupDelete(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (DeleteResult, error) {
	var in idArgs
	if err := decodeArgs(raw, &in); err != nil {
		return DeleteResult{}, err
	}
	id := strings.TrimSpace(in.ID)
	p.stopReplies(ctx, host, id, "")
	p.opMu.Lock()
	groups, err := p.loadGroups(ctx, host)
	var removed Group
	if err == nil {
		i := indexOfGroup(groups, id)
		if i < 0 {
			err = pluginapi.NewError(pluginapi.CodeNotFound, "group not found")
		} else {
			removed = groups[i]
			err = p.saveGroups(ctx, host, append(groups[:i:i], groups[i+1:]...))
		}
	}
	p.opMu.Unlock()
	if err != nil {
		return DeleteResult{}, err
	}
	p.dropRuntime(id)
	p.removeLog(id)
	return DeleteResult{OK: true, Archived: p.archiveMembers(ctx, host, removed.Members)}, nil
}

// dropBotFromGroups 在删除拍档后把它从所有群里移出，并归档它在各群的成员会话。
func (p *botsPlugin) dropBotFromGroups(ctx context.Context, host *pluginsdk.Host, botID string) {
	var removed []GroupMember
	var touched []string
	p.opMu.Lock()
	groups, err := p.loadGroups(ctx, host)
	if err == nil {
		for i := range groups {
			g := &groups[i]
			if m, ok := g.member(botID); ok {
				removed = append(removed, m)
				touched = append(touched, g.ID)
				g.Members = slices.DeleteFunc(g.Members, func(x GroupMember) bool { return x.BotID == botID })
				// 删掉的是群主时，由最早入群的成员接任。
				g.Owner = g.owner()
			}
		}
		if len(removed) > 0 {
			err = p.saveGroups(ctx, host, groups)
		}
	}
	p.opMu.Unlock()
	if err != nil {
		return
	}
	for _, gid := range touched {
		p.stopReplies(ctx, host, gid, botID)
	}
	p.archiveMembers(ctx, host, removed)
}
