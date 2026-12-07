package plugin

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.daily-quote/internal/quotes"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestDailyQuoteLifecycleSettingsLocaleAndMidnight(t *testing.T) {
	t.Setenv(pluginapi.EnvPluginLocale, pluginapi.LocaleZhHans)

	var clkMu sync.Mutex
	curTime := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	clk := func() time.Time {
		clkMu.Lock()
		defer clkMu.Unlock()
		return curTime
	}

	p, err := New(Options{Clock: clk})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	t.Cleanup(p.Close)

	h := plugintest.New(t, p.Server(), plugintest.WithAllCapabilities())

	// 1. 挂载 welcome_line，确认默认立即发布今日简体中文精选语录。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "ext:" + PluginID + ":" + WelcomeLineID,
		SlotID:    WelcomeLineID,
		Kind:      pluginapi.UISlotWelcomeLine,
	}); err != nil {
		t.Fatalf("MountUI welcome_line failed: %v", err)
	}
	wantZhDay1 := quotes.Pick("zh-Hans", quotes.DefaultSettings(), curTime, 0).Text
	wlDoc, _ := latestDocFor(t, h, WelcomeLineID)
	if wlDoc.Disabled || wlDoc.Title != wantZhDay1 {
		t.Fatalf("unexpected initial welcome_line: doc=%+v want=%q", wlDoc, wantZhDay1)
	}

	// 2. 挂载 native_settings，严格校验声明式文档结构与往返解码。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: "ext:" + PluginID + ":" + NativeSettingsID,
		SlotID:    NativeSettingsID,
		Kind:      pluginapi.UISlotNativeSettings,
	}); err != nil {
		t.Fatalf("MountUI native_settings failed: %v", err)
	}
	settingsDoc, rev := latestDocFor(t, h, NativeSettingsID)
	if settingsDoc.Title != zhMessages.title {
		t.Fatalf("expected Chinese settings title %q, got %q", zhMessages.title, settingsDoc.Title)
	}

	// 3. 点击「换一句」，同时更新 welcome_line 与设置页预览，且点击「恢复今日」可还原。
	defaultVals := map[string]json.RawMessage{
		ControlEnabled:      json.RawMessage(`true`),
		ControlSource:       json.RawMessage(`"builtin"`),
		ControlCustomQuotes: json.RawMessage(`""`),
	}
	nextEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionNextQuote,
		Values:     defaultVals,
	}
	if err := uischema.ValidateAction(settingsDoc, nextEv); err != nil {
		t.Fatalf("ValidateAction(next_quote) failed: %v", err)
	}
	triggerAction(t, h, nextEv)
	wlNext, _ := latestDocFor(t, h, WelcomeLineID)
	if wlNext.Title == "" || wlNext.Title == wantZhDay1 {
		t.Fatalf("expected next_quote to change welcome_line from %q, got %q", wantZhDay1, wlNext.Title)
	}

	settingsDoc, rev = latestDocFor(t, h, NativeSettingsID)
	resetEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionResetToday,
		Values:     defaultVals,
	}
	if err := uischema.ValidateAction(settingsDoc, resetEv); err != nil {
		t.Fatalf("ValidateAction(reset_today) failed: %v", err)
	}
	triggerAction(t, h, resetEv)
	wlRestored, _ := latestDocFor(t, h, WelcomeLineID)
	if wlRestored.Title != wantZhDay1 {
		t.Fatalf("expected reset_today to restore %q, got %q", wantZhDay1, wlRestored.Title)
	}

	// 4. 提交超长自定义语录应被内联拦截、不覆盖持久化设置。
	settingsDoc, rev = latestDocFor(t, h, NativeSettingsID)
	tooManyLines := strings.Repeat("一条自定义语录\n", quotes.MaxCustomQuotes+1)
	rawTooMany, _ := json.Marshal(tooManyLines)
	badSaveEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ControlEnabled:      json.RawMessage(`true`),
			ControlSource:       json.RawMessage(`"custom"`),
			ControlCustomQuotes: rawTooMany,
		},
	}
	if err := uischema.ValidateAction(settingsDoc, badSaveEv); err != nil {
		t.Fatalf("ValidateAction(badSaveEv) failed: %v", err)
	}
	triggerAction(t, h, badSaveEv)
	if _, ok := h.SettingValue(settingsKeyCustomQuotes); ok {
		t.Fatal("invalid custom quotes must not be persisted")
	}
	errDoc, rev := latestDocFor(t, h, NativeSettingsID)
	rawErrDoc, _ := json.Marshal(errDoc)
	if !strings.Contains(string(rawErrDoc), zhMessages.errCustomTooMany) {
		t.Fatalf("expected inline validation error %q in settings doc, got %s", zhMessages.errCustomTooMany, rawErrDoc)
	}

	// 5. 保存自定义语录并切换来源为 custom，立即更新 welcome_line 并持久化设置。
	customSaveEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ControlEnabled:      json.RawMessage(`true`),
			ControlSource:       json.RawMessage(`"custom"`),
			ControlCustomQuotes: json.RawMessage(`"保持好奇，保持克制。"`),
		},
	}
	if err := uischema.ValidateAction(errDoc, customSaveEv); err != nil {
		t.Fatalf("ValidateAction(customSaveEv) failed: %v", err)
	}
	triggerAction(t, h, customSaveEv)
	wlCustom, _ := latestDocFor(t, h, WelcomeLineID)
	if wlCustom.Disabled || wlCustom.Title != "保持好奇，保持克制。" {
		t.Fatalf("expected custom quote published to welcome_line, got %+v", wlCustom)
	}
	if rawSrc, ok := h.SettingValue(settingsKeySource); !ok || string(rawSrc) != `"custom"` {
		t.Fatalf("expected source=custom persisted, got %s (ok=%v)", rawSrc, ok)
	}

	// 6. 关闭「在欢迎页显示语录」应推送 Disabled=true 文档使宿主干净隐藏。
	settingsDoc, rev = latestDocFor(t, h, NativeSettingsID)
	disableEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ControlEnabled:      json.RawMessage(`false`),
			ControlSource:       json.RawMessage(`"builtin"`),
			ControlCustomQuotes: json.RawMessage(`""`),
		},
	}
	if err := uischema.ValidateAction(settingsDoc, disableEv); err != nil {
		t.Fatalf("ValidateAction(disableEv) failed: %v", err)
	}
	triggerAction(t, h, disableEv)
	wlHidden, _ := latestDocFor(t, h, WelcomeLineID)
	if !wlHidden.Disabled || wlHidden.Title != "" {
		t.Fatalf("expected disabled welcome_line when enabled=false, got %+v", wlHidden)
	}

	// 7. 重新开启内置语录，再验证宿主语言热切换至英文（state.sync scope="locale"）。
	settingsDoc, rev = latestDocFor(t, h, NativeSettingsID)
	reEnableEv := uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionSaveSettings,
		Values: map[string]json.RawMessage{
			ControlEnabled:      json.RawMessage(`true`),
			ControlSource:       json.RawMessage(`"builtin"`),
			ControlCustomQuotes: json.RawMessage(`""`),
		},
	}
	triggerAction(t, h, reEnableEv)

	if err := h.EmitStateSync(pluginapi.StateSyncBody{
		Scope: pluginapi.StateScopeLocale,
		Data:  json.RawMessage(`{"locale":"en"}`),
	}); err != nil {
		t.Fatalf("EmitStateSync locale failed: %v", err)
	}
	wantEnDay1 := quotes.Pick("en", quotes.DefaultSettings(), curTime, 0).Text
	waitUntil(t, 2*time.Second, "english welcome_line and settings published", func() bool {
		w, okW := tryLatestDocFor(h, WelcomeLineID)
		s, okS := tryLatestDocFor(h, NativeSettingsID)
		return okW && okS && w.Title == wantEnDay1 && s.Title == enMessages.title
	})

	// 8. 跨零点自动重置手动偏移并切换次日语录。
	settingsDoc, rev = latestDocFor(t, h, NativeSettingsID)
	triggerAction(t, h, uischema.ActionEvent{
		DocumentID: NativeSettingsID,
		Slot:       uischema.SlotNativeSettings,
		Revision:   rev,
		ActionID:   ActionNextQuote,
		Values:     defaultVals,
	})
	clkMu.Lock()
	curTime = curTime.AddDate(0, 0, 1)
	day2 := curTime
	clkMu.Unlock()
	p.RefreshForClock()

	wantEnDay2 := quotes.Pick("en", quotes.DefaultSettings(), day2, 0).Text
	wlDay2, _ := latestDocFor(t, h, WelcomeLineID)
	if wlDay2.Title != wantEnDay2 {
		t.Fatalf("expected midnight rollover quote %q, got %q", wantEnDay2, wlDay2.Title)
	}

	// 9. 卸载槽位与优雅关闭。
	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: "ext:" + PluginID + ":" + NativeSettingsID}); err != nil {
		t.Fatalf("UnmountUI settings failed: %v", err)
	}
	if err := h.UnmountUI(pluginapi.UIUnmountBody{SurfaceID: "ext:" + PluginID + ":" + WelcomeLineID}); err != nil {
		t.Fatalf("UnmountUI welcome_line failed: %v", err)
	}
}

func triggerAction(t *testing.T, h *plugintest.Harness, ev uischema.ActionEvent) {
	t.Helper()
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal action event: %v", err)
	}
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: ev.DocumentID,
		SlotID:    string(ev.Slot),
		ActionID:  ev.ActionID,
		Payload:   raw,
	}); err != nil {
		t.Fatalf("TriggerUIAction(%s) failed: %v", ev.ActionID, err)
	}
}

func latestDocFor(t *testing.T, h *plugintest.Harness, surfaceID string) (uischema.Document, uint64) {
	t.Helper()
	pubs := h.PublishedUIs()
	for i := len(pubs) - 1; i >= 0; i-- {
		if pubs[i].SurfaceID == surfaceID && len(pubs[i].Document) > 0 {
			doc, err := uischema.DecodeDocument(pubs[i].Document)
			if err != nil {
				t.Fatalf("DecodeDocument(%s) failed: %v", surfaceID, err)
			}
			return doc, pubs[i].Revision
		}
	}
	t.Fatalf("no published UI document found for surface %q", surfaceID)
	return uischema.Document{}, 0
}

func tryLatestDocFor(h *plugintest.Harness, surfaceID string) (uischema.Document, bool) {
	pubs := h.PublishedUIs()
	for i := len(pubs) - 1; i >= 0; i-- {
		if pubs[i].SurfaceID == surfaceID && len(pubs[i].Document) > 0 {
			doc, err := uischema.DecodeDocument(pubs[i].Document)
			if err != nil {
				return uischema.Document{}, false
			}
			return doc, true
		}
	}
	return uischema.Document{}, false
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		<-tick.C
	}
	t.Fatalf("timed out waiting for %s", desc)
}
