// service.go 装配 com.plumeai.scheduled 纯契约市场插件的服务端、闹钟触发、通知点击、
// 归属会话生命周期同步与三槽位声明式 UI 发布（100% 依赖宿主通用原语，零定时任务专有宿主逻辑）。
package scheduled

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

// Options 配置定时任务插件的发行身份与可选测试时钟。
type Options struct {
	Identity pluginapi.Identity
	Clock    func() time.Time
}

type mountedPageSurface struct {
	surfaceID string
	slotID    string
	mountSeq  uint64
}

// Service 承载 com.plumeai.scheduled 的全部状态与 pluginsdk.Server 实例。
type Service struct {
	srv   *pluginsdk.Server
	id    pluginapi.Identity
	nowFn func() time.Time

	idSeq     atomic.Uint64
	readyOnce sync.Once
	readyCh   chan struct{}

	pubMu sync.Mutex
	mu    sync.Mutex

	loaded           bool
	host             *pluginsdk.Host
	tasks            []Task
	sessionStatuses  map[string]sessionInfoSnapshot
	mountedPages     map[string]mountedPageSurface
	alertMounted     bool
	settingsMounted  bool
	focusTaskID      string
	focusTimer       *time.Timer
	pageError        string
	pendingDeleteID  string
	deleteDialogSeq  uint64
	cardErrors       map[string]string
	cardNameDrafts   map[string]string
	cardPromptDrafts map[string]string
	revs             map[string]uint64
	lastPageDocJSON  map[string][]byte
	lastAlertJSON    []byte
	lastSettingsJSON []byte
	lastBadge        int
}

// New 构造并注册完整的 com.plumeai.scheduled 服务端处理器。
func New(opts Options) (*Service, error) {
	id := opts.Identity
	if strings.TrimSpace(id.ID) == "" {
		id.ID = PluginID
	}
	if strings.TrimSpace(id.Version) == "" {
		id.Version = DefaultVersion
	}
	if id.API == (pluginapi.VersionRange{}) {
		id.API = pluginapi.V2_8Range
	}
	nowFn := opts.Clock
	if nowFn == nil {
		nowFn = time.Now
	}

	svc := &Service{
		srv:              pluginsdk.New(id),
		id:               id,
		nowFn:            nowFn,
		readyCh:          make(chan struct{}),
		sessionStatuses:  make(map[string]sessionInfoSnapshot),
		mountedPages:     make(map[string]mountedPageSurface),
		cardErrors:       make(map[string]string),
		cardNameDrafts:   make(map[string]string),
		cardPromptDrafts: make(map[string]string),
		revs:             make(map[string]uint64),
		lastPageDocJSON:  make(map[string][]byte),
		lastBadge:        -1,
	}

	if err := svc.registerHandlers(); err != nil {
		return nil, err
	}
	return svc, nil
}

// Server 返回底层 pluginsdk.Server 供 main.go 或 plugintest 运行。
func (s *Service) Server() *pluginsdk.Server { return s.srv }

func (s *Service) registerHandlers() error {
	if err := s.srv.OnStarted(func(ctx context.Context, host *pluginsdk.Host) {
		s.readyOnce.Do(func() {
			defer close(s.readyCh)
			s.mu.Lock()
			s.host = host
			s.mu.Unlock()
			_ = s.reconcileAndSync(ctx, host)
		})
	}); err != nil {
		return err
	}
	if err := s.srv.OnAlarm(s.handleAlarmFired); err != nil {
		return err
	}
	if err := s.srv.OnNotificationClicked(s.handleNotificationClicked); err != nil {
		return err
	}
	for _, evName := range []pluginapi.EventHook{
		pluginapi.EventTurnFinished,
		pluginapi.EventSessionOpened,
		pluginapi.EventSessionDeleted,
	} {
		if err := s.srv.OnHook(string(evName), s.handleLifecycleHook); err != nil {
			return err
		}
	}
	if err := s.srv.OnCommandList(func(ctx context.Context, host *pluginsdk.Host) ([]pluginapi.CommandDecl, error) {
		_ = s.ensureLoaded(ctx, host)
		s.mu.Lock()
		tasks := append([]Task(nil), s.tasks...)
		s.mu.Unlock()
		return buildCommandDecls(s.currentLocale(host), tasks), nil
	}); err != nil {
		return err
	}
	if err := s.srv.OnCommand(cmdOpenPage, s.handleOpenPageCommand); err != nil {
		return err
	}
	if err := s.srv.OnCommand(cmdCheckDue, s.handleCheckDueCommand); err != nil {
		return err
	}
	if err := s.srv.OnLocaleChanged(func(ctx context.Context, _ string, host *pluginsdk.Host) error {
		return s.publishAllUI(ctx, host)
	}); err != nil {
		return err
	}
	if err := s.srv.OnUIMount(s.handleUIMount); err != nil {
		return err
	}
	if err := s.srv.OnUIUnmount(s.handleUIUnmount); err != nil {
		return err
	}
	if err := s.srv.OnUIAction(s.handleUIAction); err != nil {
		return err
	}
	return nil
}

func (s *Service) currentLocale(host *pluginsdk.Host) string {
	if host != nil {
		return host.Locale()
	}
	return s.srv.Locale()
}

func (s *Service) nextTaskID(now time.Time) string {
	seq := s.idSeq.Add(1)
	return fmt.Sprintf("task-%d-%d", now.UnixMilli(), seq)
}

func (s *Service) ensureLoaded(ctx context.Context, host *pluginsdk.Host) error {
	s.mu.Lock()
	if s.loaded {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	return s.reconcileAndSync(ctx, host)
}

// reconcileAndSync 从私有 store 加载任务，并与宿主 alarms / sessions 对账下次运行时间与实时运行终态。
func (s *Service) reconcileAndSync(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	tasks, err := loadTasksFromStore(ctx, host)
	if err != nil {
		return err
	}
	now := s.nowFn()
	alarmsResp, _ := host.Alarms().List(ctx)
	alarmByID := make(map[string]pluginapi.AlarmRecord, len(alarmsResp.Alarms))
	for _, rec := range alarmsResp.Alarms {
		alarmByID[rec.ID] = rec
	}

	statuses := make(map[string]sessionInfoSnapshot)
	dirty := false
	for i := range tasks {
		t := &tasks[i]
		// 1. 核对并补齐任务对应的通用闹钟。
		aid := alarmIDForTask(t.ID)
		if t.Enabled {
			if rec, ok := alarmByID[aid]; ok {
				t.NextRunAt = rec.NextRunAtUnixMs
			} else if nextMs, setErr := syncTaskAlarm(ctx, host, *t); setErr == nil {
				t.NextRunAt = nextMs
			} else {
				t.NextRunAt = computeTaskNextRunMs(*t, now)
			}
		} else {
			t.NextRunAt = 0
			if _, ok := alarmByID[aid]; ok {
				_, _ = host.Alarms().Clear(ctx, aid)
			}
		}
		// 2. 与宿主实时会话对账运行状态，防止进程休眠期间丢失终态。
		if sid := strings.TrimSpace(t.LastSessionID); sid != "" {
			sum, gErr := host.Sessions().Get(ctx, sid)
			if gErr != nil {
				statuses[sid] = sessionInfoSnapshot{Exists: false}
				t.LastSessionID = ""
				if t.LastStatus == taskStatusRunning {
					t.LastStatus = taskStatusIdle
				}
				dirty = true
			} else {
				running := sum.Running || sum.SubsessionsBusy
				statuses[sid] = sessionInfoSnapshot{
					Exists:          true,
					Running:         running,
					WaitingApproval: sum.WaitingApproval,
					LastError:       strings.TrimSpace(sum.LastError),
				}
				if t.LastStatus == taskStatusRunning && !running && !sum.WaitingApproval {
					if strings.TrimSpace(sum.LastError) != "" {
						t.LastStatus = taskStatusFailed
						t.LastError = strings.TrimSpace(sum.LastError)
						t.UnseenFailure = true
					} else {
						t.LastStatus = taskStatusDone
						t.LastError = ""
					}
					dirty = true
				}
			}
		}
	}

	if dirty {
		_ = saveTasksToStore(ctx, host, tasks)
	}
	syncTaskNotifications(ctx, host, tasks, s.currentLocale(host))

	s.mu.Lock()
	s.host = host
	s.loaded = true
	s.tasks = tasks
	s.sessionStatuses = statuses
	s.mu.Unlock()
	return s.publishAllUI(ctx, host)
}

func (s *Service) handleAlarmFired(ctx context.Context, ev pluginapi.AlarmFiredPayload, host *pluginsdk.Host) error {
	if err := s.ensureLoaded(ctx, host); err != nil {
		return err
	}
	var meta struct {
		TaskID string `json:"taskId"`
	}
	if len(ev.Payload) > 0 {
		_ = json.Unmarshal(ev.Payload, &meta)
	}
	taskID := strings.TrimSpace(meta.TaskID)
	if taskID == "" {
		s.mu.Lock()
		for _, item := range s.tasks {
			if alarmIDForTask(item.ID) == ev.AlarmID {
				taskID = item.ID
				break
			}
		}
		s.mu.Unlock()
	}
	if taskID == "" {
		_, _ = host.Alarms().Clear(ctx, ev.AlarmID)
		return nil
	}
	_, _ = s.runTask(ctx, host, taskID, true)
	return s.publishAllUI(ctx, host)
}

func (s *Service) handleNotificationClicked(ctx context.Context, ev pluginapi.NotificationClickedPayload, host *pluginsdk.Host) error {
	if err := s.ensureLoaded(ctx, host); err != nil {
		return err
	}
	var meta struct {
		TaskID string `json:"taskId"`
	}
	if len(ev.Payload) > 0 {
		_ = json.Unmarshal(ev.Payload, &meta)
	}
	taskID := strings.TrimSpace(meta.TaskID)
	if taskID == "" {
		return nil
	}
	_ = s.markTaskSeen(ctx, host, taskID)
	if strings.TrimSpace(ev.SessionID) == "" {
		s.mu.Lock()
		s.focusTaskID = taskID
		s.mu.Unlock()
		_ = s.publishAllUI(ctx, host)
		s.scheduleFocusClear(host, taskID)
	}
	return nil
}

func (s *Service) handleLifecycleHook(ctx context.Context, ev pluginapi.HookEvent) error {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return nil
	}
	if err := s.ensureLoaded(ctx, host); err != nil {
		return nil
	}
	sid := strings.TrimSpace(ev.SessionID)
	if sid == "" {
		return nil
	}
	switch ev.Name {
	case pluginapi.EventTurnFinished:
		return s.onTurnFinished(ctx, host, sid, ev.Outcome, ev.Error)
	case pluginapi.EventSessionOpened:
		return s.onSessionOpened(ctx, host, sid)
	case pluginapi.EventSessionDeleted:
		return s.onSessionDeleted(ctx, host, sid)
	default:
		return nil
	}
}

func (s *Service) onTurnFinished(ctx context.Context, host *pluginsdk.Host, sid string, outcome pluginapi.HookOutcome, errMsg string) error {
	s.mu.Lock()
	matched := false
	for i := range s.tasks {
		if strings.TrimSpace(s.tasks[i].LastSessionID) != sid {
			continue
		}
		if s.tasks[i].LastStatus != taskStatusRunning {
			continue
		}
		matched = true
		if outcome == pluginapi.OutcomeFailed {
			s.tasks[i].LastStatus = taskStatusFailed
			s.tasks[i].LastError = strings.TrimSpace(errMsg)
			if s.tasks[i].LastError == "" {
				s.tasks[i].LastError = "failed"
			}
			s.tasks[i].UnseenFailure = true
		} else {
			s.tasks[i].LastStatus = taskStatusDone
			s.tasks[i].LastError = ""
		}
		s.tasks[i].UpdatedAt = s.nowFn().UnixMilli()
	}
	tasksCopy := append([]Task(nil), s.tasks...)
	if st, ok := s.sessionStatuses[sid]; ok {
		st.Running = false
		st.WaitingApproval = false
		s.sessionStatuses[sid] = st
	}
	s.mu.Unlock()
	if !matched {
		return nil
	}
	_ = saveTasksToStore(ctx, host, tasksCopy)
	syncTaskNotifications(ctx, host, tasksCopy, s.currentLocale(host))
	return s.publishAllUI(ctx, host)
}

func (s *Service) onSessionOpened(ctx context.Context, host *pluginsdk.Host, sid string) error {
	s.mu.Lock()
	var markIDs []string
	for _, item := range s.tasks {
		if item.UnseenFailure && strings.TrimSpace(item.LastSessionID) == sid {
			markIDs = append(markIDs, item.ID)
		}
	}
	s.mu.Unlock()
	for _, id := range markIDs {
		_ = s.markTaskSeen(ctx, host, id)
	}
	return nil
}

func (s *Service) onSessionDeleted(ctx context.Context, host *pluginsdk.Host, sid string) error {
	s.mu.Lock()
	changed := false
	for i := range s.tasks {
		if strings.TrimSpace(s.tasks[i].LastSessionID) != sid {
			continue
		}
		s.tasks[i].LastSessionID = ""
		if s.tasks[i].LastStatus == taskStatusRunning {
			s.tasks[i].LastStatus = taskStatusIdle
		}
		changed = true
	}
	delete(s.sessionStatuses, sid)
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()
	if !changed {
		return nil
	}
	_ = saveTasksToStore(ctx, host, tasksCopy)
	syncTaskNotifications(ctx, host, tasksCopy, s.currentLocale(host))
	return s.publishAllUI(ctx, host)
}

// runTask 按单飞防叠跑策略启动单条定时任务：创建归属会话 -> 发送提示词 -> 失败则回滚删空会话并写失败通知。
func (s *Service) runTask(ctx context.Context, host *pluginsdk.Host, taskID string, fromAlarm bool) (skipped bool, err error) {
	s.mu.Lock()
	task, ok := findTaskInSlice(s.tasks, taskID)
	s.mu.Unlock()
	if !ok {
		return false, errors.New("scheduled task not found")
	}
	if fromAlarm && !task.Enabled {
		return true, nil
	}
	// 单飞防叠跑：先查最近一次执行会话是否仍在运行或等待审批。
	if prevSID := strings.TrimSpace(task.LastSessionID); prevSID != "" {
		if sum, gErr := host.Sessions().Get(ctx, prevSID); gErr == nil {
			if sum.Running || sum.SubsessionsBusy || sum.WaitingApproval {
				return true, nil
			}
		}
	}

	created, cErr := host.Sessions().Create(ctx, pluginsdk.SessionCreateRequest{
		Title:     task.Name,
		ProjectID: task.ProjectID,
		CWD:       task.CWD,
		Model:     task.Model,
		HarnessID: task.HarnessID,
	})
	if cErr != nil {
		s.recordStartFailure(ctx, host, taskID, cErr.Error())
		return false, cErr
	}
	if _, sErr := host.Sessions().Send(ctx, pluginsdk.SessionSendRequest{
		SessionID: created.ID,
		Text:      task.Prompt,
	}); sErr != nil {
		_ = host.Sessions().Delete(ctx, created.ID)
		s.recordStartFailure(ctx, host, taskID, sErr.Error())
		return false, sErr
	}

	nowMs := s.nowFn().UnixMilli()
	var nextMs int64
	if task.Enabled {
		if resp, gErr := host.Alarms().Get(ctx, alarmIDForTask(task.ID)); gErr == nil && resp.Found && resp.Alarm != nil {
			nextMs = resp.Alarm.NextRunAtUnixMs
		} else {
			nextMs = computeTaskNextRunMs(task, s.nowFn())
		}
	}

	s.mu.Lock()
	for i := range s.tasks {
		if s.tasks[i].ID == taskID {
			s.tasks[i].LastRunAt = nowMs
			s.tasks[i].LastSessionID = created.ID
			s.tasks[i].LastStatus = taskStatusRunning
			s.tasks[i].LastError = ""
			s.tasks[i].UnseenFailure = false
			s.tasks[i].NextRunAt = nextMs
			s.tasks[i].UpdatedAt = nowMs
			break
		}
	}
	s.sessionStatuses[created.ID] = sessionInfoSnapshot{Exists: true, Running: true}
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()

	_ = saveTasksToStore(ctx, host, tasksCopy)
	syncTaskNotifications(ctx, host, tasksCopy, s.currentLocale(host))
	return false, nil
}

func (s *Service) recordStartFailure(ctx context.Context, host *pluginsdk.Host, taskID, reason string) {
	nowMs := s.nowFn().UnixMilli()
	s.mu.Lock()
	for i := range s.tasks {
		if s.tasks[i].ID == taskID {
			s.tasks[i].LastRunAt = nowMs
			s.tasks[i].LastStatus = taskStatusFailed
			s.tasks[i].LastError = strings.TrimSpace(reason)
			s.tasks[i].UnseenFailure = true
			s.tasks[i].UpdatedAt = nowMs
			break
		}
	}
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()
	_ = saveTasksToStore(ctx, host, tasksCopy)
	syncTaskNotifications(ctx, host, tasksCopy, s.currentLocale(host))
}

func (s *Service) markTaskSeen(ctx context.Context, host *pluginsdk.Host, taskID string) error {
	s.mu.Lock()
	changed := false
	for i := range s.tasks {
		if s.tasks[i].ID == taskID && s.tasks[i].UnseenFailure {
			s.tasks[i].UnseenFailure = false
			changed = true
		}
	}
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()
	if !changed {
		return nil
	}
	_ = saveTasksToStore(ctx, host, tasksCopy)
	_, _ = host.Notifications().Remove(ctx, notifIDForTask(taskID))
	return s.publishAllUI(ctx, host)
}

func (s *Service) markAllSeen(ctx context.Context, host *pluginsdk.Host) error {
	s.mu.Lock()
	changed := false
	for i := range s.tasks {
		if s.tasks[i].UnseenFailure {
			s.tasks[i].UnseenFailure = false
			changed = true
		}
	}
	tasksCopy := append([]Task(nil), s.tasks...)
	s.mu.Unlock()
	if !changed {
		return nil
	}
	_ = saveTasksToStore(ctx, host, tasksCopy)
	_, _ = host.Notifications().Clear(ctx)
	return s.publishAllUI(ctx, host)
}

func (s *Service) handleUIMount(ctx context.Context, req pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	s.mu.Lock()
	s.host = host
	switch req.Kind {
	case pluginapi.UISlotPage:
		sid := strings.TrimSpace(req.SurfaceID)
		if sid == "" {
			sid = RailPageID
		}
		slotID := strings.TrimSpace(req.SlotID)
		if slotID == "" {
			slotID = RailPageID
		}
		if cur, ok := s.mountedPages[sid]; !ok || req.MountSeq == 0 || cur.mountSeq <= req.MountSeq {
			s.mountedPages[sid] = mountedPageSurface{
				surfaceID: sid,
				slotID:    slotID,
				mountSeq:  req.MountSeq,
			}
			delete(s.lastPageDocJSON, sid)
		}
	case pluginapi.UISlotComposerAbove:
		s.alertMounted = true
		s.lastAlertJSON = nil
	case pluginapi.UISlotNativeSettings:
		s.settingsMounted = true
		s.lastSettingsJSON = nil
	}
	s.mu.Unlock()

	if err := s.reconcileAndSync(ctx, host); err != nil {
		return err
	}
	if req.Kind == pluginapi.UISlotPage && parseMountShown(req.Context) {
		_ = s.markAllSeen(ctx, host)
	}
	return s.publishAllUI(ctx, host)
}

func (s *Service) handleUIUnmount(_ context.Context, body pluginapi.UIUnmountBody, _ *pluginsdk.Host) error {
	sid := strings.TrimSpace(body.SurfaceID)
	s.mu.Lock()
	if cur, ok := s.mountedPages[sid]; ok {
		if body.MountSeq == 0 || cur.mountSeq == 0 || cur.mountSeq == body.MountSeq {
			delete(s.mountedPages, sid)
			delete(s.lastPageDocJSON, sid)
		}
	}
	switch sid {
	case AlertSlotID:
		s.alertMounted = false
		s.lastAlertJSON = nil
	case SettingsSlotID:
		s.settingsMounted = false
		s.lastSettingsJSON = nil
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	if err := s.ensureLoaded(ctx, host); err != nil {
		return err
	}
	var (
		ev    uischema.ActionEvent
		hasEv bool
	)
	if len(bytes.TrimSpace(req.Payload)) > 0 {
		decoded, err := pluginsdk.DecodeUIActionEvent(req)
		if err == nil {
			ev = decoded
			hasEv = true
		} else if strings.TrimSpace(req.ActionID) == "" {
			return err
		}
	}
	actionID := strings.TrimSpace(req.ActionID)
	gestureToken := ""
	if hasEv {
		if id := strings.TrimSpace(ev.ActionID); id != "" {
			actionID = id
		}
		gestureToken = strings.TrimSpace(ev.GestureToken)
	}

	switch actionID {
	case actionAlertDismiss:
		return s.markAllSeen(ctx, host)
	case actionAlertLook:
		s.mu.Lock()
		var target Task
		for _, item := range s.tasks {
			if item.UnseenFailure {
				target = item
				break
			}
		}
		s.mu.Unlock()
		if target.ID != "" {
			_ = s.markTaskSeen(ctx, host, target.ID)
			if strings.TrimSpace(target.LastSessionID) != "" && gestureToken != "" {
				return host.HostAction(ctx, uischema.HostAction{
					Kind:         uischema.HostActionOpenSession,
					Target:       target.LastSessionID,
					GestureToken: gestureToken,
				})
			}
			s.mu.Lock()
			s.focusTaskID = target.ID
			s.mu.Unlock()
			_ = s.publishAllUI(ctx, host)
			s.scheduleFocusClear(host, target.ID)
		}
		return s.openRailPage(ctx, host, gestureToken, target.ID)
	case actionOpenPage:
		return s.openRailPage(ctx, host, gestureToken, "")
	case actionCheckDue:
		if err := s.reconcileAndSync(ctx, host); err != nil {
			return err
		}
		notifyHostToast(ctx, host, "info", textsForLocale(s.currentLocale(host)).notifyChecked)
		return nil
	default:
		if hasEv || req.SlotID == RailPageID || req.SurfaceID == RailPageID || strings.HasPrefix(actionID, "page_") || strings.HasPrefix(actionID, "card_") {
			return s.handlePageUIAction(ctx, host, actionID, ev)
		}
		return nil
	}
}

func (s *Service) handleOpenPageCommand(_ context.Context, _ pluginapi.CommandExecRequest, host *pluginsdk.Host) (pluginapi.CommandExecResponse, error) {
	data, err := json.Marshal(map[string]any{
		"action": actionOpenPage,
		"pageId": RailPageID,
	})
	if err != nil {
		return pluginapi.CommandExecResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, "encode open page command response failed")
	}
	return pluginapi.CommandExecResponse{
		Handled: true,
		Output:  textsForLocale(s.currentLocale(host)).notifyOpenPageHint,
		Data:    data,
	}, nil
}

func (s *Service) handleCheckDueCommand(ctx context.Context, _ pluginapi.CommandExecRequest, host *pluginsdk.Host) (pluginapi.CommandExecResponse, error) {
	if err := s.reconcileAndSync(ctx, host); err != nil {
		return pluginapi.CommandExecResponse{}, err
	}
	msg := textsForLocale(s.currentLocale(host)).notifyChecked
	return pluginapi.CommandExecResponse{
		Handled: true,
		Output:  msg,
	}, nil
}

func (s *Service) openRailPage(ctx context.Context, host *pluginsdk.Host, gestureToken, focusTaskID string) error {
	token := strings.TrimSpace(gestureToken)
	if token == "" {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, "open scheduled page requires non-empty gestureToken")
	}
	payload := map[string]any{
		"pageId":   RailPageID,
		"slotKind": string(pluginapi.UISlotPage),
	}
	if fid := strings.TrimSpace(focusTaskID); fid != "" {
		payload["focusTaskId"] = fid
	}
	return host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenPanel,
		Target:       RailPageID,
		Payload:      payload,
		GestureToken: token,
	})
}

func notifyHostToast(ctx context.Context, host *pluginsdk.Host, toastType, title string) {
	if host == nil || strings.TrimSpace(title) == "" {
		return
	}
	_ = host.HostAction(ctx, uischema.HostAction{
		Kind: uischema.HostActionNotify,
		Payload: map[string]any{
			"type":  toastType,
			"title": title,
		},
	})
}

func (s *Service) publishAllUI(ctx context.Context, host *pluginsdk.Host) error {
	if host == nil {
		return nil
	}
	s.pubMu.Lock()
	defer s.pubMu.Unlock()

	locale := s.currentLocale(host)
	s.mu.Lock()
	tasks := append([]Task(nil), s.tasks...)
	statuses := make(map[string]sessionInfoSnapshot, len(s.sessionStatuses))
	for k, v := range s.sessionStatuses {
		statuses[k] = v
	}
	pages := make([]mountedPageSurface, 0, len(s.mountedPages))
	for _, p := range s.mountedPages {
		if p.surfaceID != "" {
			pages = append(pages, p)
		}
	}
	snap := pageRenderSnapshot{
		locale:          locale,
		tasks:           tasks,
		sessionStatus:   statuses,
		focusTaskID:     s.focusTaskID,
		pageError:       s.pageError,
		pendingDeleteID: s.pendingDeleteID,
		deleteDialogSeq: s.deleteDialogSeq,
		cardErrors:      cloneMap(s.cardErrors),
		cardNameDrafts:  cloneMap(s.cardNameDrafts),
		cardPromptDraft: cloneMap(s.cardPromptDrafts),
	}
	alertMounted := s.alertMounted
	settingsMounted := s.settingsMounted
	unseen := countUnseenFailures(tasks)
	prevBadge := s.lastBadge
	s.mu.Unlock()

	if unseen != prevBadge {
		_ = host.HostAction(ctx, uischema.HostAction{
			Kind:   uischema.HostActionSetBadge,
			Target: RailPageID,
			Payload: map[string]any{
				"count": unseen,
			},
		})
		s.mu.Lock()
		s.lastBadge = unseen
		s.mu.Unlock()
	}

	if len(pages) > 0 {
		doc := buildPageDocument(snap)
		for _, target := range pages {
			if err := s.publishPageIfChangedLocked(ctx, host, target, doc); err != nil {
				return err
			}
		}
	}
	if alertMounted {
		doc := buildAlertDocument(locale, tasks)
		if err := s.publishStaticIfChangedLocked(ctx, host, doc, &s.lastAlertJSON); err != nil {
			return err
		}
	}
	if settingsMounted {
		doc := buildSettingsDocument(locale, tasks)
		if err := s.publishStaticIfChangedLocked(ctx, host, doc, &s.lastSettingsJSON); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) publishPageIfChangedLocked(ctx context.Context, host *pluginsdk.Host, target mountedPageSurface, doc uischema.Document) error {
	if err := doc.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if bytes.Equal(s.lastPageDocJSON[target.surfaceID], raw) {
		s.mu.Unlock()
		return nil
	}
	s.revs[target.surfaceID]++
	rev := s.revs[target.surfaceID]
	s.mu.Unlock()

	if err := host.PublishUI(ctx, pluginapi.UIPublishBody{
		SurfaceID: target.surfaceID,
		SlotID:    target.slotID,
		MountSeq:  target.mountSeq,
		Revision:  rev,
		Document:  raw,
	}); err != nil {
		return err
	}
	s.mu.Lock()
	s.lastPageDocJSON[target.surfaceID] = raw
	s.mu.Unlock()
	return nil
}

func (s *Service) publishStaticIfChangedLocked(ctx context.Context, host *pluginsdk.Host, doc uischema.Document, cache *[]byte) error {
	if err := doc.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if bytes.Equal(*cache, raw) {
		s.mu.Unlock()
		return nil
	}
	s.revs[doc.ID]++
	rev := s.revs[doc.ID]
	s.mu.Unlock()

	if err := host.PublishUI(ctx, pluginapi.UIPublishBody{
		SurfaceID: doc.ID,
		SlotID:    string(doc.Slot),
		Revision:  rev,
		Document:  raw,
	}); err != nil {
		return err
	}
	s.mu.Lock()
	*cache = raw
	s.mu.Unlock()
	return nil
}

func cloneMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
