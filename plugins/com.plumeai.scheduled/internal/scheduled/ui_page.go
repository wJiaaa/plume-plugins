// ui_page.go 基于 pkg/pluginsdk/uibuild 构造 com.plumeai.scheduled 声明式独立管理页（SlotPage），
// 提供卡片内就地编辑、每日双下拉时刻选择、间隔步进器、运行态指示与删除确认 SubDialog。
package scheduled

import (
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginsdk/uibuild"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	focusHighlightDuration = 2500 * time.Millisecond

	pageActionNew           = "page_new"
	pageActionDismissErr    = "page_dismiss_err"
	pageActionConfirmDelete = "page_confirm_del"
	pageActionCancelDelete  = "page_cancel_del"

	ctrlPrefixName     = "name_"
	ctrlPrefixPrompt   = "prompt_"
	ctrlPrefixKind     = "kind_"
	ctrlPrefixHour     = "hour_"
	ctrlPrefixMin      = "min_"
	ctrlPrefixInterval = "interval_"
	ctrlPrefixEnabled  = "enabled_"
	ctrlPrefixRun      = "run_"
	ctrlPrefixDelete   = "del_"
	ctrlPrefixOpen     = "open_"
)

var (
	hourDropdownOptions   = makeTimeDropdownOptions("h", 24)
	minuteDropdownOptions = makeTimeDropdownOptions("m", 60)
)

func makeTimeDropdownOptions(prefix string, count int) []uischema.Option {
	out := make([]uischema.Option, count)
	for i := 0; i < count; i++ {
		lbl := fmt.Sprintf("%02d", i)
		out[i] = uischema.Option{ID: prefix + lbl, Label: lbl}
	}
	return out
}

type pageTexts struct {
	title               string
	intro               string
	newBtn              string
	newTaskName         string
	samplePrompt        string
	empty               string
	emptyHint           string
	paused              string
	runNow              string
	deleteDetail        string
	deleteBtn           string
	cancelBtn           string
	promptLabel         string
	daily               string
	every               string
	dailyTime           string
	intervalMinutes     string
	minutes             string
	noWorkspace         string
	never               string
	openLast            string
	running             string
	waiting             string
	nameAriaLabel       string
	enabledAriaLabel    string
	errNameRequired     string
	errPromptRequired   string
	errDailyTime        string
	errInterval         string
	errSessionMissing   string
	dismissErrorLabel   string
	toastAlreadyRunning string
	toastRunFailed      string
	notifyFailedStatus  string
	english             bool
}

func pageTextsForLocale(locale string) pageTexts {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return pageTexts{
			title:               "Scheduled",
			intro:               "Start a conversation on a schedule and run a prompt in it.",
			newBtn:              "New",
			newTaskName:         "New task",
			samplePrompt:        "Look over the uncommitted changes and tell me what is wrong with them.",
			empty:               "Nothing scheduled yet.",
			emptyHint:           "Common uses: review the uncommitted changes each morning, or run the tests hourly and report what failed.",
			paused:              "Paused",
			runNow:              "Run it now",
			deleteDetail:        "It will not run again, and its prompt and timing go with it. The conversations it already produced stay.",
			deleteBtn:           "Delete",
			cancelBtn:           "Cancel",
			promptLabel:         "Prompt",
			daily:               "Daily",
			every:               "Every",
			dailyTime:           "Time of day",
			intervalMinutes:     "Interval in minutes",
			minutes:             "minutes",
			noWorkspace:         "(no workspace set)",
			never:               "Never",
			openLast:            "Open the last conversation",
			running:             "Working",
			waiting:             "Waiting on you",
			nameAriaLabel:       "Task name",
			enabledAriaLabel:    "Enable scheduled task",
			errNameRequired:     "Task name is required.",
			errPromptRequired:   "Task prompt is required.",
			errDailyTime:        "Time of day must be 24-hour HH:MM (00:00–23:59).",
			errInterval:         "Interval minutes must be an integer between 1 and 1440.",
			errSessionMissing:   "The run session no longer exists and cannot be opened.",
			dismissErrorLabel:   "Dismiss error",
			toastAlreadyRunning: "Previous run is still active; overlapping execution skipped.",
			toastRunFailed:      "Failed to start scheduled task: ",
			notifyFailedStatus:  "Failed",
			english:             true,
		}
	}
	return pageTexts{
		title:               "定时任务",
		intro:               "定时自动发起新会话执行提示词。",
		newBtn:              "新建",
		newTaskName:         "新任务",
		samplePrompt:        "检查一下未提交的改动，指出其中的问题。",
		empty:               "还没有安排任务。",
		emptyHint:           "常见用途：每天早上审一遍未提交改动、每小时跑一次测试并报告失败。",
		paused:              "已停用",
		runNow:              "立即运行一次",
		deleteDetail:        "这条定时任务不会再运行，它的提示和时间设置一起删掉。已经跑出来的会话留着。",
		deleteBtn:           "删除",
		cancelBtn:           "取消",
		promptLabel:         "提示",
		daily:               "每天",
		every:               "每隔",
		dailyTime:           "每天运行时间",
		intervalMinutes:     "间隔分钟数",
		minutes:             "分钟",
		noWorkspace:         "（未设置工作区）",
		never:               "从未",
		openLast:            "打开上次会话",
		running:             "正在执行",
		waiting:             "等待你处理",
		nameAriaLabel:       "任务名称",
		enabledAriaLabel:    "启用定时任务",
		errNameRequired:     "请填写任务名称。",
		errPromptRequired:   "请填写任务提示词。",
		errDailyTime:        "每日运行时间必须为 24 小时制 HH:MM（00:00–23:59）。",
		errInterval:         "间隔分钟数必须为 1 至 1440 的整数。",
		errSessionMissing:   "该执行会话已不存在或已被删除，无法跳转。",
		dismissErrorLabel:   "关闭错误提示",
		toastAlreadyRunning: "上次触发的会话仍在运行，已跳过重叠执行。",
		toastRunFailed:      "定时任务启动失败：",
		notifyFailedStatus:  "失败",
		english:             false,
	}
}

func (cp pageTexts) deleteOne(name string) string {
	if cp.english {
		return fmt.Sprintf("Delete the scheduled task “%s”", name)
	}
	return fmt.Sprintf("删除定时任务「%s」", name)
}

func (cp pageTexts) deleteConfirm(name string) string {
	if cp.english {
		return fmt.Sprintf("Delete “%s”?", name)
	}
	return fmt.Sprintf("删除「%s」？", name)
}

func (cp pageTexts) hoursAria() string {
	if cp.english {
		return fmt.Sprintf("%s: hours", cp.dailyTime)
	}
	return fmt.Sprintf("%s：小时", cp.dailyTime)
}

func (cp pageTexts) minutesAria() string {
	if cp.english {
		return fmt.Sprintf("%s: minutes", cp.dailyTime)
	}
	return fmt.Sprintf("%s：分钟", cp.dailyTime)
}

func (cp pageTexts) lastRunText(when string) string {
	if cp.english {
		return fmt.Sprintf("Last run: %s", when)
	}
	return fmt.Sprintf("上次运行：%s", when)
}

func (cp pageTexts) nextRunText(when string) string {
	if cp.english {
		return fmt.Sprintf("Next run: %s", when)
	}
	return fmt.Sprintf("下次运行：%s", when)
}

func (cp pageTexts) failedBecause(reason string) string {
	if cp.english {
		return fmt.Sprintf("Failed: %s", reason)
	}
	return fmt.Sprintf("失败：%s", reason)
}

type pageRenderSnapshot struct {
	locale          string
	tasks           []Task
	sessionStatus   map[string]sessionInfoSnapshot
	focusTaskID     string
	pageError       string
	pendingDeleteID string
	deleteDialogSeq uint64
	cardErrors      map[string]string
	cardNameDrafts  map[string]string
	cardPromptDraft map[string]string
}

func taskIDToken(taskID string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(taskID))
	return fmt.Sprintf("t%016x", h.Sum64())
}

func taskCardKey(taskID string) string {
	if strings.TrimSpace(taskID) == "" {
		return ""
	}
	return "card_" + taskIDToken(taskID)
}

func formatLocaleTime(ts time.Time, cp pageTexts) string {
	if ts.IsZero() {
		return ""
	}
	if cp.english {
		return ts.Format("1/2/2006, 3:04:05 PM")
	}
	return ts.Format("2006/1/2 15:04:05")
}

func formatTimestampLocale(ms int64, loc *time.Location, cp pageTexts) string {
	if ms <= 0 {
		return cp.never
	}
	if loc == nil {
		loc = time.Local
	}
	return formatLocaleTime(time.UnixMilli(ms).In(loc), cp)
}

func describeNextRun(task Task, loc *time.Location, cp pageTexts) (string, bool) {
	if !task.Enabled {
		return cp.paused, true
	}
	if task.NextRunAt <= 0 {
		return "", false
	}
	if loc == nil {
		loc = time.Local
	}
	return formatLocaleTime(time.UnixMilli(task.NextRunAt).In(loc), cp), true
}

type taskRunState uint8

const (
	taskStateIdle taskRunState = iota
	taskStateRunning
	taskStateWaiting
)

func resolveTaskRunState(task Task, sessMap map[string]sessionInfoSnapshot) taskRunState {
	if sid := strings.TrimSpace(task.LastSessionID); sid != "" && sessMap != nil {
		if info, ok := sessMap[sid]; ok && info.Exists {
			if info.WaitingApproval {
				return taskStateWaiting
			}
			if info.Running {
				return taskStateRunning
			}
		}
	}
	if task.LastStatus == taskStatusRunning {
		return taskStateRunning
	}
	return taskStateIdle
}

func buildPageDocument(snap pageRenderSnapshot) uischema.Document {
	cp := pageTextsForLocale(snap.locale)
	nodes := make([]uischema.Node, 0, len(snap.tasks)+3)

	titleStack := uibuild.Stack(4,
		uibuild.Heading(cp.title, 1),
		uibuild.MutedText(cp.intro),
	)
	newBtn := uibuild.IconButton(pageActionNew, "plus", cp.newBtn, uischema.StyleSecondary)
	headerRow := uischema.Node{
		Kind:     uischema.NodeRow,
		Key:      "page_header",
		Gap:      12,
		Align:    "between",
		Children: []uischema.Node{titleStack, newBtn},
	}
	nodes = append(nodes, headerRow)

	if errMsg := strings.TrimSpace(snap.pageError); errMsg != "" {
		dismissBtn := uibuild.IconButton(pageActionDismissErr, "x", cp.dismissErrorLabel, uischema.StyleGhost)
		nodes = append(nodes, uischema.Node{
			Kind:     uischema.NodeCallout,
			Key:      "page_error",
			Tone:     uischema.ToneDanger,
			Text:     truncateRunes(errMsg, uischema.MaxTextRunes),
			Children: []uischema.Node{dismissBtn},
		})
	}

	if len(snap.tasks) == 0 {
		nodes = append(nodes, uischema.Node{
			Kind:  uischema.NodeStack,
			Key:   "page_empty",
			Gap:   4,
			Align: "center",
			Children: []uischema.Node{
				uibuild.MutedText(cp.empty),
				uibuild.MutedText(cp.emptyHint),
			},
		})
	} else {
		for _, task := range snap.tasks {
			nodes = append(nodes, buildTaskCardNode(task, snap, cp))
		}
	}

	doc := uibuild.PageDoc(RailPageID, "", nodes...)
	if fid := strings.TrimSpace(snap.focusTaskID); fid != "" {
		for _, task := range snap.tasks {
			if task.ID == fid {
				doc.FocusKey = taskCardKey(fid)
				break
			}
		}
	}

	if delID := strings.TrimSpace(snap.pendingDeleteID); delID != "" {
		if target, ok := findTaskInSlice(snap.tasks, delID); ok {
			delName := sanitizeSingleLine(target.Name, 64)
			if delName == "" {
				delName = sanitizeSingleLine(target.ID, 64)
			}
			doc.SubDialog = &uischema.SubDialogSpec{
				ID:              fmt.Sprintf("del_%d_%s", snap.deleteDialogSeq, taskIDToken(delID)),
				Title:           cp.deleteConfirm(delName),
				ConfirmLabel:    cp.deleteBtn,
				CancelLabel:     cp.cancelBtn,
				Danger:          true,
				SubmitActionID:  pageActionConfirmDelete,
				DismissActionID: pageActionCancelDelete,
				Nodes: []uischema.Node{
					uibuild.MutedText(cp.deleteDetail),
				},
			}
		}
	}
	return doc
}

func buildTaskCardNode(task Task, snap pageRenderSnapshot, cp pageTexts) uischema.Node {
	tok := taskIDToken(task.ID)
	runState := resolveTaskRunState(task, snap.sessionStatus)

	nameVal := task.Name
	if draft, ok := snap.cardNameDrafts[task.ID]; ok {
		nameVal = draft
	}
	promptVal := task.Prompt
	if draft, ok := snap.cardPromptDraft[task.ID]; ok {
		promptVal = draft
	}
	displayName := sanitizeSingleLine(task.Name, 64)
	if displayName == "" {
		displayName = sanitizeSingleLine(task.ID, 64)
	}

	nameInput := uibuild.InlineInput(ctrlPrefixName+tok, cp.nameAriaLabel, truncateRunes(nameVal, uischema.MaxTextRunes), cp.newTaskName)
	nameInput.Icon = "clock"
	nameInput.SubmitOnChange = true

	hdrChildren := []uischema.Node{nameInput}
	switch runState {
	case taskStateRunning:
		hdrChildren = append(hdrChildren, uibuild.Badge(cp.running, uischema.ToneInfo))
	case taskStateWaiting:
		hdrChildren = append(hdrChildren, uibuild.Badge(cp.waiting, uischema.ToneWarning))
	}

	runBtn := uibuild.IconButton(ctrlPrefixRun+tok, "play-outline", cp.runNow, uischema.StyleGhost)
	runBtn.Disabled = runState != taskStateIdle

	enSw := uibuild.Switch(ctrlPrefixEnabled+tok, cp.enabledAriaLabel, task.Enabled)
	enSw.SubmitOnChange = true

	delBtn := uibuild.IconButton(ctrlPrefixDelete+tok, "trash-2", cp.deleteOne(displayName), uischema.StyleDanger)

	hdrChildren = append(hdrChildren, runBtn, enSw, delBtn)
	cardHdr := uischema.Node{
		Kind:     uischema.NodeRow,
		Key:      "hdr_" + tok,
		Gap:      10,
		Align:    "center",
		Children: hdrChildren,
	}

	promptInput := uibuild.MultilineInput(ctrlPrefixPrompt+tok, cp.promptLabel, truncateRunes(promptVal, uischema.MaxTextRunes), cp.samplePrompt)
	promptInput.SubmitOnChange = true

	kindVal := taskKindDaily
	if task.Kind == taskKindInterval {
		kindVal = taskKindInterval
	}
	kindSeg := uibuild.Segmented(ctrlPrefixKind+tok, "", kindVal,
		uischema.Option{ID: taskKindDaily, Label: cp.daily},
		uischema.Option{ID: taskKindInterval, Label: cp.every},
	)
	kindSeg.SubmitOnChange = true

	leftSched := []uischema.Node{kindSeg}
	if kindVal == taskKindInterval {
		mins := clampIntervalMinutes(task.IntervalMinutes)
		numNode := uibuild.Number(ctrlPrefixInterval+tok, cp.intervalMinutes, float64(mins), uischema.NumberSpec{
			Min:   1,
			Max:   maxIntervalMinutes,
			Step:  1,
			Unit:  cp.minutes,
			Width: 76,
		})
		numNode.SubmitOnChange = true
		leftSched = append(leftSched, numNode)
	} else {
		hh, mm := splitDailyTime(task.DailyTime)
		hourDrop := uibuild.Dropdown(ctrlPrefixHour+tok, cp.hoursAria(), "h"+hh, hourDropdownOptions...)
		hourDrop.Mono = true
		hourDrop.SubmitOnChange = true

		minDrop := uibuild.Dropdown(ctrlPrefixMin+tok, cp.minutesAria(), "m"+mm, minuteDropdownOptions...)
		minDrop.Mono = true
		minDrop.SubmitOnChange = true

		leftSched = append(leftSched, uischema.Node{
			Kind:  uischema.NodeRow,
			Key:   "time_" + tok,
			Gap:   4,
			Align: "center",
			Children: []uischema.Node{
				hourDrop,
				uibuild.Caption(":"),
				minDrop,
			},
		})
	}

	cwdText := strings.TrimSpace(task.CWD)
	if cwdText == "" {
		cwdText = cp.noWorkspace
	}
	schedRow := uischema.Node{
		Kind:  uischema.NodeRow,
		Key:   "sched_" + tok,
		Gap:   12,
		Align: "between",
		Wrap:  true,
		Children: []uischema.Node{
			{
				Kind:     uischema.NodeRow,
				Key:      "sched_left_" + tok,
				Gap:      12,
				Align:    "center",
				Wrap:     true,
				Children: leftSched,
			},
			{
				Kind:         uischema.NodeText,
				Text:         truncateRunes(cwdText, uischema.MaxTextRunes),
				Presentation: "caption",
				Mono:         true,
				Muted:        true,
			},
		},
	}

	runChildren := []uischema.Node{
		uibuild.Caption(cp.lastRunText(formatTimestampLocale(task.LastRunAt, time.Local, cp))),
	}
	if nextStr, hasNext := describeNextRun(task, time.Local, cp); hasNext {
		runChildren = append(runChildren, uibuild.Caption(cp.nextRunText(nextStr)))
	}
	sid := strings.TrimSpace(task.LastSessionID)
	hasLastSess := sid != ""
	if hasLastSess && snap.sessionStatus != nil {
		if info, exists := snap.sessionStatus[sid]; exists && !info.Exists {
			hasLastSess = false
		}
	}
	if hasLastSess {
		openBtn := uibuild.IconButton(ctrlPrefixOpen+tok, "external-link", cp.openLast, uischema.StyleGhost)
		openBtn.RequiresGesture = true
		runChildren = append(runChildren, openBtn)
	}
	if errStr := strings.TrimSpace(task.LastError); errStr != "" {
		runChildren = append(runChildren, uibuild.Caption(truncateRunes(cp.failedBecause(errStr), uischema.MaxTextRunes), uischema.ToneDanger))
	}
	runsRow := uischema.Node{
		Kind:     uischema.NodeRow,
		Key:      "runs_" + tok,
		Gap:      12,
		Align:    "center",
		Wrap:     true,
		Children: runChildren,
	}

	cardChildren := []uischema.Node{
		cardHdr,
		uibuild.Divider(),
		promptInput,
		schedRow,
	}
	if cardErr := strings.TrimSpace(snap.cardErrors[task.ID]); cardErr != "" {
		cardChildren = append(cardChildren, uibuild.Caption(truncateRunes(cardErr, uischema.MaxTextRunes), uischema.ToneDanger))
	}
	cardChildren = append(cardChildren, runsRow)

	return uibuild.SectionCard(taskCardKey(task.ID), cardChildren...)
}

func findTaskInSlice(tasks []Task, id string) (Task, bool) {
	for _, item := range tasks {
		if item.ID == id {
			return item, true
		}
	}
	return Task{}, false
}
