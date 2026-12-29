// prompt.go 生成发给成员会话的这一轮输入：固定开场说明、团队上下文、它上次发言后的群聊记录（逐条署名）、
// 要它回复的那条消息，以及结尾附交接记录的要求，并处理 model.context 拦截贡献。
package bots

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	maxContextMessages = 30
	maxContextRunes    = 12000
	maxQuotedRunes     = 2000
)

// turnInput 是生成一轮输入所需的全部数据。
type turnInput struct {
	locale  string
	group   Group
	self    Bot
	bots    []Bot
	history []GroupMessage // self 上次发言之后、trigger 之前的群消息
	trigger GroupMessage
	after   []GroupMessage // trigger 之后、开跑这一刻之前其他成员刚接着发的回复
	team    teamView       // 团队上下文，见 team.go
	place   jobPlace       // 这次在哪干活，以及要它先问的候选项目
	// worktree 非空时这次在自己的工作树里干活，是那棵工作树的分支；merge 表示这是群主的合回任务。
	worktree string
	merge    bool
}

func (in turnInput) english() bool {
	return pluginapi.NormalizeLocale(in.locale) == pluginapi.LocaleEn
}

func (in turnInput) authorName(author string) string {
	switch author {
	case AuthorUser:
		return pick(in.english(), authorUserEN, authorUserZH)
	case AuthorSystem:
		return pick(in.english(), authorSystemEN, authorSystemZH)
	}
	if i := indexOfBot(in.bots, author); i >= 0 {
		return in.bots[i].Name
	}
	return pick(in.english(), authorFormerEN, authorFormerZH)
}

// textOf 是消息给成员看的正文：系统提示按种类写成一句话。
func (in turnInput) textOf(m GroupMessage) string {
	if m.Author != AuthorSystem {
		return m.Text
	}
	pr, _ := in.group.project(m.Project)
	if m.Notice == NoticeProjectAdded {
		return fmt.Sprintf(pick(in.english(), noticeAddedFmtEN, noticeAddedFmtZH), pr.Name, pr.Dir)
	}
	return m.Text
}

func (in turnInput) signed(m GroupMessage, limit int) string {
	line := fmt.Sprintf("【%s】%s", in.authorName(m.Author), clipRunes(in.textOf(m), limit))
	if len(m.Attachments) == 0 {
		return line
	}
	if in.english() {
		return line + attachPrefixEN + strings.Join(m.Attachments, sepListEN)
	}
	return line + attachPrefixZH + strings.Join(m.Attachments, sepListZH)
}

// render 拼出完整输入；历史过长时只保留最近的部分，并注明省略了多少条。
func (in turnInput) render() string {
	en := in.english()
	names := make([]string, 0, len(in.group.Members))
	for _, m := range in.group.Members {
		if m.BotID != in.self.ID {
			names = append(names, in.authorName(m.BotID))
		}
	}
	var sb strings.Builder
	if en {
		fmt.Fprintf(&sb, groupIntroFmtEN, in.group.Name, in.self.Name, strings.Join(names, sepListEN))
	} else {
		fmt.Fprintf(&sb, groupIntroFmtZH, in.group.Name, in.self.Name, strings.Join(names, sepListZH))
	}
	in.writeTeam(&sb)
	lines, omitted := in.formatLines(in.history)
	if len(lines) > 0 {
		if en {
			sb.WriteString(historyHeaderEN)
			if omitted > 0 {
				fmt.Fprintf(&sb, omittedFmtEN, omitted)
			}
		} else {
			sb.WriteString(historyHeaderZH)
			if omitted > 0 {
				fmt.Fprintf(&sb, omittedFmtZH, omitted)
			}
		}
		sb.WriteString(strings.Join(lines, "\n"))
		sb.WriteString("\n")
	}
	sb.WriteString(pick(en, replyPromptEN, replyPromptZH))
	sb.WriteString(in.signed(in.trigger, maxMessageRunes))
	if afterLines, afterOmitted := in.formatLines(in.after); len(afterLines) > 0 {
		if en {
			sb.WriteString(afterHeaderEN)
			if afterOmitted > 0 {
				fmt.Fprintf(&sb, omittedFmtEN, afterOmitted)
			}
		} else {
			sb.WriteString(afterHeaderZH)
			if afterOmitted > 0 {
				fmt.Fprintf(&sb, omittedFmtZH, afterOmitted)
			}
		}
		sb.WriteString(strings.Join(afterLines, "\n"))
	}
	sb.WriteString(in.mergeAsk())
	sb.WriteString(pick(en, replyClosingEN, replyClosingZH))
	sb.WriteString(handoffAsk(en))
	return sb.String()
}

// collectTurnInput 按 seen 与 trigger 分出历史、触发消息与触发后其他成员刚发出的回复，
// 并返回这次输入覆盖到的最后一条消息序号，供送达后推进已读进度。
func collectTurnInput(in *turnInput, msgs []GroupMessage, seen, trigger int64) (lastSeq int64, found bool) {
	lastSeq = trigger
	for _, m := range msgs {
		switch {
		case m.Seq == trigger:
			in.trigger, found = m, true
		case m.Seq < trigger && (seen == 0 || m.Author != in.self.ID) && m.Status != StatusFailed && !m.userOnly():
			in.history = append(in.history, m)
		case m.Seq > trigger:
			// 遇到下一轮用户消息或系统提示就停，避免把后续轮次混进本轮或越界推进已读进度。
			if m.Author == AuthorUser || m.Author == AuthorSystem {
				return lastSeq, found
			}
			if m.Author != in.self.ID && m.Status != StatusFailed && !m.userOnly() {
				in.after = append(in.after, m)
				lastSeq = max(lastSeq, m.Seq)
			}
		}
	}
	return lastSeq, found
}

// formatLines 从新到旧挑选消息，条数与总字数均沿用历史上限。
func (in turnInput) formatLines(msgs []GroupMessage) ([]string, int) {
	var picked []string
	total := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		line := in.signed(msgs[i], maxQuotedRunes)
		size := len([]rune(line))
		if len(picked) >= maxContextMessages || total+size > maxContextRunes {
			return reversed(picked), i + 1
		}
		picked = append(picked, line)
		total += size
	}
	return reversed(picked), 0
}

func reversed(lines []string) []string {
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return lines
}

// handleModelContextIntercept 将拍档的角色职责、自定义指令、私人长期记忆与技能指引经 v2.15 ContextContribution 注入，
// 替代原写入拍档目录 PLUME.md 的做法，彻底消除拍档角色职责对项目指令通道的污染。
func (p *botsPlugin) handleModelContextIntercept(
	ctx context.Context,
	req pluginapi.HookInterceptRequest,
	host *pluginsdk.Host,
) (pluginapi.HookInterceptResponse, error) {
	targetHost := p.bindHost(host)
	if targetHost == nil {
		return pluginapi.HookInterceptResponse{}, nil
	}
	var view pluginapi.ModelContextView
	if raw := bytes.TrimSpace(req.Payload); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		if decoded, err := pluginapi.DecodeModelContextView(raw); err == nil {
			view = decoded
		}
	}
	sid := strings.TrimSpace(req.SessionID)
	if sid == "" {
		sid = strings.TrimSpace(view.SessionID)
	}
	if sid == "" {
		return pluginapi.HookInterceptResponse{}, nil
	}

	p.opMu.Lock()
	b, inProject, ok, err := p.botContextForSessionLocked(ctx, targetHost, sid)
	var memory []string
	var skillsText string
	if err == nil && ok {
		memory, err = p.loadMemory(ctx, targetHost, b.ID)
		if err == nil {
			skillsText = renderSkillsContribution(p.workRoot(targetHost), b.ID, inProject, targetHost.Locale())
		}
	}
	p.opMu.Unlock()
	if err != nil || !ok {
		return pluginapi.HookInterceptResponse{}, nil
	}

	locale := targetHost.Locale()
	en := pluginapi.NormalizeLocale(locale) == pluginapi.LocaleEn
	upsert := make([]pluginapi.ContextContribution, 0, 4)
	upsert = append(upsert, splitContributionChunksUTF8(
		ContextKeyRoleDuty,
		renderRoleDuty(b, locale),
		pluginapi.MaxContextContributionBytes,
		maxRoleDutyChunks,
		en,
	)...)
	upsert = append(upsert, splitContributionChunksUTF8(
		ContextKeyMemory,
		renderMemoryContribution(b, memory, locale),
		pluginapi.MaxContextContributionBytes,
		maxMemoryChunks,
		en,
	)...)
	upsert = append(upsert, splitContributionChunksUTF8(
		ContextKeySkills,
		skillsText,
		pluginapi.MaxContextContributionBytes,
		maxSkillsChunks,
		en,
	)...)

	activeKeys := make(map[string]struct{}, len(upsert))
	for _, c := range upsert {
		activeKeys[c.Key] = struct{}{}
	}
	var removeKeys []string
	for _, sec := range view.OwnSections {
		if _, alive := activeKeys[sec.Key]; alive {
			continue
		}
		if isManagedBotContextKey(sec.Key) {
			removeKeys = append(removeKeys, sec.Key)
		}
	}

	patch := pluginapi.ModelContextPatch{
		Upsert: upsert,
		Remove: removeKeys,
	}
	rawPatch, err := json.Marshal(patch)
	if err != nil {
		return pluginapi.HookInterceptResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, "marshal bots model.context patch failed")
	}
	return pluginapi.HookInterceptResponse{Patch: rawPatch}, nil
}

func isManagedBotContextKey(key string) bool {
	for _, base := range []string{ContextKeyRoleDuty, ContextKeyMemory, ContextKeySkills} {
		if key == base || strings.HasPrefix(key, base+".") {
			return true
		}
	}
	return false
}

// botContextForSessionLocked 根据会话 ID 定位所属拍档及该会话是否处于群工作项目目录；调用方须持有 opMu。
func (p *botsPlugin) botContextForSessionLocked(ctx context.Context, host *pluginsdk.Host, sessionID string) (Bot, bool, bool, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return Bot{}, false, false, nil
	}
	bots, err := p.loadRecords(ctx, host)
	if err != nil {
		return Bot{}, false, false, err
	}
	for _, b := range bots {
		if b.SessionID == sid {
			return b, false, true, nil
		}
	}
	groups, err := p.loadGroups(ctx, host)
	if err != nil {
		return Bot{}, false, false, err
	}
	for _, g := range groups {
		m, ok := g.memberBySession(sid)
		if !ok {
			continue
		}
		i := indexOfBot(bots, m.BotID)
		if i < 0 {
			continue
		}
		inProject := m.SessionID != sid
		return bots[i], inProject, true, nil
	}
	return Bot{}, false, false, nil
}
