// ui_rpc.go 为 com.plumeai.scheduled 的原生 TSX 独立管理页（ui/ScheduledPage.tsx）提供快照视图模型、
// 7 个强语义 scheduled.* UI RPC 处理器以及 2.5s 焦点高亮淡出调度。
package scheduled

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	focusHighlightDuration = 2500 * time.Millisecond

	uiEventScheduledUpdated = "scheduled.updated"
)

// ScheduledSnapshot 是同步给原生 TSX 独立管理页（ui/ScheduledPage.tsx）的完整状态快照。
type ScheduledSnapshot struct {
	Locale      string              `json:"locale"`
	FocusTaskID string              `json:"focusTaskId,omitempty"`
	PageError   string              `json:"pageError,omitempty"`
	Tasks       []ScheduledTaskView `json:"tasks"`
}

// ScheduledTaskView 是单条定时任务面向 TSX 视图的只读与编辑状态模型。
type ScheduledTaskView struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Prompt          string `json:"prompt"`
	CWD             string `json:"cwd,omitempty"`
	Enabled         bool   `json:"enabled"`
	Kind            string `json:"kind"`
	DailyTime       string `json:"dailyTime,omitempty"`
	IntervalMinutes int    `json:"intervalMinutes,omitempty"`
	LastRunAt       int64  `json:"lastRunAt,omitempty"`
	LastRunText     string `json:"lastRunText"`
	NextRunAt       int64  `json:"nextRunAt,omitempty"`
	NextRunText     string `json:"nextRunText,omitempty"`
	LastSessionID   string `json:"lastSessionId,omitempty"`
	HasLastSession  bool   `json:"hasLastSession"`
	RunState        string `json:"runState"`
	LastStatus      string `json:"lastStatus,omitempty"`
	LastError       string `json:"lastError,omitempty"`
	UnseenFailure   bool   `json:"unseenFailure,omitempty"`
}

type pageTexts struct {
	newTaskName         string
	samplePrompt        string
	paused              string
	never               string
	errNameRequired     string
	errPromptRequired   string
	errDailyTime        string
	errInterval         string
	errSessionMissing   string
	toastAlreadyRunning string
	toastRunFailed      string
	notifyFailedStatus  string
	english             bool
}

func pageTextsForLocale(locale string) pageTexts {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		return pageTexts{
			newTaskName:         "New task",
			samplePrompt:        "Look over the uncommitted changes and tell me what is wrong with them.",
			paused:              "Paused",
			never:               "Never",
			errNameRequired:     "Task name is required.",
			errPromptRequired:   "Task prompt is required.",
			errDailyTime:        "Time of day must be 24-hour HH:MM (00:00–23:59).",
			errInterval:         "Interval minutes must be an integer between 1 and 1440.",
			errSessionMissing:   "The run session no longer exists and cannot be opened.",
			toastAlreadyRunning: "Previous run is still active; overlapping execution skipped.",
			toastRunFailed:      "Failed to start scheduled task: ",
			notifyFailedStatus:  "Failed",
			english:             true,
		}
	}
	return pageTexts{
		newTaskName:         "新任务",
		samplePrompt:        "检查一下未提交的改动，指出其中的问题。",
		paused:              "已停用",
		never:               "从未",
		errNameRequired:     "请填写任务名称。",
		errPromptRequired:   "请填写任务提示词。",
		errDailyTime:        "每日运行时间必须为 24 小时制 HH:MM（00:00–23:59）。",
		errInterval:         "间隔分钟数必须为 1 至 1440 的整数。",
		errSessionMissing:   "该执行会话已不存在或已被删除，无法跳转。",
		toastAlreadyRunning: "上次触发的会话仍在运行，已跳过重叠执行。",
		toastRunFailed:      "定时任务启动失败：",
		notifyFailedStatus:  "失败",
		english:             false,
	}
}

func parseMountShown(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var payload struct {
		Shown bool `json:"shown"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return false
	}
	return payload.Shown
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

func describeNextRun(task Task, loc *time.Location, cp pageTexts) string {
	if !task.Enabled {
		return cp.paused
	}
	if task.NextRunAt <= 0 {
		return ""
	}
	if loc == nil {
		loc = time.Local
	}
	return formatLocaleTime(time.UnixMilli(task.NextRunAt).In(loc), cp)
}

func resolveTaskRunStateString(task Task, sessMap map[string]sessionInfoSnapshot) string {
	if sid := strings.TrimSpace(task.LastSessionID); sid != "" && sessMap != nil {
		if info, ok := sessMap[sid]; ok && info.Exists {
			if info.WaitingApproval {
				return "waiting"
			}
			if info.Running {
				return "running"
			}
		}
	}
	if task.LastStatus == taskStatusRunning {
		return "running"
	}
	return "idle"
}

func buildScheduledSnapshot(
	locale string,
	tasks []Task,
	statuses map[string]sessionInfoSnapshot,
	focusTaskID string,
	pageError string,
) ScheduledSnapshot {
	cp := pageTextsForLocale(locale)
	views := make([]ScheduledTaskView, 0, len(tasks))
	for _, task := range tasks {
		sid := strings.TrimSpace(task.LastSessionID)
		hasLastSess := sid != ""
		if hasLastSess && statuses != nil {
			if info, exists := statuses[sid]; exists && !info.Exists {
				hasLastSess = false
			}
		}
		kind := taskKindDaily
		if task.Kind == taskKindInterval {
			kind = taskKindInterval
		}
		dailyTime := task.DailyTime
		if kind == taskKindDaily {
			if _, _, norm, ok := parseDailyTime(dailyTime); ok {
				dailyTime = norm
			} else {
				dailyTime = defaultDailyTime
			}
		}
		intervalMins := task.IntervalMinutes
		if kind == taskKindInterval {
			intervalMins = clampIntervalMinutes(intervalMins)
		}
		views = append(views, ScheduledTaskView{
			ID:              task.ID,
			Name:            task.Name,
			Prompt:          task.Prompt,
			CWD:             strings.TrimSpace(task.CWD),
			Enabled:         task.Enabled,
			Kind:            kind,
			DailyTime:       dailyTime,
			IntervalMinutes: intervalMins,
			LastRunAt:       task.LastRunAt,
			LastRunText:     formatTimestampLocale(task.LastRunAt, time.Local, cp),
			NextRunAt:       task.NextRunAt,
			NextRunText:     describeNextRun(task, time.Local, cp),
			LastSessionID:   sid,
			HasLastSession:  hasLastSess,
			RunState:        resolveTaskRunStateString(task, statuses),
			LastStatus:      task.LastStatus,
			LastError:       strings.TrimSpace(task.LastError),
			UnseenFailure:   task.UnseenFailure,
		})
	}
	return ScheduledSnapshot{
		Locale:      locale,
		FocusTaskID: strings.TrimSpace(focusTaskID),
		PageError:   strings.TrimSpace(pageError),
		Tasks:       views,
	}
}

func (s *Service) currentSnapshot(host *pluginsdk.Host) ScheduledSnapshot {
	locale := s.currentLocale(host)
	s.mu.Lock()
	tasks := append([]Task(nil), s.tasks...)
	statuses := make(map[string]sessionInfoSnapshot, len(s.sessionStatuses))
	for k, v := range s.sessionStatuses {
		statuses[k] = v
	}
	focusID := s.focusTaskID
	pageErr := s.pageError
	s.mu.Unlock()
	return buildScheduledSnapshot(locale, tasks, statuses, focusID, pageErr)
}

func (s *Service) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if host == nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	switch strings.TrimSpace(req.Method) {
	case "scheduled.state":
		return s.rpcState(ctx, host)
	case "scheduled.create":
		return s.rpcCreate(ctx, host)
	case "scheduled.update":
		return s.rpcUpdate(ctx, req.Args, host)
	case "scheduled.runNow":
		return s.rpcRunNow(ctx, req.Args, host)
	case "scheduled.delete":
		return s.rpcDelete(ctx, req.Args, host)
	case "scheduled.openSession":
		return s.rpcOpenSession(ctx, req.Args, host)
	case "scheduled.dismissError":
		return s.rpcDismissError(ctx, host)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, fmt.Sprintf("unknown ui.rpc method %q", req.Method))
	}
}

func encodeRPCResult(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}

func (s *Service) rpcState(ctx context.Context, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.reconcileAndSync(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	_ = s.markAllSeen(ctx, host)
	return encodeRPCResult(s.currentSnapshot(host))
}

func (s *Service) rpcCreate(ctx context.Context, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.ensureLoaded(ctx, host); err != nil {
		_ = s.setPageErrorAndSync(ctx, host, err.Error())
		return pluginapi.UIRPCResponse{}, err
	}
	cp := pageTextsForLocale(s.currentLocale(host))
	active, _ := host.Sessions().Active(ctx)
	now := s.nowFn()
	nowMs := now.UnixMilli()
	newTask := Task{
		ID:        s.nextTaskID(now),
		Name:      cp.newTaskName,
		Prompt:    cp.samplePrompt,
		ProjectID: strings.TrimSpace(active.ProjectID),
		CWD:       strings.TrimSpace(active.CWD),
		Model:     strings.TrimSpace(active.Model),
		HarnessID: strings.TrimSpace(active.HarnessID),
		Enabled:   true,
		Kind:      taskKindDaily,
		DailyTime: defaultDailyTime,
		CreatedAt: nowMs,
		UpdatedAt: nowMs,
	}
	nextMs, err := syncTaskAlarm(ctx, host, newTask)
	if err != nil {
		_ = s.setPageErrorAndSync(ctx, host, err.Error())
		return pluginapi.UIRPCResponse{}, err
	}
	newTask.NextRunAt = nextMs

	s.mu.Lock()
	s.tasks = append([]Task{newTask}, s.tasks...)
	s.pageError = ""
	s.focusTaskID = newTask.ID
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()

	if err := saveTasksToStore(ctx, host, tasksCopy); err != nil {
		_ = s.setPageErrorAndSync(ctx, host, err.Error())
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.publishAllUI(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	s.scheduleFocusClear(host, newTask.ID)
	return encodeRPCResult(map[string]any{
		"createdId": newTask.ID,
		"snapshot":  s.currentSnapshot(host),
	})
}

type updateTaskArgs struct {
	ID              string  `json:"id"`
	Name            *string `json:"name,omitempty"`
	Prompt          *string `json:"prompt,omitempty"`
	Kind            *string `json:"kind,omitempty"`
	DailyTime       *string `json:"dailyTime,omitempty"`
	IntervalMinutes *int    `json:"intervalMinutes,omitempty"`
	Enabled         *bool   `json:"enabled,omitempty"`
}

func (s *Service) rpcUpdate(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.ensureLoaded(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	var args updateTaskArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid update args")
	}
	taskID := strings.TrimSpace(args.ID)
	s.mu.Lock()
	cur, ok := findTaskInSlice(s.tasks, taskID)
	s.mu.Unlock()
	if !ok {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "scheduled task not found")
	}

	cp := pageTextsForLocale(s.currentLocale(host))
	next := cur
	if args.Name != nil {
		trimmed := strings.TrimSpace(*args.Name)
		if trimmed == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, cp.errNameRequired)
		}
		next.Name = trimmed
	}
	if args.Prompt != nil {
		trimmed := strings.TrimSpace(*args.Prompt)
		if trimmed == "" {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, cp.errPromptRequired)
		}
		next.Prompt = trimmed
	}
	if args.Kind != nil {
		kind := strings.ToLower(strings.TrimSpace(*args.Kind))
		switch kind {
		case taskKindDaily:
			next.Kind = taskKindDaily
			if _, _, norm, valid := parseDailyTime(next.DailyTime); valid {
				next.DailyTime = norm
			} else {
				next.DailyTime = defaultDailyTime
			}
			next.IntervalMinutes = 0
		case taskKindInterval:
			next.Kind = taskKindInterval
			next.IntervalMinutes = clampIntervalMinutes(next.IntervalMinutes)
			next.DailyTime = ""
		default:
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "unsupported task kind")
		}
	}
	if args.DailyTime != nil {
		_, _, norm, valid := parseDailyTime(*args.DailyTime)
		if !valid {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, cp.errDailyTime)
		}
		next.Kind = taskKindDaily
		next.DailyTime = norm
		next.IntervalMinutes = 0
	}
	if args.IntervalMinutes != nil {
		mins := *args.IntervalMinutes
		if mins < 1 || mins > maxIntervalMinutes {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, cp.errInterval)
		}
		next.Kind = taskKindInterval
		next.IntervalMinutes = mins
		next.DailyTime = ""
	}
	if args.Enabled != nil {
		next.Enabled = *args.Enabled
	}

	if err := validateTask(&next); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
	}
	next.UpdatedAt = s.nowFn().UnixMilli()
	nextMs, err := syncTaskAlarm(ctx, host, next)
	if err != nil {
		_ = s.setPageErrorAndSync(ctx, host, err.Error())
		return pluginapi.UIRPCResponse{}, err
	}
	next.NextRunAt = nextMs

	s.mu.Lock()
	for i := range s.tasks {
		if s.tasks[i].ID == next.ID {
			s.tasks[i] = next
			break
		}
	}
	s.pageError = ""
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()

	if err := saveTasksToStore(ctx, host, tasksCopy); err != nil {
		_ = s.setPageErrorAndSync(ctx, host, err.Error())
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.publishAllUI(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return encodeRPCResult(s.currentSnapshot(host))
}

func (s *Service) rpcRunNow(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.ensureLoaded(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	var args struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.ID) == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "task id is required")
	}
	cp := pageTextsForLocale(s.currentLocale(host))
	skipped, err := s.runTask(ctx, host, strings.TrimSpace(args.ID), false)
	if err != nil {
		notifyHostToast(ctx, host, "error", cp.toastRunFailed+err.Error())
		_ = s.setPageErrorAndSync(ctx, host, err.Error())
		return pluginapi.UIRPCResponse{}, err
	}
	if skipped {
		notifyHostToast(ctx, host, "info", cp.toastAlreadyRunning)
	}
	if err := s.publishAllUI(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return encodeRPCResult(map[string]any{
		"skipped":  skipped,
		"snapshot": s.currentSnapshot(host),
	})
}

func (s *Service) rpcDelete(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.ensureLoaded(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	var args struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.ID) == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "task id is required")
	}
	targetID := strings.TrimSpace(args.ID)
	_, _ = host.Alarms().Clear(ctx, alarmIDForTask(targetID))
	_, _ = host.Notifications().Remove(ctx, notifIDForTask(targetID))

	s.mu.Lock()
	filtered := make([]Task, 0, len(s.tasks))
	for _, item := range s.tasks {
		if item.ID != targetID {
			filtered = append(filtered, item)
		}
	}
	s.tasks = filtered
	if s.focusTaskID == targetID {
		s.focusTaskID = ""
	}
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()

	if err := saveTasksToStore(ctx, host, tasksCopy); err != nil {
		_ = s.setPageErrorAndSync(ctx, host, err.Error())
		return pluginapi.UIRPCResponse{}, err
	}
	if err := s.publishAllUI(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return encodeRPCResult(s.currentSnapshot(host))
}

func (s *Service) rpcOpenSession(ctx context.Context, rawArgs json.RawMessage, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	if err := s.ensureLoaded(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	var args struct {
		ID           string `json:"id"`
		GestureToken string `json:"gestureToken"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.ID) == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "task id is required")
	}
	s.mu.Lock()
	task, ok := findTaskInSlice(s.tasks, strings.TrimSpace(args.ID))
	s.mu.Unlock()
	if !ok {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, "scheduled task not found")
	}
	sid := strings.TrimSpace(task.LastSessionID)
	if sid == "" {
		return encodeRPCResult(map[string]any{"ok": false, "snapshot": s.currentSnapshot(host)})
	}
	cp := pageTextsForLocale(s.currentLocale(host))
	if _, err := host.Sessions().Get(ctx, sid); err != nil {
		_ = s.setPageErrorAndSync(ctx, host, cp.errSessionMissing)
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, cp.errSessionMissing)
	}
	if task.UnseenFailure {
		_ = s.markTaskSeen(ctx, host, task.ID)
	}
	token := strings.TrimSpace(args.GestureToken)
	if token == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "open session requires non-empty gestureToken")
	}
	if err := host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenSession,
		Target:       sid,
		GestureToken: token,
	}); err != nil {
		_ = s.setPageErrorAndSync(ctx, host, err.Error())
		return pluginapi.UIRPCResponse{}, err
	}
	return encodeRPCResult(map[string]any{
		"ok":       true,
		"snapshot": s.currentSnapshot(host),
	})
}

func (s *Service) rpcDismissError(ctx context.Context, host *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	s.mu.Lock()
	s.pageError = ""
	s.mu.Unlock()
	if err := s.publishAllUI(ctx, host); err != nil {
		return pluginapi.UIRPCResponse{}, err
	}
	return encodeRPCResult(s.currentSnapshot(host))
}

func (s *Service) setPageErrorAndSync(ctx context.Context, host *pluginsdk.Host, msg string) error {
	s.mu.Lock()
	s.pageError = strings.TrimSpace(msg)
	s.mu.Unlock()
	return s.publishAllUI(ctx, host)
}

func (s *Service) scheduleFocusClear(host *pluginsdk.Host, taskID string) {
	s.mu.Lock()
	if s.focusTimer != nil {
		s.focusTimer.Stop()
	}
	s.focusTimer = time.AfterFunc(focusHighlightDuration, func() {
		s.mu.Lock()
		changed := s.focusTaskID == taskID
		if changed {
			s.focusTaskID = ""
		}
		s.mu.Unlock()
		if changed && host != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = s.publishAllUI(ctx, host)
		}
	})
	s.mu.Unlock()
}
