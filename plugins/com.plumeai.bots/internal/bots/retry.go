// retry.go 说明成员为什么没回复成功，并让用户针对同一条消息叫它再回复一次。
package bots

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// 没回复成功的原因，写在群消息的 reason 上，界面按它给出说明。
const (
	// FailError 表示模型或执行出错，消息的 error 里是原文。
	FailError = "error"
	// FailMaxTurns 表示步数用完，没做完就停了。
	FailMaxTurns = "max_turns"
	// FailStalled 表示一直在重复同样的操作，被自动停下。
	FailStalled = "stalled"
	// FailInterrupted 表示 Plume 中途退出，回复被打断。
	FailInterrupted = "interrupted"
	// FailNoReply 表示这一轮结束了，但没写出回复。
	FailNoReply = "no_reply"
	// FailNotStarted 表示会话一直没开始回复。
	FailNotStarted = "not_started"
	// FailUnavailable 表示成员已不在群里，或要回复的消息找不到了。
	FailUnavailable = "unavailable"

	maxFailDetailBytes = 600
)

// 宿主汇报里最近一轮的结束原因。
const (
	stopError       = "error"
	stopAborted     = "aborted"
	stopMaxTurns    = "max_turns"
	stopStalled     = "stalled"
	stopInterrupted = "interrupted"
)

// jobOutcome 是一次成员回复的结果；没回复成功时 reason 说明原因，detail 是出错原文，cause 是出错时的原错误；
// changed 是宿主记下的这一轮改动的文件（没回复成功也照记，文件确实改了）。
type jobOutcome struct {
	state, text, reason, detail string
	cause                       error
	changed                     []string
}

func failed(reason, detail string) jobOutcome {
	return jobOutcome{state: JobFailed, reason: reason, detail: clipDetail(detail)}
}

// failedBy 是出错没回复成功的结果，留着原错误，供判断是不是插件正在关闭引起的（见 exiting）。
func failedBy(err error) jobOutcome {
	out := failed(FailError, err.Error())
	out.cause = err
	return out
}

// exitGrace 是宿主调用报插件关闭类错误后，等 life 取消的最长时间。
const exitGrace = 2 * time.Second

// exiting 判断插件是不是正在关闭，这时回复与群主的判断都不写回，留给下次启动按被打断收尾（见 reconcile）。
func exiting(life context.Context, err error) bool {
	if life == nil {
		return false
	}
	var apiErr *pluginapi.Error
	if life.Err() == nil && errors.As(err, &apiErr) && (apiErr.Code == pluginapi.CodeProcessExited || apiErr.Code == pluginapi.CodeCancelled) {
		sleepCtx(life, exitGrace)
	}
	return life.Err() != nil
}

// finalOutcome 按这一轮怎么结束的给出结果：写出了新回复、而且正常结束才算成功；
// 出错或被叫停前写出的部分照样留下，方便用户看到它做到了哪里。
func finalOutcome(stopped bool, base, final sessionReport) jobOutcome {
	text := ""
	if final.MessageCount > base.MessageCount+1 && final.Text != "" && final.Text != base.Text {
		text = final.Text
	}
	if stopped || final.StopReason == stopAborted {
		return jobOutcome{state: JobStopped, text: text}
	}
	out := jobOutcome{state: JobFailed, text: text}
	switch final.StopReason {
	case stopError:
		out.reason, out.detail = FailError, clipDetail(final.StopError)
	case stopMaxTurns:
		out.reason = FailMaxTurns
	case stopStalled:
		out.reason = FailStalled
	case stopInterrupted:
		out.reason = FailInterrupted
	default:
		if text != "" {
			return jobOutcome{state: JobDone, text: text}
		}
		out.reason = FailNoReply
	}
	return out
}

// clipDetail 去掉首尾空白，过长时按字符边界截断。
func clipDetail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxFailDetailBytes {
		return s
	}
	cut := maxFailDetailBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

type retryArgs struct {
	ID  string `json:"id"`
	Seq int64  `json:"seq"`
}

// rpcGroupRetry 让没回复成功的成员针对同一条消息再回复一次；它后来已经回过、或者正在回复时不再重复安排。
func (p *botsPlugin) rpcGroupRetry(ctx context.Context, host *pluginsdk.Host, raw json.RawMessage) (map[string]bool, error) {
	var in retryArgs
	if err := decodeArgs(raw, &in); err != nil {
		return nil, err
	}
	gid := strings.TrimSpace(in.ID)
	unlock, err := p.acquireGroupOp(ctx, gid)
	if err != nil {
		return nil, err
	}
	defer unlock()
	g, bots, err := p.readGroup(ctx, host, gid)
	if err != nil {
		return nil, err
	}
	msgs, err := p.readLog(g.ID, 0, 0)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(msgs, func(m GroupMessage) bool { return m.Seq == in.Seq })
	if i < 0 || msgs[i].Status != StatusFailed || msgs[i].Author == AuthorUser {
		return nil, invalid("nothing to retry")
	}
	miss := msgs[i]
	if _, ok := g.member(miss.Author); !ok {
		return nil, invalid("partner is no longer in this group")
	}
	ok := map[string]bool{"ok": true}
	if slices.ContainsFunc(msgs[i+1:], func(m GroupMessage) bool { return m.Author == miss.Author && m.ReplyTo == miss.ReplyTo }) {
		return ok, nil
	}
	plans := p.roundPlans(g.ID, miss.Round)
	p.mu.Lock()
	rt := p.runtimeLocked(g.ID)
	rt.concurrency = g.concurrency()
	for _, b := range bots {
		rt.models[b.ID] = b.Model
	}
	same := func(j *ReplyJob) bool { return j != nil && j.BotID == miss.Author && j.Trigger == miss.ReplyTo }
	if same(rt.running[miss.Author]) || slices.ContainsFunc(rt.queue, same) {
		p.mu.Unlock()
		return ok, nil
	}
	// 这一轮已经不在内存里（比如重启过）时按日志还原回来，回复进度里前面的回复和群主的判断不丢。
	round := rt.restoreRoundLocked(g, msgs, miss.Round, plans[miss.Round])
	// 用户亲手点的重试：这一轮之前被停过也重新放行接力。
	round.stopped = false
	job := rt.enqueueLocked(round, g, miss.Author, miss.ReplyTo, miss.By, jobPlace{dir: miss.Project})
	// 群主接的是拍档在自己工作树里干完的回复时，重试的就是合回任务，照样在项目目录本身里做。
	if t := slices.IndexFunc(msgs, func(m GroupMessage) bool { return m.Seq == miss.ReplyTo }); job != nil && t >= 0 {
		job.Merge = msgs[t].Worktree != "" && miss.Author == g.owner()
	}
	rt.trimRoundsLocked()
	p.mu.Unlock()
	p.pump(g.ID)
	return ok, nil
}
