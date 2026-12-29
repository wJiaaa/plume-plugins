// runner.go 调度群里的回复：每条用户消息开一轮，按并发上限排队唤起成员会话，
// 等成员回完把回复写回群里，再按回复里的 @ 接力。调度状态在内存里，每一步安排另记进安排日志（见 journal.go）
// 供重启后还原；持锁期间绝不调用 host。
package bots

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// 回复的调度状态。
const (
	JobQueued  = "queued"
	JobRunning = "running"
	JobDone    = "done"
	JobStopped = "stopped"
	JobFailed  = "failed"
)

const (
	maxRelaysPerRound = 3
	maxWakesPerMember = 2
	maxKeptRounds     = 20
	waitSlice         = 30 * time.Second
	startGrace        = 20 * time.Second
	pollInterval      = 300 * time.Millisecond
)

// ReplyJob 是一次成员回复的调度记录。
type ReplyJob struct {
	ID    int64  `json:"id"`
	Round int64  `json:"round"`
	BotID string `json:"botId"`
	// SessionID 是这次实际用的会话；项目里还没开会话时为空，开工时补上。
	SessionID string `json:"sessionId"`
	// Project 是这次在哪个工作项目里干活（目录），空表示拍档自己的目录。
	Project string `json:"project,omitempty"`
	// Worktree 非空时这次在拍档自己的工作树里干活（别的拍档正占着项目目录），是那棵工作树的分支。
	Worktree  string `json:"worktree,omitempty"`
	Trigger   int64  `json:"trigger"`
	By        string `json:"by"`
	State     string `json:"state"`
	QueuedAt  int64  `json:"queuedAt"`
	StartedAt int64  `json:"startedAt,omitempty"`
	EndedAt   int64  `json:"endedAt,omitempty"`
	ReplySeq  int64  `json:"replySeq,omitempty"`

	stopReq   bool
	model     string
	editEpoch int64
	// attempt 是这次安排的编号，安排日志和写回群里的消息都带着它，重启后据此认出哪些回复已经收尾。
	attempt string
	// candidates 非空时，这条消息认出了几个项目，要成员先问用户是哪一个。
	candidates []GroupProject
	// Merge 表示这是群主的合回任务，总在项目目录本身里做（见 project.go）。
	Merge bool `json:"merge,omitempty"`
	// isolate 表示开始时别的拍档正在项目目录里干活，这次到自己的工作树里干。
	isolate bool
}

func (j *ReplyJob) active() bool { return j.State == JobQueued || j.State == JobRunning }

// Round 是一条用户消息引出的全部回复，供执行流程面板展示。
type Round struct {
	Seq  int64      `json:"seq"`
	Goal string     `json:"goal"`
	At   int64      `json:"at"`
	Jobs []ReplyJob `json:"jobs"`
	// Route 是没人被 @ 时群主的判断；重启后从安排日志还原。
	Route *RouteInfo `json:"route,omitempty"`
}

type roundState struct {
	seq     int64
	goal    string
	at      int64
	relays  int
	stopped bool
	wakes   map[string]int
	jobs    []*ReplyJob
	// route 与 cancelRoute 只在没人被 @ 的轮次里有：群主判断的进度，以及停止时用来撤掉判断。
	route       *RouteInfo
	cancelRoute context.CancelFunc
	// target 是从这一轮用户消息里认出的项目，群主派活时也按它落位。
	target    roundTarget
	editEpoch int64
}

func (r *roundState) active() bool {
	if r.route != nil && r.route.State == RouteJudging {
		return true
	}
	return slices.ContainsFunc(r.jobs, (*ReplyJob).active)
}

type groupRuntime struct {
	run         string
	concurrency int
	nextJob     int64
	editEpoch   int64
	rounds      []*roundState
	queue       []*ReplyJob
	running     map[string]*ReplyJob
	models      map[string]string
	// plan 是还没写进安排日志的几步安排，由 pump 或 flushPlan 写盘。
	plan []planEntry
}

// runtimeLocked 返回（必要时新建）群的调度状态；调用方须持有 p.mu。
func (p *botsPlugin) runtimeLocked(groupID string) *groupRuntime {
	rt := p.runtimes[groupID]
	if rt == nil {
		rt = &groupRuntime{run: p.run, concurrency: defaultConcurrency, running: map[string]*ReplyJob{}, models: map[string]string{}}
		p.runtimes[groupID] = rt
	}
	return rt
}

func (p *botsPlugin) dropRuntime(groupID string) {
	p.mu.Lock()
	delete(p.runtimes, groupID)
	p.mu.Unlock()
}

// enqueueLocked 为 botID 排一次回复，at 是它这次在哪干活；它已不在群里时不排，返回 nil。调用方须持有 p.mu。
func (rt *groupRuntime) enqueueLocked(round *roundState, g Group, botID string, trigger int64, by string, at jobPlace) *ReplyJob {
	m, ok := g.member(botID)
	if !ok {
		return nil
	}
	seat, _ := m.seat(at.dir)
	rt.nextJob++
	job := &ReplyJob{
		ID: rt.nextJob, Round: round.seq, BotID: botID, SessionID: seat.SessionID, Project: at.dir, Trigger: trigger, By: by,
		State: JobQueued, QueuedAt: time.Now().UnixMilli(), model: rt.models[botID], editEpoch: rt.editEpoch,
		attempt: rt.run + "-" + strconv.FormatInt(rt.nextJob, 36), candidates: at.candidates,
	}
	round.jobs = append(round.jobs, job)
	round.wakes[botID]++
	rt.queue = append(rt.queue, job)
	rt.noteLocked(round.seq, nil, job.plan(JobQueued))
	return job
}

// plan 把这次回复的一步写成安排日志里的一行。
func (j *ReplyJob) plan(step string) *planJob {
	return &planJob{Step: step, Attempt: j.attempt, Bot: j.BotID, Trigger: j.Trigger, By: j.By, Project: j.Project}
}

// SendResult 是 bots.group.send 的返回值。
type SendResult struct {
	Message    GroupMessage `json:"message"`
	Recipients []string     `json:"recipients"`
	Epoch      int64        `json:"epoch,omitempty"`
}

type sendArgs struct {
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	Attachments []string `json:"attachments,omitempty"`
	EditSeq     int64    `json:"editSeq,omitempty"`
	RequestID   string   `json:"requestId,omitempty"`
	// KnownProjects 是视图从 Plume 项目列表传来的项目，只用来认这条消息说的是哪个项目。
	KnownProjects []knownProject `json:"knownProjects,omitempty"`
}

// rpcGroupSend 记下用户消息（或原地编辑最后一条用户消息），认出项目后按 @ 排好回复并开始调度。
func (p *botsPlugin) rpcGroupSend(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (SendResult, error) {
	var in sendArgs
	if err := decodeArgs(raw, &in); err != nil {
		return SendResult{}, err
	}
	text := strings.TrimSpace(in.Text)
	atts, err := cleanAttachments(in.Attachments)
	if err != nil {
		return SendResult{}, err
	}
	if text == "" && len(atts) == 0 {
		return SendResult{}, invalid("message is empty")
	}
	gid := strings.TrimSpace(in.ID)
	unlock, err := p.acquireGroupOp(ctx, gid)
	if err != nil {
		return SendResult{}, err
	}
	defer unlock()
	g, bots, err := p.readGroup(ctx, host, gid)
	if err != nil {
		return SendResult{}, err
	}
	if in.EditSeq != 0 {
		return p.editGroup(ctx, host, g, bots, in, text, atts)
	}
	msg, err := p.postMessage(ctx, host, g.ID, GroupMessage{Author: AuthorUser, Text: text, Attachments: atts, At: time.Now().UnixMilli()})
	if err != nil {
		return SendResult{}, err
	}
	g, target, ok := p.projectTarget(ctx, host, g, msg, in.KnownProjects)
	if !ok {
		return SendResult{Message: msg, Recipients: []string{}, Epoch: p.logEpochOf(g.ID)}, nil
	}
	return SendResult{Message: msg, Recipients: p.dispatch(ctx, host, g, bots, msg, target), Epoch: p.logEpochOf(g.ID)}, nil
}

// dispatch 为用户消息 msg 开一轮：@ 到的成员按 target 落位排队，谁都没 @ 时交给群主判断；返回 @ 到的成员。
func (p *botsPlugin) dispatch(ctx context.Context, host *pluginsdk.Host, g Group, bots []Bot, msg GroupMessage, target roundTarget) []string {
	recipients, curEpoch := userRecipients(g, bots, msg.Text), p.logEpochOf(g.ID)
	p.mu.Lock()
	rt := p.runtimeLocked(g.ID)
	rt.concurrency, rt.editEpoch = g.concurrency(), max(rt.editEpoch, curEpoch)
	// 每轮都按记录取成员的模型，配置里改了模型，下一轮就用新的。
	for _, b := range bots {
		rt.models[b.ID] = b.Model
	}
	round := &roundState{seq: msg.Seq, goal: previewOf(msg.Text), at: msg.At, wakes: map[string]int{}, target: target, editEpoch: rt.editEpoch}
	rt.rounds = append(rt.rounds, round)
	for _, id := range recipients {
		rt.enqueueLocked(round, g, id, msg.Seq, AuthorUser, g.place(id, target))
	}
	var judging context.Context
	if len(recipients) == 0 {
		judging = p.startRouteLocked(rt, round, g.owner())
	}
	rt.trimRoundsLocked()
	routeHost := p.host
	p.mu.Unlock()
	if judging != nil {
		if routeHost == nil {
			routeHost = host
		}
		p.flushPlan(g.ID)
		go p.judge(judging, routeHost, rt, round, g, bots, msg)
		p.notify(ctx, host, "", EventGroupActivity, g.ID)
	} else {
		p.pump(g.ID)
	}
	if len(recipients) == 0 {
		recipients = []string{}
	}
	return recipients
}

// trimRoundsLocked 只保留最近的若干轮，进行中的轮次不丢。
func (rt *groupRuntime) trimRoundsLocked() {
	for len(rt.rounds) > maxKeptRounds && !rt.rounds[0].active() {
		rt.rounds = rt.rounds[1:]
	}
}

// postMessage 追加群消息，并把最新一条的摘要记到群记录上供左栏显示；系统提示不算新消息，左栏预览、最后时间与未读都不变。
// 用户发的消息还会把群从「已归档」里拿回来。
func (p *botsPlugin) postMessage(ctx context.Context, host *pluginsdk.Host, groupID string, msg GroupMessage) (GroupMessage, error) {
	msg, err := p.appendLog(groupID, msg)
	if err != nil || msg.Author == AuthorSystem {
		return msg, err
	}
	// 摘要同步失败不回滚已落盘的群消息；下次新消息或启动恢复会自动对齐。
	_, _ = p.mutateGroup(ctx, host, groupID, func(g *Group) error {
		if msg.Seq <= g.LastSeq {
			return errors.New("stale")
		}
		g.LastSeq, g.LastAt = msg.Seq, msg.At
		if msg.Author == AuthorUser {
			g.Archived = false
		}
		if msg.Text != "" {
			g.LastAuthor, g.LastText = msg.Author, previewOf(msg.Text)
		}
		return nil
	})
	return msg, nil
}

// pump 先把攒下的安排写进安排日志，再在并发上限内启动排在最前、且该成员没在回复的任务。
func (p *botsPlugin) pump(groupID string) {
	p.mu.Lock()
	rt := p.runtimes[groupID]
	host, life := p.host, p.life
	var plan []planEntry
	if rt != nil {
		plan, rt.plan = rt.plan, nil
	}
	var start []*ReplyJob
	for rt != nil && host != nil && len(rt.running) < rt.concurrency {
		i := slices.IndexFunc(rt.queue, func(j *ReplyJob) bool { return p.canStartLocked(rt, j) })
		if i < 0 {
			break
		}
		job := rt.queue[i]
		rt.queue = slices.Delete(rt.queue, i, i+1)
		job.State, job.StartedAt = JobRunning, time.Now().UnixMilli()
		job.isolate = job.Project != "" && !job.Merge && p.sharedBusyLocked(job.Project, job)
		rt.running[job.BotID] = job
		start = append(start, job)
	}
	p.mu.Unlock()
	p.writePlan(groupID, plan...)
	if life == nil {
		life = context.Background()
	}
	for _, job := range start {
		go p.runJob(life, host, groupID, job)
	}
	if len(start) > 0 {
		p.notify(life, host, "", EventGroupActivity, groupID)
	}
}

// runJob 跑完一次成员回复并收尾；插件正在关闭时不写回（见 exiting）。
func (p *botsPlugin) runJob(life context.Context, host *pluginsdk.Host, groupID string, job *ReplyJob) {
	out := p.executeJob(life, host, groupID, job)
	if exiting(life, out.cause) {
		return
	}
	p.finishJob(life, host, groupID, job, out)
}

// executeJob 把这一轮输入发给成员在这次干活位置上的会话（项目里还没有就先开），等它回到空闲，再按这一轮怎么结束的
// 判断回复是否成功。
func (p *botsPlugin) executeJob(ctx context.Context, host *pluginsdk.Host, groupID string, job *ReplyJob) jobOutcome {
	if p.jobStale(groupID, job) {
		return jobOutcome{state: JobStopped}
	}
	g, bots, err := p.readGroup(ctx, host, groupID)
	if err != nil {
		return failedBy(err)
	}
	_, ok := g.member(job.BotID)
	self := indexOfBot(bots, job.BotID)
	if !ok || self < 0 {
		return failed(FailUnavailable, "")
	}
	seat, err := p.takeSeat(ctx, host, g, bots[self], job.Project, job.isolate)
	if isMemberGone(err) {
		return failed(FailUnavailable, "")
	} else if err != nil {
		return failedBy(err)
	}
	p.mu.Lock()
	prevSID := job.SessionID
	job.SessionID, job.Worktree, job.isolate = seat.SessionID, seat.Worktree, seat.Worktree != ""
	stopped := job.stopReq
	p.mu.Unlock()
	if stopped {
		return jobOutcome{state: JobStopped}
	}
	if seat.SessionID != "" && seat.SessionID != prevSID {
		// 因为成员头一回在项目里干活时 pump 先发出的通知里会话为空，所以会话落定后补发一次，避免界面一直停在空会话。
		p.notify(ctx, host, "", EventGroupActivity, groupID)
	}
	// 重试时成员已经看过触发消息，从触发消息前一条读起，保证它还在。
	msgs, err := p.readLog(groupID, min(seat.Seen, job.Trigger-1), 0)
	if err != nil {
		return failedBy(err)
	}
	in := turnInput{locale: host.Locale(), group: g, self: bots[self], bots: bots}
	lastSeq, found := collectTurnInput(&in, msgs, seat.Seen, job.Trigger)
	if !found {
		return failed(FailUnavailable, "")
	}
	if err := p.prepareExtras(g, seat, job, &in); err != nil {
		return failedBy(err)
	}
	base, err := p.report(ctx, host, seat.SessionID)
	if err != nil {
		return failedBy(err)
	}
	// 先记下开始前会话里有几条消息，重启后据此认出这一轮写出的回复（见 reconcile）。
	baseSum := textSum(base.Text)
	started := job.plan(JobRunning)
	started.Session, started.Base, started.BaseSum = seat.SessionID, base.MessageCount, baseSum
	p.writePlan(groupID, planEntry{Round: job.Round, At: job.StartedAt, Job: started})
	start := pluginapi.SubsessionStartRequest{
		SessionID:     seat.SessionID,
		Prompt:        in.render(),
		Model:         job.model,
		ApprovalScope: groupApprovalScope(groupID),
		PeerInbound:   seatStartPeerInbound(bots[self]),
	}
	if seat.Dir != "" {
		// 项目会话每轮带上拍档当前设的档位，拍档改了下一轮就按新的走；自己目录里的会话由那里的配置管。
		start.PermissionMode = seatPermission(bots[self])
	}
	if p.jobStale(groupID, job) {
		return jobOutcome{state: JobStopped}
	}
	if err := pluginsdk.RetryQuota(ctx, func() error {
		_, err := host.Subsessions().Start(ctx, start)
		return err
	}); err != nil {
		return failedBy(err)
	}
	// 输入送到了才记成看过；没送到时重试还能带上这段聊天。开工的项目记成成员和群最近用的项目。
	if !p.jobStale(groupID, job) {
		// 进度标记失败不阻断已启动的成员回合。
		_, _ = p.mutateGroup(ctx, host, groupID, func(g *Group) error {
			for i := range g.Members {
				if g.Members[i].BotID == job.BotID {
					g.Members[i].markSeat(seat.SessionID, lastSeq)
					g.Members[i].Project = cmp.Or(job.Project, g.Members[i].Project)
				}
			}
			g.ActiveProject = cmp.Or(job.Project, g.ActiveProject)
			return nil
		})
	}
	return p.awaitOutcome(ctx, host, job, seat.SessionID, base.MessageCount, baseSum)
}

// awaitOutcome 等成员这一轮结束，再按怎么结束的给出结果；base 是开始前会话里的消息数，baseSum 是那时最后一条
// 回复的指纹。重启后接着等上次没回完的成员也走这里。
func (p *botsPlugin) awaitOutcome(ctx context.Context, host *pluginsdk.Host, job *ReplyJob, sessionID string, base int, baseSum string) jobOutcome {
	final, err := p.awaitIdle(ctx, host, sessionID, base)
	p.mu.Lock()
	stopped := job.stopReq
	p.mu.Unlock()
	switch {
	case err != nil && stopped:
		return jobOutcome{state: JobStopped}
	case errors.Is(err, errNeverStarted):
		return failed(FailNotStarted, "")
	case err != nil:
		return failedBy(err)
	}
	if textSum(final.Text) == baseSum {
		final.Text = "" // 还是开始前的那条旧回复，不算这一轮写出的
	}
	out := finalOutcome(stopped, sessionReport{MessageCount: base}, final)
	out.changed = final.Changed
	return out
}

// sessionReport 是从成员会话汇报里取出的几项；StopReason、StopError 说明最近一轮怎么结束的，Changed 是宿主记下的那一轮改动的文件。
type sessionReport struct {
	Status       string
	MessageCount int
	Text         string
	StopReason   string
	StopError    string
	Changed      []string
}

func (r sessionReport) running() bool { return r.Status == "running" }

func (p *botsPlugin) report(ctx context.Context, host *pluginsdk.Host, sessionID string) (sessionReport, error) {
	var res pluginapi.SubsessionReportResponse
	err := pluginsdk.RetryQuota(ctx, func() (err error) {
		res, err = host.Subsessions().Report(ctx, pluginapi.SubsessionReportRequest{SessionID: sessionID})
		return err
	})
	if err != nil {
		return sessionReport{}, err
	}
	var raw struct {
		Status       string `json:"status"`
		MessageCount int    `json:"messageCount"`
		StopReason   string `json:"stopReason"`
		StopError    string `json:"stopError"`
	}
	if len(res.Report) > 0 {
		// 兼容精简报告载荷，缺省字段按零值处理。
		_ = json.Unmarshal(res.Report, &raw)
	}
	return sessionReport{
		Status: raw.Status, MessageCount: raw.MessageCount, Text: strings.TrimSpace(res.ResultText),
		StopReason: raw.StopReason, StopError: raw.StopError, Changed: res.ChangedFiles,
	}, nil
}

var errNeverStarted = errors.New("bots: member turn never started")

// awaitIdle 等成员这一轮结束：先确认它真的开始了（会话转入运行或消息变多），再阻塞等它回到空闲。
func (p *botsPlugin) awaitIdle(ctx context.Context, host *pluginsdk.Host, sessionID string, base int) (sessionReport, error) {
	started := false
	deadline := time.Now().Add(startGrace)
	for {
		rep, err := p.report(ctx, host, sessionID)
		if err != nil {
			return rep, err
		}
		started = started || rep.running() || rep.MessageCount > base
		switch {
		case started && !rep.running():
			return rep, nil
		case !started && time.Now().After(deadline):
			return rep, errNeverStarted
		case !started:
			if !sleepCtx(ctx, pollInterval) {
				return rep, ctx.Err()
			}
			continue
		}
		if _, err := host.Subsessions().Wait(ctx, pluginapi.SubsessionWaitRequest{
			SessionID: sessionID, TimeoutMs: waitSlice.Milliseconds(),
		}); err != nil && !sleepCtx(ctx, time.Second) {
			return rep, ctx.Err()
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// finishJob 把回复写回群里并在安排日志里记下收尾，按回复里的 @ 安排接力，再继续调度。
func (p *botsPlugin) finishJob(ctx context.Context, host *pluginsdk.Host, groupID string, job *ReplyJob, out jobOutcome) {
	if p.jobStale(groupID, job) {
		p.finishStaleJob(groupID, job)
		return
	}
	status := ""
	if out.state != JobDone {
		status = out.state
	}
	text, handoff := splitHandoff(out.text)
	msg, err := p.postMessage(ctx, host, groupID, GroupMessage{
		Author: job.BotID, Text: text, At: time.Now().UnixMilli(), Round: job.Round,
		ReplyTo: job.Trigger, By: job.By, StartedAt: job.StartedAt, Status: status,
		Reason: out.reason, Error: out.detail, Attempt: job.attempt, Handoff: handoff, Project: job.Project,
		Worktree: job.Worktree, Changed: out.changed,
	})
	if err == nil {
		p.writePlan(groupID, planEntry{Round: job.Round, At: msg.At, Job: job.plan(JobDone)})
	}
	var relays []string
	g, bots, gerr := p.readGroup(ctx, host, groupID)
	done := err == nil && gerr == nil && out.state == JobDone
	if done {
		relays = relayTargets(g, bots, job.BotID, text)
	}
	p.mu.Lock()
	job.State, job.EndedAt = out.state, time.Now().UnixMilli()
	if err == nil {
		job.ReplySeq = msg.Seq
	}
	if rt := p.runtimes[groupID]; rt != nil {
		if rt.running[job.BotID] == job {
			delete(rt.running, job.BotID)
		}
		if round := rt.roundLocked(job.Round); round != nil && !round.stopped {
			// 在自己工作树里干完的，交给群主合回；回复里也 @ 了群主时并进合回任务。
			merger := ""
			if done && job.Worktree != "" {
				merger = rt.mergeBackLocked(round, g, job, msg.Seq)
			}
			for _, id := range relays {
				if round.relays >= maxRelaysPerRound {
					break
				}
				if round.wakes[id] >= maxWakesPerMember || id == merger || rt.hasQueuedLocked(round.seq, id) {
					continue
				}
				round.relays++
				rt.enqueueLocked(round, g, id, msg.Seq, job.BotID, g.relayPlace(text, job.Project))
			}
		}
	}
	p.mu.Unlock()
	p.notify(ctx, host, "", EventGroupActivity, groupID)
	p.pump(groupID)
	p.pumpWaiting(job.Project, groupID)
}

func (rt *groupRuntime) roundLocked(seq int64) *roundState {
	for _, r := range rt.rounds {
		if r.seq == seq {
			return r
		}
	}
	return nil
}

type stopArgs struct {
	ID    string `json:"id"`
	BotID string `json:"botId,omitempty"`
}

func (p *botsPlugin) rpcGroupStop(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string]bool, error) {
	var in stopArgs
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	p.stopReplies(ctx, host, strings.TrimSpace(in.ID), strings.TrimSpace(in.BotID))
	return map[string]bool{"ok": true}, nil
}

// stopReplies 撤掉排队中的回复并停止正在回复的成员；botID 为空表示整个群，同时不再接力。
func (p *botsPlugin) stopReplies(ctx context.Context, host *pluginsdk.Host, groupID, botID string) {
	now := time.Now().UnixMilli()
	var sessions []string
	p.mu.Lock()
	rt := p.runtimes[groupID]
	if rt != nil {
		rt.queue = slices.DeleteFunc(rt.queue, func(j *ReplyJob) bool {
			if botID != "" && j.BotID != botID {
				return false
			}
			j.State, j.EndedAt = JobStopped, now
			rt.noteLocked(j.Round, nil, j.plan(JobStopped))
			return true
		})
		for id, j := range rt.running {
			if botID == "" || id == botID {
				j.stopReq = true
				// 项目会话还没开好时没有会话可停，开好后 executeJob 看到 stopReq 就不再开工。
				if j.SessionID != "" {
					sessions = append(sessions, j.SessionID)
				}
			}
		}
		if botID == "" {
			for _, r := range rt.rounds {
				r.stopped = true
				// 群主还在判断的轮次直接撤掉判断，谁也不再派。
				if r.route != nil && r.route.State == RouteJudging {
					r.route.State = RouteStopped
					r.cancelRoute()
					rt.noteLocked(r.seq, r.route, nil)
				}
			}
		}
	}
	p.mu.Unlock()
	p.flushPlan(groupID)
	for _, sid := range sessions {
		payload, _ := json.Marshal(map[string]string{"sessionId": sid})
		// 停止信号尽力送达；会话已自然结束返回错误可安全忽略。
		_, _ = host.Capability(ctx, pluginapi.CapSessionsWrite, "stop", "", sid, payload)
	}
	if rt != nil {
		p.notify(ctx, host, "", EventGroupActivity, groupID)
	}
}
