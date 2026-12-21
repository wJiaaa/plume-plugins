// ui_page_actions.go 处理定时任务独立管理页的全部声明式用户动作：新建、就地编辑、周期与时间切换、
// 启停、立即运行、打开上次会话、删除确认 SubDialog 以及 2.5s 焦点高亮淡出。
package scheduled

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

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

func (s *Service) handlePageUIAction(ctx context.Context, host *pluginsdk.Host, actionID string, ev uischema.ActionEvent) error {
	if host == nil {
		return pluginapi.NewError(pluginapi.CodeProcessExited, "host transport is not initialized")
	}
	switch actionID {
	case pageActionNew:
		return s.handlePageNewTask(ctx, host)
	case pageActionDismissErr:
		s.mu.Lock()
		s.pageError = ""
		s.mu.Unlock()
		return s.publishAllUI(ctx, host)
	case pageActionCancelDelete:
		s.mu.Lock()
		s.pendingDeleteID = ""
		s.mu.Unlock()
		return s.publishAllUI(ctx, host)
	case pageActionConfirmDelete:
		return s.handlePageConfirmDelete(ctx, host)
	}

	switch {
	case strings.HasPrefix(actionID, ctrlPrefixName):
		return s.handlePageEditText(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixName), actionID, ev, true)
	case strings.HasPrefix(actionID, ctrlPrefixPrompt):
		return s.handlePageEditText(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixPrompt), actionID, ev, false)
	case strings.HasPrefix(actionID, ctrlPrefixKind):
		return s.handlePageChangeKind(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixKind), actionID, ev)
	case strings.HasPrefix(actionID, ctrlPrefixHour):
		return s.handlePageChangeTimePart(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixHour), actionID, ev, false)
	case strings.HasPrefix(actionID, ctrlPrefixMin):
		return s.handlePageChangeTimePart(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixMin), actionID, ev, true)
	case strings.HasPrefix(actionID, ctrlPrefixInterval):
		return s.handlePageChangeInterval(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixInterval), actionID, ev)
	case strings.HasPrefix(actionID, ctrlPrefixEnabled):
		return s.handlePageToggleEnabled(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixEnabled), actionID, ev)
	case strings.HasPrefix(actionID, ctrlPrefixRun):
		return s.handlePageRunNow(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixRun))
	case strings.HasPrefix(actionID, ctrlPrefixDelete):
		return s.handlePageRequestDelete(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixDelete))
	case strings.HasPrefix(actionID, ctrlPrefixOpen):
		return s.handlePageOpenSession(ctx, host, strings.TrimPrefix(actionID, ctrlPrefixOpen), ev.GestureToken)
	default:
		return nil
	}
}

func (s *Service) handlePageNewTask(ctx context.Context, host *pluginsdk.Host) error {
	if err := s.ensureLoaded(ctx, host); err != nil {
		return s.setPageErrorAndSync(ctx, host, err.Error())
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
		return s.setPageErrorAndSync(ctx, host, err.Error())
	}
	newTask.NextRunAt = nextMs

	s.mu.Lock()
	s.tasks = append([]Task{newTask}, s.tasks...)
	s.pageError = ""
	s.focusTaskID = newTask.ID
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()

	if err := saveTasksToStore(ctx, host, tasksCopy); err != nil {
		return s.setPageErrorAndSync(ctx, host, err.Error())
	}
	if err := s.publishAllUI(ctx, host); err != nil {
		return err
	}
	s.scheduleFocusClear(host, newTask.ID)
	return nil
}

func (s *Service) handlePageEditText(ctx context.Context, host *pluginsdk.Host, tok, actionID string, ev uischema.ActionEvent, isName bool) error {
	task, ok := s.findTaskByToken(tok)
	if !ok {
		return nil
	}
	rawVal, exists := ev.Values[actionID]
	if !exists {
		return nil
	}
	var val string
	if err := json.Unmarshal(rawVal, &val); err != nil {
		return nil
	}
	cp := pageTextsForLocale(s.currentLocale(host))
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		errMsg := cp.errPromptRequired
		if isName {
			errMsg = cp.errNameRequired
		}
		s.mu.Lock()
		s.cardErrors[task.ID] = errMsg
		if isName {
			s.cardNameDrafts[task.ID] = val
		} else {
			s.cardPromptDrafts[task.ID] = val
		}
		s.mu.Unlock()
		return s.publishAllUI(ctx, host)
	}
	next := task
	if isName {
		if trimmed == task.Name {
			s.clearCardInlineState(task.ID)
			return s.publishAllUI(ctx, host)
		}
		next.Name = trimmed
	} else {
		if trimmed == task.Prompt {
			s.clearCardInlineState(task.ID)
			return s.publishAllUI(ctx, host)
		}
		next.Prompt = trimmed
	}
	return s.persistTaskUpdate(ctx, host, next)
}

func (s *Service) handlePageChangeKind(ctx context.Context, host *pluginsdk.Host, tok, actionID string, ev uischema.ActionEvent) error {
	task, ok := s.findTaskByToken(tok)
	if !ok {
		return nil
	}
	rawVal, exists := ev.Values[actionID]
	if !exists {
		return nil
	}
	var nextKind string
	if err := json.Unmarshal(rawVal, &nextKind); err != nil {
		return nil
	}
	nextKind = strings.TrimSpace(nextKind)
	if nextKind != taskKindDaily && nextKind != taskKindInterval {
		return nil
	}
	next := task
	next.Kind = nextKind
	if nextKind == taskKindDaily {
		if _, _, norm, valid := parseDailyTime(next.DailyTime); valid {
			next.DailyTime = norm
		} else {
			next.DailyTime = defaultDailyTime
		}
		next.IntervalMinutes = 0
	} else {
		next.IntervalMinutes = clampIntervalMinutes(next.IntervalMinutes)
		next.DailyTime = ""
	}
	return s.persistTaskUpdate(ctx, host, next)
}

func (s *Service) handlePageChangeTimePart(ctx context.Context, host *pluginsdk.Host, tok, actionID string, ev uischema.ActionEvent, isMinute bool) error {
	task, ok := s.findTaskByToken(tok)
	if !ok {
		return nil
	}
	rawVal, exists := ev.Values[actionID]
	if !exists {
		return nil
	}
	var optID string
	if err := json.Unmarshal(rawVal, &optID); err != nil {
		return nil
	}
	optID = strings.TrimSpace(optID)
	hh, mm := splitDailyTime(task.DailyTime)
	if isMinute {
		mm = strings.TrimPrefix(optID, "m")
	} else {
		hh = strings.TrimPrefix(optID, "h")
	}
	_, _, norm, valid := parseDailyTime(hh + ":" + mm)
	if !valid {
		cp := pageTextsForLocale(s.currentLocale(host))
		s.mu.Lock()
		s.cardErrors[task.ID] = cp.errDailyTime
		s.mu.Unlock()
		return s.publishAllUI(ctx, host)
	}
	next := task
	next.Kind = taskKindDaily
	next.DailyTime = norm
	next.IntervalMinutes = 0
	return s.persistTaskUpdate(ctx, host, next)
}

func (s *Service) handlePageChangeInterval(ctx context.Context, host *pluginsdk.Host, tok, actionID string, ev uischema.ActionEvent) error {
	task, ok := s.findTaskByToken(tok)
	if !ok {
		return nil
	}
	rawVal, exists := ev.Values[actionID]
	if !exists {
		return nil
	}
	var num float64
	if err := json.Unmarshal(rawVal, &num); err != nil || math.IsNaN(num) || math.IsInf(num, 0) {
		return nil
	}
	mins := int(math.Round(num))
	if mins < 1 || mins > maxIntervalMinutes {
		cp := pageTextsForLocale(s.currentLocale(host))
		s.mu.Lock()
		s.cardErrors[task.ID] = cp.errInterval
		s.mu.Unlock()
		return s.publishAllUI(ctx, host)
	}
	next := task
	next.Kind = taskKindInterval
	next.IntervalMinutes = mins
	next.DailyTime = ""
	return s.persistTaskUpdate(ctx, host, next)
}

func (s *Service) handlePageToggleEnabled(ctx context.Context, host *pluginsdk.Host, tok, actionID string, ev uischema.ActionEvent) error {
	task, ok := s.findTaskByToken(tok)
	if !ok {
		return nil
	}
	rawVal, exists := ev.Values[actionID]
	if !exists {
		return nil
	}
	var enabled bool
	if err := json.Unmarshal(rawVal, &enabled); err != nil {
		return nil
	}
	next := task
	next.Enabled = enabled
	return s.persistTaskUpdate(ctx, host, next)
}

func (s *Service) handlePageRunNow(ctx context.Context, host *pluginsdk.Host, tok string) error {
	task, ok := s.findTaskByToken(tok)
	if !ok {
		return nil
	}
	cp := pageTextsForLocale(s.currentLocale(host))
	if skipped, err := s.runTask(ctx, host, task.ID, false); err != nil {
		notifyHostToast(ctx, host, "error", cp.toastRunFailed+err.Error())
		return s.setPageErrorAndSync(ctx, host, err.Error())
	} else if skipped {
		notifyHostToast(ctx, host, "info", cp.toastAlreadyRunning)
	}
	return s.publishAllUI(ctx, host)
}

func (s *Service) handlePageRequestDelete(ctx context.Context, host *pluginsdk.Host, tok string) error {
	task, ok := s.findTaskByToken(tok)
	if !ok {
		return nil
	}
	s.mu.Lock()
	s.deleteDialogSeq++
	s.pendingDeleteID = task.ID
	s.mu.Unlock()
	return s.publishAllUI(ctx, host)
}

func (s *Service) handlePageConfirmDelete(ctx context.Context, host *pluginsdk.Host) error {
	s.mu.Lock()
	targetID := strings.TrimSpace(s.pendingDeleteID)
	s.pendingDeleteID = ""
	s.mu.Unlock()
	if targetID == "" {
		return s.publishAllUI(ctx, host)
	}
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
	delete(s.cardErrors, targetID)
	delete(s.cardNameDrafts, targetID)
	delete(s.cardPromptDrafts, targetID)
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()

	if err := saveTasksToStore(ctx, host, tasksCopy); err != nil {
		return s.setPageErrorAndSync(ctx, host, err.Error())
	}
	return s.publishAllUI(ctx, host)
}

func (s *Service) handlePageOpenSession(ctx context.Context, host *pluginsdk.Host, tok, gestureToken string) error {
	task, ok := s.findTaskByToken(tok)
	if !ok {
		return nil
	}
	sid := strings.TrimSpace(task.LastSessionID)
	if sid == "" {
		return nil
	}
	cp := pageTextsForLocale(s.currentLocale(host))
	if _, err := host.Sessions().Get(ctx, sid); err != nil {
		return s.setPageErrorAndSync(ctx, host, cp.errSessionMissing)
	}
	if task.UnseenFailure {
		_ = s.markTaskSeen(ctx, host, task.ID)
	}
	token := strings.TrimSpace(gestureToken)
	if token == "" {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "open session requires non-empty gestureToken")
	}
	if err := host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenSession,
		Target:       sid,
		GestureToken: token,
	}); err != nil {
		return s.setPageErrorAndSync(ctx, host, err.Error())
	}
	return nil
}

func (s *Service) persistTaskUpdate(ctx context.Context, host *pluginsdk.Host, next Task) error {
	if err := validateTask(&next); err != nil {
		s.mu.Lock()
		s.cardErrors[next.ID] = err.Error()
		s.mu.Unlock()
		return s.publishAllUI(ctx, host)
	}
	next.UpdatedAt = s.nowFn().UnixMilli()
	nextMs, err := syncTaskAlarm(ctx, host, next)
	if err != nil {
		return s.setPageErrorAndSync(ctx, host, err.Error())
	}
	next.NextRunAt = nextMs

	s.mu.Lock()
	for i := range s.tasks {
		if s.tasks[i].ID == next.ID {
			s.tasks[i] = next
			break
		}
	}
	delete(s.cardErrors, next.ID)
	delete(s.cardNameDrafts, next.ID)
	delete(s.cardPromptDrafts, next.ID)
	s.pageError = ""
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()

	if err := saveTasksToStore(ctx, host, tasksCopy); err != nil {
		return s.setPageErrorAndSync(ctx, host, err.Error())
	}
	return s.publishAllUI(ctx, host)
}

func (s *Service) findTaskByToken(tok string) (Task, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.tasks {
		if taskIDToken(item.ID) == tok {
			return item, true
		}
	}
	return Task{}, false
}

func (s *Service) clearCardInlineState(taskID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cardErrors, taskID)
	delete(s.cardNameDrafts, taskID)
	delete(s.cardPromptDrafts, taskID)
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
