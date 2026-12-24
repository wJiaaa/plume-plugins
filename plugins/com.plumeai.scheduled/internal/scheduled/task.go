// task.go 定义 com.plumeai.scheduled 插件私有任务模型、校验规则、下次运行时间计算，
// 以及经宿主通用原语 store / alarms.manage / ui.notifications 的持久化与同步辅助。
package scheduled

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

const (
	// PluginID 是定时任务官方市场插件的规范标识。
	PluginID = "com.plumeai.scheduled"
	// DefaultVersion 是默认插件版本号。
	DefaultVersion = "0.2.3"
	// RailPageID 是定时任务独立管理页槽位 ID。
	RailPageID = "scheduled"
	// SettingsSlotID 是定时任务插件设置概览槽位 ID。
	SettingsSlotID = "settings"
	// AlertSlotID 是输入框上方失败提醒横幅槽位 ID。
	AlertSlotID = "alert"

	storeKeyTasks = "scheduled_tasks_v1"

	taskKindDaily    = "daily"
	taskKindInterval = "interval"

	taskStatusIdle    = "idle"
	taskStatusRunning = "running"
	taskStatusDone    = "done"
	taskStatusFailed  = "failed"

	defaultDailyTime       = "09:00"
	defaultIntervalMinutes = 60
	maxIntervalMinutes     = 60 * 24
)

// Task 描述一条完全由插件自管的定时自动化任务配置与最近运行快照。
type Task struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Prompt          string `json:"prompt"`
	ProjectID       string `json:"projectId,omitempty"`
	CWD             string `json:"cwd,omitempty"`
	Model           string `json:"model,omitempty"`
	HarnessID       string `json:"harnessId,omitempty"`
	Enabled         bool   `json:"enabled"`
	Kind            string `json:"kind"`
	DailyTime       string `json:"dailyTime,omitempty"`
	IntervalMinutes int    `json:"intervalMinutes,omitempty"`
	LastRunAt       int64  `json:"lastRunAt,omitempty"`
	LastSessionID   string `json:"lastSessionId,omitempty"`
	LastStatus      string `json:"lastStatus,omitempty"`
	LastError       string `json:"lastError,omitempty"`
	UnseenFailure   bool   `json:"unseenFailure,omitempty"`
	CreatedAt       int64  `json:"createdAt"`
	UpdatedAt       int64  `json:"updatedAt"`
	NextRunAt       int64  `json:"nextRunAt,omitempty"`
}

type persistedTasksDoc struct {
	Version int    `json:"version"`
	Tasks   []Task `json:"tasks"`
}

type sessionInfoSnapshot struct {
	Exists          bool
	Running         bool
	WaitingApproval bool
	LastError       string
}

func alarmIDForTask(taskID string) string {
	return "task_" + taskIDToken(taskID)
}

func notifIDForTask(taskID string) string {
	return "fail_" + taskIDToken(taskID)
}

func taskIDToken(taskID string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(taskID))
	return fmt.Sprintf("t%016x", h.Sum64())
}

func findTaskInSlice(tasks []Task, id string) (Task, bool) {
	for _, item := range tasks {
		if item.ID == id {
			return item, true
		}
	}
	return Task{}, false
}

func validateTask(t *Task) error {
	if t == nil {
		return errors.New("task is required")
	}
	t.ID = strings.TrimSpace(t.ID)
	t.Name = strings.TrimSpace(t.Name)
	t.Prompt = strings.TrimSpace(t.Prompt)
	t.ProjectID = strings.TrimSpace(t.ProjectID)
	t.CWD = strings.TrimSpace(t.CWD)
	t.Model = strings.TrimSpace(t.Model)
	t.HarnessID = strings.TrimSpace(t.HarnessID)
	t.Kind = strings.ToLower(strings.TrimSpace(t.Kind))
	t.DailyTime = strings.TrimSpace(t.DailyTime)
	t.LastSessionID = strings.TrimSpace(t.LastSessionID)
	t.LastStatus = strings.ToLower(strings.TrimSpace(t.LastStatus))
	t.LastError = strings.TrimSpace(t.LastError)

	if t.Name == "" {
		return errors.New("task name is required")
	}
	if t.Prompt == "" {
		return errors.New("task prompt is required")
	}
	switch t.Kind {
	case taskKindDaily:
		_, _, norm, ok := parseDailyTime(t.DailyTime)
		if !ok {
			return errors.New("daily time must be HH:MM (00:00..23:59)")
		}
		t.DailyTime = norm
		t.IntervalMinutes = 0
	case taskKindInterval:
		if t.IntervalMinutes < 1 || t.IntervalMinutes > maxIntervalMinutes {
			return errors.New("interval minutes must be between 1 and 1440")
		}
		t.DailyTime = ""
	default:
		return fmt.Errorf("unsupported task kind %q", t.Kind)
	}
	switch t.LastStatus {
	case "", taskStatusIdle:
		t.LastStatus = taskStatusIdle
	case taskStatusRunning, taskStatusDone, taskStatusFailed:
	default:
		t.LastStatus = taskStatusIdle
	}
	return nil
}

func parseDailyTime(raw string) (hour, minute int, normalized string, ok bool) {
	s := strings.TrimSpace(raw)
	if len(s) != 5 || s[2] != ':' {
		return 0, 0, "", false
	}
	for _, idx := range []int{0, 1, 3, 4} {
		if s[idx] < '0' || s[idx] > '9' {
			return 0, 0, "", false
		}
	}
	h, err := strconv.Atoi(s[:2])
	if err != nil || h < 0 || h > 23 {
		return 0, 0, "", false
	}
	m, err := strconv.Atoi(s[3:])
	if err != nil || m < 0 || m > 59 {
		return 0, 0, "", false
	}
	return h, m, fmt.Sprintf("%02d:%02d", h, m), true
}

func splitDailyTime(raw string) (hour, minute string) {
	h, m, _, ok := parseDailyTime(raw)
	if !ok {
		return "00", "00"
	}
	return fmt.Sprintf("%02d", h), fmt.Sprintf("%02d", m)
}

func clampIntervalMinutes(mins int) int {
	if mins < 1 {
		return defaultIntervalMinutes
	}
	if mins > maxIntervalMinutes {
		return maxIntervalMinutes
	}
	return mins
}

func computeTaskNextRunMs(t Task, now time.Time) int64 {
	if !t.Enabled {
		return 0
	}
	switch t.Kind {
	case taskKindDaily:
		h, m, _, ok := parseDailyTime(t.DailyTime)
		if !ok {
			return 0
		}
		loc := now.Location()
		cand := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, loc)
		if !cand.After(now) {
			cand = time.Date(now.Year(), now.Month(), now.Day()+1, h, m, 0, 0, loc)
		}
		return cand.UnixMilli()
	case taskKindInterval:
		mins := clampIntervalMinutes(t.IntervalMinutes)
		return now.Add(time.Duration(mins) * time.Minute).UnixMilli()
	default:
		return 0
	}
}

func countUnseenFailures(tasks []Task) int {
	n := 0
	for _, item := range tasks {
		if item.UnseenFailure {
			n++
		}
	}
	return n
}

func loadTasksFromStore(ctx context.Context, host *pluginsdk.Host) ([]Task, error) {
	if host == nil {
		return nil, pluginapi.NewError(pluginapi.CodeProcessExited, "host transport unavailable")
	}
	raw, found, err := host.Store().Get(ctx, storeKeyTasks)
	if err != nil {
		return nil, err
	}
	if !found || len(raw) == 0 {
		return []Task{}, nil
	}
	var doc persistedTasksDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return []Task{}, nil
	}
	out := make([]Task, 0, len(doc.Tasks))
	for _, item := range doc.Tasks {
		cp := item
		if cp.ID == "" {
			continue
		}
		if validateTask(&cp) != nil {
			continue
		}
		out = append(out, cp)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func saveTasksToStore(ctx context.Context, host *pluginsdk.Host, tasks []Task) error {
	if host == nil {
		return pluginapi.NewError(pluginapi.CodeProcessExited, "host transport unavailable")
	}
	if tasks == nil {
		tasks = []Task{}
	}
	raw, err := json.Marshal(persistedTasksDoc{Version: 1, Tasks: tasks})
	if err != nil {
		return err
	}
	return host.Store().Set(ctx, storeKeyTasks, raw)
}

func buildAlarmSpecForTask(t Task) (pluginapi.AlarmSpec, bool) {
	if !t.Enabled {
		return pluginapi.AlarmSpec{}, false
	}
	payload, _ := json.Marshal(map[string]string{"taskId": t.ID})
	spec := pluginapi.AlarmSpec{
		ID:            alarmIDForTask(t.ID),
		MisfirePolicy: pluginapi.AlarmMisfireFireOnce,
		Payload:       payload,
	}
	switch t.Kind {
	case taskKindDaily:
		spec.Kind = pluginapi.AlarmKindDaily
		spec.DailyTime = t.DailyTime
	case taskKindInterval:
		spec.Kind = pluginapi.AlarmKindInterval
		spec.IntervalSeconds = clampIntervalMinutes(t.IntervalMinutes) * 60
	default:
		return pluginapi.AlarmSpec{}, false
	}
	return spec, true
}

func syncTaskAlarm(ctx context.Context, host *pluginsdk.Host, t Task) (int64, error) {
	if host == nil {
		return 0, nil
	}
	spec, enabled := buildAlarmSpecForTask(t)
	if !enabled {
		_, err := host.Alarms().Clear(ctx, alarmIDForTask(t.ID))
		return 0, err
	}
	res, err := host.Alarms().Set(ctx, spec)
	if err != nil {
		return 0, err
	}
	return res.Alarm.NextRunAtUnixMs, nil
}

func syncTaskNotifications(ctx context.Context, host *pluginsdk.Host, tasks []Task, locale string) {
	if host == nil {
		return
	}
	cp := pageTextsForLocale(locale)
	desired := make(map[string]pluginapi.NotificationSpec)
	for _, t := range tasks {
		if !t.UnseenFailure {
			continue
		}
		nid := notifIDForTask(t.ID)
		payload, _ := json.Marshal(map[string]string{"taskId": t.ID})
		desired[nid] = pluginapi.NotificationSpec{
			ID:         nid,
			Title:      sanitizeSingleLine(t.Name, 120),
			Status:     cp.notifyFailedStatus,
			Tone:       pluginapi.NotificationToneDanger,
			Unread:     true,
			Priority:   1,
			SessionID:  strings.TrimSpace(t.LastSessionID),
			PageSlotID: RailPageID,
			ActionID:   notifActionFocusTask,
			Payload:    payload,
		}
	}
	listed, err := host.Notifications().List(ctx)
	if err == nil {
		for _, cur := range listed.Notifications {
			if _, keep := desired[cur.ID]; !keep {
				_, _ = host.Notifications().Remove(ctx, cur.ID)
			}
		}
	}
	for _, spec := range desired {
		_, _ = host.Notifications().Upsert(ctx, spec)
	}
}
