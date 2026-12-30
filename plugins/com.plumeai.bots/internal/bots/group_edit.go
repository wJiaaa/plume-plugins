// group_edit.go 实现拍档群聊原地编辑：群级操作串行锁、编辑资格与幂等校验、受影响会话识别与重建、
// 待完成编辑记录（PendingEdit）的跨存储提交与崩溃恢复，以及附件参数规整与失效任务判定。
package bots

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	maxAttachments   = 20
	maxEditRequestID = 128
)

// MemberReplacement 记录一次编辑中某个成员被替换的新主目录会话。
type MemberReplacement struct {
	BotID     string `json:"botId"`
	SessionID string `json:"sessionId"`
}

// PendingEdit 是跨 JSONL、群 KV 与宿主会话三处提交时的最小待完成编辑记录，
// 供中途崩溃重启后幂等前滚提交或回滚新建会话。
type PendingEdit struct {
	RequestID    string              `json:"requestId,omitempty"`
	EditSeq      int64               `json:"editSeq"`
	NewSeq       int64               `json:"newSeq,omitempty"`
	Text         string              `json:"text"`
	Attachments  []string            `json:"attachments,omitempty"`
	At           int64               `json:"at"`
	Replacements []MemberReplacement `json:"replacements,omitempty"`
	DropSessions []string            `json:"dropSessions,omitempty"`
	OldSessions  []string            `json:"oldSessions,omitempty"`
	NewSessions  []string            `json:"newSessions,omitempty"`
	Committed    bool                `json:"committed,omitempty"`
}

// cleanAttachments 去掉空白与重复的附件路径；只收绝对路径，免得成员按自己的工作目录读错文件。
func cleanAttachments(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || slices.Contains(out, p) {
			continue
		}
		if !filepath.IsAbs(p) {
			return nil, invalid("attachment path must be absolute")
		}
		out = append(out, p)
	}
	if len(out) > maxAttachments {
		return nil, invalid("too many attachments")
	}
	return out, nil
}

// acquireGroupOp 串行化同一个群的编辑、普通发送、重试与项目确认。
// 因为跨宿主调用期间不能持有 p.mu/p.opMu，所以按群用通道等待并支持 ctx 取消。
func (p *botsPlugin) acquireGroupOp(ctx context.Context, groupID string) (func(), error) {
	if !validGroupID(groupID) {
		return func() {}, nil
	}
	for {
		p.mu.Lock()
		if p.groupLocks == nil {
			p.groupLocks = map[string]chan struct{}{}
		}
		ch, busy := p.groupLocks[groupID]
		if !busy {
			ch = make(chan struct{})
			p.groupLocks[groupID] = ch
			p.mu.Unlock()
			return func() {
				p.mu.Lock()
				if p.groupLocks[groupID] == ch {
					delete(p.groupLocks, groupID)
				}
				close(ch)
				p.mu.Unlock()
			}, nil
		}
		p.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, pluginapi.NewError(pluginapi.CodeCancelled, ctx.Err().Error())
		}
	}
}

// groupBusy 检查该群是否仍有判断中、排队中或运行中的回合。
func (p *botsPlugin) groupBusy(groupID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	rt := p.runtimes[groupID]
	if rt == nil {
		return false
	}
	if len(rt.running) > 0 || len(rt.queue) > 0 {
		return true
	}
	for _, r := range rt.rounds {
		if r.active() {
			return true
		}
	}
	return false
}

// jobStale 判断任务是否属于已被编辑撤回的历史世代。
func (p *botsPlugin) jobStale(groupID string, job *ReplyJob) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	rt := p.runtimes[groupID]
	return rt != nil && rt.editEpoch != job.editEpoch && job.Round < rt.editEpoch
}

// finishStaleJob 清理失效任务在 rt.running 中的占位，不写回群记录或调度接力。
func (p *botsPlugin) finishStaleJob(groupID string, job *ReplyJob) {
	p.mu.Lock()
	if rt := p.runtimes[groupID]; rt != nil && rt.running[job.BotID] == job {
		delete(rt.running, job.BotID)
	}
	p.mu.Unlock()
}

// editGroup 执行原地编辑：先恢复残留 PendingEdit，校验资格与幂等，再按六阶段提交并重新派活。
// 调用方须已持有目标群的 acquireGroupOp 锁。
func (p *botsPlugin) editGroup(ctx context.Context, host *pluginsdk.Host, g Group, bots []Bot, in sendArgs, text string, atts []string) (SendResult, error) {
	reqID := strings.TrimSpace(in.RequestID)
	if len(reqID) > maxEditRequestID {
		return SendResult{}, invalid("requestId is too long")
	}
	if g.PendingEdit != nil {
		if _, err := p.recoverPendingEdit(ctx, host, g); err != nil {
			return SendResult{}, err
		}
		var err error
		if g, bots, err = p.readGroup(ctx, host, g.ID); err != nil {
			return SendResult{}, err
		}
	}
	effective, epoch, _, err := p.readLogFolded(g.ID)
	if err != nil {
		return SendResult{}, err
	}
	if reqID != "" {
		if prev, ok := findEditByRequestID(effective, reqID); ok {
			if prev.ReplacesFrom != in.EditSeq {
				return SendResult{}, invalid("requestId already used for another edit")
			}
			return SendResult{Message: prev, Recipients: []string{}, Epoch: epoch}, nil
		}
	}
	if in.EditSeq <= 0 {
		return SendResult{}, invalid("invalid editSeq")
	}
	lastUser, ok := lastUserMessage(effective)
	if !ok || lastUser.Seq != in.EditSeq {
		return SendResult{}, invalid("only the latest user message can be edited")
	}
	if p.groupBusy(g.ID) {
		return SendResult{}, invalid("cannot edit while a turn is running")
	}

	raw, err := p.readRawLog(g.ID)
	if err != nil {
		return SendResult{}, err
	}
	planEntries, err := p.readPlan(g.ID)
	if err != nil {
		return SendResult{}, err
	}
	memJobs := p.roundJobsFrom(g.ID, in.EditSeq)
	mainBots, dropSessions, oldSessions := collectAffectedSessions(g, bots, raw, planEntries, memJobs, in.EditSeq)

	// 阶段 1：先创建受影响的主目录新会话；失败时 launchMembers 已归档部分新会话，原群不变。
	var launched []GroupMember
	if len(mainBots) > 0 {
		if launched, err = p.launchMembers(ctx, host, g.ID, g.Name, mainBots, bots); err != nil {
			return SendResult{}, err
		}
	}
	repls := make([]MemberReplacement, 0, len(launched))
	newSessions := make([]string, 0, len(launched))
	for _, m := range launched {
		repls = append(repls, MemberReplacement{BotID: m.BotID, SessionID: m.SessionID})
		newSessions = append(newSessions, m.SessionID)
	}
	now := time.Now().UnixMilli()
	pend := &PendingEdit{
		RequestID: reqID, EditSeq: in.EditSeq, Text: text, Attachments: slices.Clone(atts), At: now,
		Replacements: repls, DropSessions: dropSessions, OldSessions: oldSessions, NewSessions: newSessions,
	}

	// 阶段 2：在 opMu 下落盘未提交的 PendingEdit，崩溃时据此回滚新建会话。
	if _, err := p.mutateGroup(ctx, host, g.ID, func(cur *Group) error {
		cp := clonePendingEdit(pend)
		cur.PendingEdit = cp
		return nil
	}); err != nil {
		p.archiveSessionIDs(context.WithoutCancel(ctx), host, newSessions)
		return SendResult{}, err
	}

	// 阶段 3：向 JSONL 追加带 ReplacesFrom 的新用户消息；失败则清 PendingEdit 并归档新建会话。
	newMsg, err := p.appendLog(g.ID, GroupMessage{
		Author: AuthorUser, Text: text, Attachments: atts, At: now, ReplacesFrom: in.EditSeq, EditRequestID: reqID,
	})
	if err != nil {
		p.clearPendingIfUncommitted(ctx, host, g.ID, pend.EditSeq, pend.RequestID)
		p.archiveSessionIDs(context.WithoutCancel(ctx), host, newSessions)
		return SendResult{}, err
	}

	// 阶段 4：在 opMu 下提交新会话映射、群摘要与 Committed 标记；失败则保留日志与 PendingEdit 供重启恢复。
	g, err = p.mutateGroup(ctx, host, g.ID, func(cur *Group) error {
		applyPendingEdit(cur, pend, newMsg)
		return nil
	})
	if err != nil {
		return SendResult{}, err
	}

	// 阶段 5：更新内存世代与计划缓存，归档旧会话，清空 PendingEdit。
	p.resetRuntimeAfterEdit(g.ID, in.EditSeq, newMsg.Seq)
	p.invalidatePlan(g.ID)
	p.archiveSessionIDs(context.WithoutCancel(ctx), host, pend.OldSessions)
	if next, cerr := p.mutateGroup(ctx, host, g.ID, func(cur *Group) error {
		if cur.PendingEdit != nil && cur.PendingEdit.NewSeq == newMsg.Seq {
			cur.PendingEdit = nil
		}
		return nil
	}); cerr == nil {
		g = next
	}

	// 阶段 6：按新内容重新识别项目、路由与派活。
	g, target, ok := p.projectTarget(ctx, host, g, newMsg, in.KnownProjects)
	if !ok {
		return SendResult{Message: newMsg, Recipients: []string{}, Epoch: newMsg.Seq}, nil
	}
	return SendResult{Message: newMsg, Recipients: p.dispatch(ctx, host, g, bots, newMsg, target), Epoch: newMsg.Seq}, nil
}

func findEditByRequestID(msgs []GroupMessage, reqID string) (GroupMessage, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if m := msgs[i]; m.Author == AuthorUser && m.EditRequestID == reqID {
			return m, true
		}
	}
	return GroupMessage{}, false
}

func lastUserMessage(msgs []GroupMessage) (GroupMessage, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Author == AuthorUser {
			return msgs[i], true
		}
	}
	return GroupMessage{}, false
}

type jobRef struct {
	botID     string
	sessionID string
	project   string
}

func (p *botsPlugin) roundJobsFrom(groupID string, editSeq int64) []jobRef {
	p.mu.Lock()
	defer p.mu.Unlock()
	rt := p.runtimes[groupID]
	if rt == nil {
		return nil
	}
	var out []jobRef
	for _, r := range rt.rounds {
		if r.seq < editSeq {
			continue
		}
		for _, j := range r.jobs {
			out = append(out, jobRef{botID: j.BotID, sessionID: j.SessionID, project: j.Project})
		}
	}
	return out
}

// collectAffectedSessions 从四处来源找出受 >= editSeq 影响的会话：
// 1. 成员及项目会话的 Seen；2. 原始日志后缀回复；3. plan.jsonl 中相关安排；4. 内存轮次任务。
func collectAffectedSessions(g Group, bots []Bot, raw []GroupMessage, planEntries []planEntry, memJobs []jobRef, editSeq int64) (mainBots, dropSessions, oldSessions []string) {
	mainAffected := map[string]bool{}
	dropSet := map[string]bool{}
	attemptSession := map[string]string{}
	for _, e := range planEntries {
		if e.Job != nil && e.Job.Attempt != "" && e.Job.Session != "" {
			if e.Job.Step == JobRunning || attemptSession[e.Job.Attempt] == "" {
				attemptSession[e.Job.Attempt] = e.Job.Session
			}
		}
	}
	markRef := func(botID, sid, project string) {
		m, ok := g.member(botID)
		if !ok {
			return
		}
		if sid != "" {
			if m.SessionID == sid {
				mainAffected[botID] = true
				return
			}
			if slices.ContainsFunc(m.Sessions, func(s MemberSession) bool { return s.SessionID == sid }) {
				dropSet[sid] = true
			}
			return
		}
		if project == "" {
			mainAffected[botID] = true
			return
		}
		// 没有具体 SessionID 时纳入该成员在对应项目下的全部会话（含工作树会话），避免漏建。
		for _, s := range m.Sessions {
			if s.Dir == project && s.SessionID != "" {
				dropSet[s.SessionID] = true
			}
		}
	}

	for _, m := range g.Members {
		if m.Seen >= editSeq {
			mainAffected[m.BotID] = true
		}
		for _, s := range m.Sessions {
			if s.Seen >= editSeq && s.SessionID != "" {
				dropSet[s.SessionID] = true
			}
		}
	}
	for _, msg := range raw {
		if msg.Seq < editSeq || msg.Author == AuthorUser || msg.Author == AuthorSystem {
			continue
		}
		markRef(msg.Author, attemptSession[msg.Attempt], msg.Project)
	}
	for _, e := range planEntries {
		if e.Job == nil {
			continue
		}
		if e.Round >= editSeq || e.Job.Trigger >= editSeq {
			markRef(e.Job.Bot, e.Job.Session, e.Job.Project)
		}
	}
	for _, ref := range memJobs {
		markRef(ref.botID, ref.sessionID, ref.project)
	}

	oldSet := map[string]bool{}
	addOld := func(sid string) {
		if sid = strings.TrimSpace(sid); sid != "" && !oldSet[sid] {
			oldSet[sid] = true
			oldSessions = append(oldSessions, sid)
		}
	}
	for _, m := range g.Members {
		if mainAffected[m.BotID] && indexOfBot(bots, m.BotID) >= 0 {
			mainBots = append(mainBots, m.BotID)
			addOld(m.SessionID)
		}
		for _, s := range m.Sessions {
			if dropSet[s.SessionID] {
				dropSessions = append(dropSessions, s.SessionID)
				addOld(s.SessionID)
			}
		}
	}
	return mainBots, dropSessions, oldSessions
}

// applyPendingEdit 把已写入 JSONL 的编辑提交到群记录，幂等保留重启后已生效的新会话与更晚摘要。
func applyPendingEdit(cur *Group, pend *PendingEdit, newMsg GroupMessage) {
	replMap := make(map[string]string, len(pend.Replacements))
	for _, r := range pend.Replacements {
		if r.BotID != "" && r.SessionID != "" {
			replMap[r.BotID] = r.SessionID
		}
	}
	dropSet := make(map[string]bool, len(pend.DropSessions))
	for _, sid := range pend.DropSessions {
		if sid != "" {
			dropSet[sid] = true
		}
	}
	for i := range cur.Members {
		m := &cur.Members[i]
		if newSID, ok := replMap[m.BotID]; ok && m.SessionID != newSID {
			m.SessionID = newSID
			m.Seen = 0
		}
		if len(dropSet) > 0 && len(m.Sessions) > 0 {
			m.Sessions = slices.DeleteFunc(m.Sessions, func(s MemberSession) bool { return dropSet[s.SessionID] })
		}
	}
	// 仅在尚未提交过或摘要仍停留在旧序号时重置摘要，避免恢复阶段覆盖更晚的新消息进度。
	if cur.PendingEdit == nil || !cur.PendingEdit.Committed || cur.LastSeq < newMsg.Seq {
		cur.LastSeq = newMsg.Seq
		cur.LastAt = newMsg.At
		cur.LastAuthor = AuthorUser
		cur.LastText = previewOf(newMsg.Text)
		cur.Archived = false
		cur.PendingProject = nil
		cur.UpdatedAt = newMsg.At
	}
	pe := clonePendingEdit(pend)
	pe.Committed = true
	pe.NewSeq = newMsg.Seq
	pe.NewSessions = nil
	cur.PendingEdit = pe
}

func clonePendingEdit(src *PendingEdit) *PendingEdit {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Attachments = slices.Clone(src.Attachments)
	cp.Replacements = slices.Clone(src.Replacements)
	cp.DropSessions = slices.Clone(src.DropSessions)
	cp.OldSessions = slices.Clone(src.OldSessions)
	cp.NewSessions = slices.Clone(src.NewSessions)
	return &cp
}

func (p *botsPlugin) clearPendingIfUncommitted(ctx context.Context, host *pluginsdk.Host, groupID string, editSeq int64, reqID string) {
	// 回滚路径尽力清掉未提交记录，失败会在下次启动恢复阶段幂等清干净。
	_, _ = p.mutateGroup(ctx, host, groupID, func(cur *Group) error {
		if pe := cur.PendingEdit; pe != nil && !pe.Committed && pe.EditSeq == editSeq && pe.RequestID == reqID {
			cur.PendingEdit = nil
		}
		return nil
	})
}

func (p *botsPlugin) resetRuntimeAfterEdit(groupID string, editSeq, newEpoch int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	rt := p.runtimeLocked(groupID)
	if newEpoch > rt.editEpoch {
		rt.editEpoch = newEpoch
	}
	rt.rounds = slices.DeleteFunc(rt.rounds, func(r *roundState) bool {
		if r.seq < editSeq {
			return false
		}
		if r.cancelRoute != nil {
			r.cancelRoute()
		}
		return true
	})
	rt.queue = slices.DeleteFunc(rt.queue, func(j *ReplyJob) bool { return j.Round >= editSeq || j.Trigger >= editSeq })
	rt.plan = slices.DeleteFunc(rt.plan, func(e planEntry) bool {
		return e.Round >= editSeq || (e.Job != nil && e.Job.Trigger >= editSeq)
	})
}

func (p *botsPlugin) invalidatePlan(groupID string) {
	p.logMu.Lock()
	delete(p.plans, groupID)
	p.logMu.Unlock()
}

func (p *botsPlugin) archiveSessionIDs(ctx context.Context, host *pluginsdk.Host, sids []string) {
	seen := map[string]bool{}
	for _, sid := range sids {
		sid = strings.TrimSpace(sid)
		if sid == "" || seen[sid] {
			continue
		}
		seen[sid] = true
		p.archiveSession(ctx, host, sid)
	}
}

// recoverPendingEdit 在启动 reconcile 或下一次编辑前处理未收尾的 PendingEdit：
// 替换消息已写入 JSONL 时前滚提交映射与归档旧会话，否则回滚归档新建会话并清掉记录。
func (p *botsPlugin) recoverPendingEdit(ctx context.Context, host *pluginsdk.Host, g Group) (bool, error) {
	if g.PendingEdit == nil {
		return false, nil
	}
	pe := clonePendingEdit(g.PendingEdit)
	raw, err := p.readRawLog(g.ID)
	if err != nil {
		return false, err
	}
	newMsg, found := findPendingReplacement(raw, pe)
	if found {
		if _, err := p.mutateGroup(ctx, host, g.ID, func(cur *Group) error {
			if cur.PendingEdit == nil || cur.PendingEdit.EditSeq != pe.EditSeq || cur.PendingEdit.RequestID != pe.RequestID {
				return nil
			}
			applyPendingEdit(cur, pe, newMsg)
			return nil
		}); err != nil {
			return false, err
		}
		p.resetRuntimeAfterEdit(g.ID, pe.EditSeq, newMsg.Seq)
		p.invalidatePlan(g.ID)
		p.archiveSessionIDs(context.WithoutCancel(ctx), host, pe.OldSessions)
		_, err = p.mutateGroup(ctx, host, g.ID, func(cur *Group) error {
			if cur.PendingEdit != nil && cur.PendingEdit.EditSeq == pe.EditSeq && cur.PendingEdit.RequestID == pe.RequestID {
				cur.PendingEdit = nil
			}
			return nil
		})
		return true, err
	}
	if !pe.Committed {
		p.archiveSessionIDs(context.WithoutCancel(ctx), host, pe.NewSessions)
	}
	_, err = p.mutateGroup(ctx, host, g.ID, func(cur *Group) error {
		if cur.PendingEdit != nil && cur.PendingEdit.EditSeq == pe.EditSeq && cur.PendingEdit.RequestID == pe.RequestID {
			cur.PendingEdit = nil
		}
		return nil
	})
	return true, err
}

func findPendingReplacement(raw []GroupMessage, pe *PendingEdit) (GroupMessage, bool) {
	for i := len(raw) - 1; i >= 0; i-- {
		m := raw[i]
		if pe.NewSeq > 0 && m.Seq == pe.NewSeq && m.Author == AuthorUser {
			return m, true
		}
		if m.Author == AuthorUser && m.ReplacesFrom == pe.EditSeq && m.Seq > pe.EditSeq {
			if pe.RequestID == "" || m.EditRequestID == pe.RequestID {
				return m, true
			}
		}
	}
	return GroupMessage{}, false
}

// prepareReconcile 在启动收拾单群前先恢复未收尾编辑，再读出折叠后的有效消息、更新编辑世代并剔除已撤回安排。
func (p *botsPlugin) prepareReconcile(ctx context.Context, host *pluginsdk.Host, g Group) (Group, []GroupMessage, []planEntry, bool, bool) {
	changed := false
	if g.PendingEdit != nil {
		if ok, err := p.recoverPendingEdit(ctx, host, g); err == nil && ok {
			changed = true
			if next, _, gerr := p.readGroup(ctx, host, g.ID); gerr == nil {
				g = next
			} else {
				return g, nil, nil, changed, false
			}
		}
	}
	msgs, epoch, revoked, err := p.readLogFolded(g.ID)
	if err != nil {
		return g, nil, nil, changed, false
	}
	if epoch > 0 {
		p.mu.Lock()
		if rt := p.runtimeLocked(g.ID); epoch > rt.editEpoch {
			rt.editEpoch = epoch
		}
		p.mu.Unlock()
	}
	entries, err := p.readPlan(g.ID)
	if err != nil || len(entries) == 0 {
		return g, msgs, nil, changed, false
	}
	entries = filterPlanEntries(entries, revoked)
	return g, msgs, entries, changed, len(entries) > 0
}

// filterPlanEntries 剔除落在被撤回区间内的安排日志记录，防止重启后旧计划与旧判断复活。
func filterPlanEntries(entries []planEntry, revoked []seqRange) []planEntry {
	if len(revoked) == 0 {
		return entries
	}
	out := make([]planEntry, 0, len(entries))
	for _, e := range entries {
		if seqRevoked(revoked, e.Round) || (e.Job != nil && seqRevoked(revoked, e.Job.Trigger)) {
			continue
		}
		out = append(out, e)
	}
	return out
}
