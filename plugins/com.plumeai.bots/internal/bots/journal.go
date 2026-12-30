// journal.go 把每一轮的安排记进 <数据目录>/groups/<群组 ID>.plan.jsonl：群主的判断，以及每次回复的派出、
// 开始、收尾或还没开始就被撤掉。回复进度据此在重启后还原群主的判断和撤掉的回复；插件启动时 reconcile 按它
// 收拾以前的实例没做完的安排。行的先后不可靠（几处并发写入），读取时先收齐再算，只认最终状态。
package bots

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	planSuffix = ".plan.jsonl"
	// planJobIDBase 让从安排日志还原的回复 ID 落在 -planJobIDBase 之下，和按消息还原时用的「负的消息序号」错开。
	planJobIDBase = int64(1) << 40
)

// planEntry 是安排日志里的一行，Route 与 Job 二选一；Run 是写下它的插件实例。
type planEntry struct {
	Run   string     `json:"run"`
	Round int64      `json:"round"`
	At    int64      `json:"at"`
	Route *RouteInfo `json:"route,omitempty"`
	Job   *planJob   `json:"job,omitempty"`
}

// planJob 是一次回复走到的一步，Step 取 JobQueued（派出）、JobRunning（开始）、JobDone（已写回群里）或
// JobStopped（还没开始就被撤掉）。开始时另记成员会话、开始前会话里的消息数，以及那时最后一条回复的指纹。
type planJob struct {
	Step    string `json:"step"`
	Attempt string `json:"attempt"`
	Bot     string `json:"bot"`
	Trigger int64  `json:"trigger"`
	By      string `json:"by,omitempty"`
	Session string `json:"session,omitempty"`
	Base    int    `json:"base,omitempty"`
	BaseSum string `json:"baseSum,omitempty"`
	// Project 是这次回复在哪个工作项目里干活（目录），空表示拍档自己的目录。
	Project string `json:"project,omitempty"`
}

// roundPlan 是一轮留在安排日志里、消息文件里没有的东西：群主的判断、还没开始就被撤掉的回复，及各次安排对应的真实会话。
type roundPlan struct {
	route    *RouteInfo
	stopped  []ReplyJob
	sessions map[string]string
}

// groupPlan 是一个群的安排摘要，常驻内存，免得每次刷新回复进度都重读安排日志。
type groupPlan struct {
	stops  int64
	rounds map[int64]*roundPlan
}

func planRel(groupID string) string {
	return groupsDirName + "/" + groupID + planSuffix
}

// newRunID 生成随机标识，用于插件实例与重启后补记的安排。
func newRunID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(buf[:])
}

// textSum 是一段回复的指纹；空回复没有指纹。
func textSum(text string) string {
	if text == "" {
		return ""
	}
	h := fnv.New64a()
	// hash.Hash.Write 按标准库契约永不返回非空错误。
	_, _ = h.Write([]byte(text))
	return strconv.FormatUint(h.Sum64(), 36)
}

// noteLocked 记下一步安排，等 pump 或 flushPlan 写进安排日志；调用方须持有 p.mu。
func (rt *groupRuntime) noteLocked(round int64, route *RouteInfo, job *planJob) {
	e := planEntry{Round: round, At: time.Now().UnixMilli(), Job: job}
	if route != nil {
		cp := *route
		cp.Picked = slices.Clone(route.Picked)
		e.Route = &cp
	}
	rt.plan = append(rt.plan, e)
}

// flushPlan 把群里攒下的安排写进安排日志。
func (p *botsPlugin) flushPlan(groupID string) {
	p.mu.Lock()
	var entries []planEntry
	if rt := p.runtimes[groupID]; rt != nil {
		entries, rt.plan = rt.plan, nil
	}
	p.mu.Unlock()
	p.writePlan(groupID, entries...)
}

// writePlan 把几步安排追加进安排日志并更新摘要；写不进去只影响重启后的还原，不打断回复。
func (p *botsPlugin) writePlan(groupID string, entries ...planEntry) {
	root := p.dataDir(nil)
	if len(entries) == 0 || root == "" || !validGroupID(groupID) {
		return
	}
	var buf []byte
	for i := range entries {
		entries[i].Run = p.run
		if line, err := json.Marshal(entries[i]); err == nil {
			buf = append(append(buf, line...), '\n')
		}
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	if p.gone[groupID] {
		return
	}
	r, err := openGroupsDir(root)
	if err != nil {
		return
	}
	defer r.Close()
	// 先按写入前的文件建好摘要，再追加，这几行才不会被算两次。
	sum, err := p.planSumLocked(r, groupID)
	if err == nil {
		err = appendLines(r, planRel(groupID), buf)
	}
	if err != nil {
		delete(p.plans, groupID)
		return
	}
	for _, e := range entries {
		sum.apply(e)
	}
}

// readPlan 读出群的整份安排日志。
func (p *botsPlugin) readPlan(groupID string) ([]planEntry, error) {
	root := p.dataDir(nil)
	if root == "" || !validGroupID(groupID) {
		return nil, nil
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	r, err := os.OpenRoot(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return readPlanIn(r, groupID)
}

// readPlanIn 读出整份安排日志，跳过写坏或不完整的行。
func readPlanIn(r *os.Root, groupID string) ([]planEntry, error) {
	var out []planEntry
	err := scanLines(r, planRel(groupID), func(line []byte) {
		var e planEntry
		if json.Unmarshal(line, &e) != nil || e.Round <= 0 || (e.Route == nil) == (e.Job == nil) {
			return
		}
		if e.Job != nil && (e.Job.Attempt == "" || e.Job.Bot == "") {
			return
		}
		out = append(out, e)
	})
	return out, err
}

// planSumLocked 返回群的安排摘要，第一次用到时从安排日志读出并剔除已撤回轮次；调用方须持有 p.logMu。
func (p *botsPlugin) planSumLocked(r *os.Root, groupID string) (*groupPlan, error) {
	if sum := p.plans[groupID]; sum != nil {
		return sum, nil
	}
	rawMsgs, err := readRawLogIn(r, groupID)
	if err != nil {
		return nil, err
	}
	_, _, revoked := foldLog(rawMsgs)
	entries, err := readPlanIn(r, groupID)
	if err != nil {
		return nil, err
	}
	entries = filterPlanEntries(entries, revoked)
	sum := &groupPlan{rounds: map[int64]*roundPlan{}}
	for _, e := range entries {
		sum.apply(e)
	}
	if p.plans == nil {
		p.plans = map[string]*groupPlan{}
	}
	p.plans[groupID] = sum
	return sum, nil
}

// apply 把一行安排并进摘要：判断以结束的状态为准，不被后读到的「判断中」覆盖；撤掉的回复按出现顺序编 ID。
func (sum *groupPlan) apply(e planEntry) {
	switch {
	case e.Route != nil:
		rp := sum.round(e.Round)
		if rp.route == nil || rp.route.State == RouteJudging {
			rp.route = e.Route
		}
	case e.Job.Step == JobStopped:
		sum.stops++
		rp := sum.round(e.Round)
		rp.stopped = append(rp.stopped, ReplyJob{
			ID: -(planJobIDBase + sum.stops), Round: e.Round, BotID: e.Job.Bot, Trigger: e.Job.Trigger, By: e.Job.By,
			Project: e.Job.Project, State: JobStopped, QueuedAt: e.At, EndedAt: e.At,
		})
	}
	if e.Job != nil && e.Job.Attempt != "" && e.Job.Session != "" {
		rp := sum.round(e.Round)
		if rp.sessions == nil {
			rp.sessions = map[string]string{}
		}
		if e.Job.Step == JobRunning || rp.sessions[e.Job.Attempt] == "" {
			rp.sessions[e.Job.Attempt] = e.Job.Session
		}
	}
}

func (sum *groupPlan) round(seq int64) *roundPlan {
	rp := sum.rounds[seq]
	if rp == nil {
		rp = &roundPlan{}
		sum.rounds[seq] = rp
	}
	return rp
}

// roundPlans 返回序号不小于 from 的各轮安排摘要（副本）。
func (p *botsPlugin) roundPlans(groupID string, from int64) map[int64]roundPlan {
	out := map[int64]roundPlan{}
	root := p.dataDir(nil)
	if root == "" || !validGroupID(groupID) {
		return out
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	r, err := os.OpenRoot(root)
	if err != nil {
		return out
	}
	defer r.Close()
	sum, err := p.planSumLocked(r, groupID)
	if err != nil {
		return out
	}
	for seq, rp := range sum.rounds {
		if seq >= from {
			out[seq] = roundPlan{route: rp.route, stopped: slices.Clone(rp.stopped), sessions: cloneSessionMap(rp.sessions)}
		}
	}
	return out
}

func cloneSessionMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// StateResult 是 bots.group.state 的返回值：最近若干轮的回复调度、活跃成员会话实时运行态与待确认工作项目。
type StateResult struct {
	Rounds         []Round                `json:"rounds"`
	Active         bool                   `json:"active"`
	PendingProject *PendingProject        `json:"pendingProject,omitempty"`
	Epoch          int64                  `json:"epoch,omitempty"`
	Lives          map[string]SessionLive `json:"lives,omitempty"`
}

// rpcGroupState 合并内存里的调度记录、消息文件、安排日志与实时会话状态。
func (p *botsPlugin) rpcGroupState(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (StateResult, error) {
	var in idArgs
	if err := decodeArgs(raw, &in); err != nil {
		return StateResult{}, err
	}
	g, _, err := p.readGroup(ctx, host, strings.TrimSpace(in.ID))
	if err != nil {
		return StateResult{}, err
	}
	eff, epoch, revoked, err := p.readLogFolded(g.ID)
	if err != nil {
		return StateResult{}, err
	}
	msgs := tailMessages(eff, maxListedMessage)
	live := map[int64]Round{}
	res := StateResult{Rounds: []Round{}, Epoch: epoch}
	p.mu.Lock()
	if rt := p.runtimes[g.ID]; rt != nil {
		for _, r := range rt.rounds {
			if seqRevoked(revoked, r.seq) {
				continue
			}
			out := Round{Seq: r.seq, Goal: r.goal, At: r.at, Jobs: make([]ReplyJob, 0, len(r.jobs)), Route: cloneRoute(r.route)}
			for _, j := range r.jobs {
				out.Jobs = append(out.Jobs, *j)
			}
			live[r.seq] = out
			res.Active = res.Active || r.active()
		}
	}
	p.mu.Unlock()
	from := int64(0)
	if len(msgs) > 0 {
		from = msgs[0].Seq
	}
	res.Rounds = roundsFromLog(g, msgs, live, p.roundPlans(g.ID, from))
	if pp := g.PendingProject; pp != nil {
		name := strings.TrimSpace(pp.Name)
		if name == "" && pp.Dir != "" {
			name = filepath.Base(pp.Dir)
		}
		res.PendingProject = &PendingProject{Seq: pp.Seq, Dir: pp.Dir, Name: name}
	}
	res.Lives = p.snapshotGroupLives(g)
	return res, nil
}

func cloneRoute(rt *RouteInfo) *RouteInfo {
	if rt == nil {
		return nil
	}
	cp := *rt
	cp.Picked = slices.Clone(rt.Picked)
	return &cp
}

// roundsFromLog 以消息文件里的用户消息为轴排出轮次；内存里有的用内存记录，没有的按消息和安排摘要还原。
func roundsFromLog(g Group, msgs []GroupMessage, live map[int64]Round, plans map[int64]roundPlan) []Round {
	var out []Round
	for _, m := range msgs {
		if m.Author != AuthorUser {
			continue
		}
		if r, ok := live[m.Seq]; ok {
			out = append(out, r)
			continue
		}
		if r := roundFromLog(g, msgs, m, plans[m.Seq]); len(r.Jobs) > 0 || r.Route != nil {
			out = append(out, r)
		}
	}
	if len(out) > maxKeptRounds {
		out = out[len(out)-maxKeptRounds:]
	}
	if out == nil {
		out = []Round{}
	}
	return out
}

// roundFromLog 还原用户消息 user 引出的那一轮：每条回复消息算一次回复，再补上还没开始就被撤掉的回复和群主的判断。
// 还停在判断中的不算，那是以前的实例留下的，等 reconcile 收尾。
func roundFromLog(g Group, msgs []GroupMessage, user GroupMessage, rp roundPlan) Round {
	r := Round{Seq: user.Seq, Goal: previewOf(user.Text), At: user.At, Jobs: []ReplyJob{}}
	session := func(botID, dir, branch string) string {
		m, _ := g.member(botID)
		seat, _ := m.seat(dir)
		if own, ok := m.worktreeSeat(dir); ok && branch != "" {
			seat = own
		}
		return seat.SessionID
	}
	for _, x := range msgs {
		if x.Round != user.Seq || x.Author == AuthorUser {
			continue
		}
		state := JobDone
		if x.Status != "" {
			state = x.Status
		}
		sid := rp.sessions[x.Attempt]
		if sid == "" {
			sid = session(x.Author, x.Project, x.Worktree)
		}
		// 从日志还原的回复用负的消息序号当 ID：稳定、唯一，也不会和运行时递增的正 ID 撞上。
		r.Jobs = append(r.Jobs, ReplyJob{
			ID: -x.Seq, Round: user.Seq, BotID: x.Author, SessionID: sid, Project: x.Project,
			Worktree: x.Worktree, Trigger: x.ReplyTo, By: x.By, State: state, StartedAt: x.StartedAt, EndedAt: x.At, ReplySeq: x.Seq,
		})
	}
	for _, j := range rp.stopped {
		j.SessionID = session(j.BotID, j.Project, "")
		r.Jobs = append(r.Jobs, j)
	}
	if rp.route != nil && rp.route.State != RouteJudging {
		r.Route = cloneRoute(rp.route)
	}
	return r
}

// restoreRoundLocked 返回内存里的第 seq 轮；不在内存里（比如重启过）时按消息文件和安排摘要还原回来，
// 回复进度里前面的回复和群主的判断都不丢。调用方须持有 p.mu。
func (rt *groupRuntime) restoreRoundLocked(g Group, msgs []GroupMessage, seq int64, rp roundPlan) *roundState {
	if round := rt.roundLocked(seq); round != nil {
		return round
	}
	round := &roundState{seq: seq, wakes: map[string]int{}}
	if u := slices.IndexFunc(msgs, func(m GroupMessage) bool { return m.Seq == seq && m.Author == AuthorUser }); u >= 0 {
		r := roundFromLog(g, msgs, msgs[u], rp)
		round.goal, round.at, round.route = r.Goal, r.At, r.Route
		for _, j := range r.Jobs {
			round.jobs = append(round.jobs, &j)
			round.wakes[j.BotID]++
		}
	}
	at := slices.IndexFunc(rt.rounds, func(r *roundState) bool { return r.seq > seq })
	if at < 0 {
		at = len(rt.rounds)
	}
	rt.rounds = slices.Insert(rt.rounds, at, round)
	return round
}

// planAttempt 是安排日志里的一次回复：派出时那行、开始时那行（没开始为空），以及是否已经收尾。
type planAttempt struct {
	round   int64
	queued  *planJob
	started *planJob
	startAt int64
	closed  bool
}

// reconcile 收拾以前的插件实例（Plume 退出或插件重启前）没做完的安排。
func (p *botsPlugin) reconcile(ctx context.Context, host *pluginsdk.Host) {
	groups, err := p.loadGroups(ctx, host)
	if err != nil {
		return
	}
	for _, g := range groups {
		if p.reconcileGroup(ctx, host, g) {
			p.notify(ctx, host, "", EventGroupActivity, g.ID)
		}
	}
}

// reconcileGroup 收拾一个群；有改动时返回 true。
func (p *botsPlugin) reconcileGroup(ctx context.Context, host *pluginsdk.Host, g Group) bool {
	g, msgs, entries, changed, ok := p.prepareReconcile(ctx, host, g)
	if !ok {
		return changed
	}
	attempts, order, judging := p.pastPlan(entries)
	fixes := judgingFixes(g, judging, attempts, &order)
	p.writePlan(g.ID, fixes...)
	var open []*planAttempt
	for _, id := range order {
		if a := attempts[id]; a.queued != nil && !a.closed {
			open = append(open, a)
		}
	}
	if len(open) == 0 {
		return changed || len(fixes) > 0
	}
	posted := map[string]bool{}
	for _, m := range msgs {
		posted[m.Attempt] = m.Attempt != ""
	}
	// 先把接不上的都补记成被打断，再统一接着等，还原进内存的轮次才带得上这些补记。
	var resume []*planAttempt
	for _, a := range open {
		switch {
		case posted[a.queued.Attempt]:
			// 回复已写回群里，只是收尾那行没来得及写。
			p.writePlan(g.ID, planEntry{Round: a.round, At: time.Now().UnixMilli(), Job: a.step(JobDone)})
		case a.started != nil && p.stillReplying(ctx, host, g, a.started):
			resume = append(resume, a)
		default:
			p.interrupt(ctx, host, g.ID, a)
		}
	}
	if len(resume) > 0 {
		p.resumeJobs(ctx, host, g, resume)
	}
	return true
}

// pastPlan 从安排日志里挑出以前的实例留下的安排：各次回复（order 是首次出现的顺序），以及还停在判断中的轮次。
func (p *botsPlugin) pastPlan(entries []planEntry) (map[string]*planAttempt, []string, []planEntry) {
	attempts := map[string]*planAttempt{}
	var order []string
	routes := map[int64]planEntry{}
	var rounds []int64
	for _, e := range entries {
		if e.Route != nil {
			if e.Run == p.run {
				continue
			}
			cur, seen := routes[e.Round]
			if !seen {
				rounds = append(rounds, e.Round)
			}
			if !seen || cur.Route.State == RouteJudging {
				routes[e.Round] = e
			}
			continue
		}
		j := e.Job
		a := attempts[j.Attempt]
		if a == nil {
			a = &planAttempt{}
			attempts[j.Attempt] = a
			order = append(order, j.Attempt)
		}
		switch j.Step {
		case JobQueued:
			if e.Run != p.run {
				a.round, a.queued = e.Round, j
			}
		case JobRunning:
			a.started, a.startAt = j, e.At
		case JobDone, JobStopped:
			a.closed = true
		}
	}
	var judging []planEntry
	for _, seq := range rounds {
		if e := routes[seq]; e.Route.State == RouteJudging {
			judging = append(judging, e)
		}
	}
	return attempts, order, judging
}

// judgingFixes 给判断到一半就退出的轮次补上结局：判断记成被打断，改由现在的群主回复。
func judgingFixes(g Group, judging []planEntry, attempts map[string]*planAttempt, order *[]string) []planEntry {
	owner := g.owner()
	if owner == "" {
		return nil
	}
	now := time.Now().UnixMilli()
	var fixes []planEntry
	for _, e := range judging {
		route := &RouteInfo{Owner: e.Route.Owner, State: RouteFailed, Error: RouteInterrupted, Picked: []string{owner}}
		job := &planJob{Step: JobQueued, Attempt: newRunID(), Bot: owner, Trigger: e.Round, By: AuthorUser}
		fixes = append(fixes, planEntry{Round: e.Round, At: now, Route: route}, planEntry{Round: e.Round, At: now, Job: job})
		attempts[job.Attempt] = &planAttempt{round: e.Round, queued: job}
		*order = append(*order, job.Attempt)
	}
	return fixes
}

// step 把这次回复的一步写成安排日志里的一行。
func (a *planAttempt) step(step string) *planJob {
	q := a.queued
	return &planJob{Step: step, Attempt: q.Attempt, Bot: q.Bot, Trigger: q.Trigger, By: q.By, Project: q.Project}
}

// stillReplying 看开始了却没收尾的那次回复在成员会话里有没有动静：会话还在回，或者比开始时多出了消息。
func (p *botsPlugin) stillReplying(ctx context.Context, host *pluginsdk.Host, g Group, started *planJob) bool {
	m, ok := g.member(started.Bot)
	if !ok || !m.owns(started.Session) {
		return false
	}
	rep, err := p.report(ctx, host, started.Session)
	return err == nil && (rep.running() || rep.MessageCount > started.Base)
}

// interrupt 把没收尾的一次回复记成被 Plume 退出打断：群里补一条可以重试的失败，安排日志里记下收尾。
func (p *botsPlugin) interrupt(ctx context.Context, host *pluginsdk.Host, groupID string, a *planAttempt) {
	q := a.queued
	msg, err := p.postMessage(ctx, host, groupID, GroupMessage{
		Author: q.Bot, At: time.Now().UnixMilli(), Round: a.round, ReplyTo: q.Trigger, By: q.By,
		Status: StatusFailed, Reason: FailInterrupted, Attempt: q.Attempt, Project: q.Project,
	})
	if err == nil {
		p.writePlan(groupID, planEntry{Round: a.round, At: msg.At, Job: a.step(JobDone)})
	}
}

// resumeJobs 把还能接上的回复登记成进行中（沿用原来的安排编号），各自等成员这一轮结束后照常写回、接力。
func (p *botsPlugin) resumeJobs(ctx context.Context, host *pluginsdk.Host, g Group, list []*planAttempt) {
	msgs, _ := p.readLog(g.ID, 0, 0)
	plans := p.roundPlans(g.ID, 0)
	var jobs []*ReplyJob
	var bases, skipped []*planAttempt
	p.mu.Lock()
	rt := p.runtimeLocked(g.ID)
	rt.concurrency = g.concurrency()
	life := p.life
	for _, a := range list {
		s := a.started
		if rt.running[s.Bot] != nil {
			skipped = append(skipped, a)
			continue
		}
		round := rt.restoreRoundLocked(g, msgs, a.round, plans[a.round])
		rt.nextJob++
		job := &ReplyJob{
			ID: rt.nextJob, Round: a.round, BotID: s.Bot, SessionID: s.Session, Project: s.Project, Trigger: s.Trigger, By: s.By,
			State: JobRunning, QueuedAt: a.startAt, StartedAt: a.startAt, attempt: s.Attempt, editEpoch: rt.editEpoch,
		}
		// 在自己工作树里干的照旧算隔离，干完照样交给群主合回。
		if m, ok := g.member(s.Bot); ok {
			job.Worktree = m.branchOf(s.Session)
			job.isolate = job.Worktree != ""
		}
		round.jobs = append(round.jobs, job)
		round.wakes[s.Bot]++
		rt.running[s.Bot] = job
		jobs, bases = append(jobs, job), append(bases, a)
	}
	p.mu.Unlock()
	for _, a := range skipped {
		p.interrupt(ctx, host, g.ID, a)
	}
	if life == nil {
		life = context.Background()
	}
	for i, job := range jobs {
		go p.resumeJob(life, host, g.ID, job, bases[i].started.Base, bases[i].started.BaseSum)
	}
}

// resumeJob 接着等重启前就开始了的一次回复，结束后照常写回；插件又在关闭时不写回（见 exiting），留给下一次 reconcile。
func (p *botsPlugin) resumeJob(life context.Context, host *pluginsdk.Host, groupID string, job *ReplyJob, base int, baseSum string) {
	out := p.awaitOutcome(life, host, job, job.SessionID, base, baseSum)
	if exiting(life, out.cause) {
		return
	}
	p.finishJob(life, host, groupID, job, out)
}
