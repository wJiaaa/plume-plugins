// ui_actions.go 处理原生设置页动作闭环（换一句、恢复今日、保存设置）及 welcome_line / native_settings 文档推送。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.daily-quote/internal/quotes"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, h *pluginsdk.Host) error {
	p.bindHostAndWatcher(h)
	p.ensureSettingsLoaded(ctx, h)

	actionID := req.ActionID
	var values map[string]json.RawMessage
	if len(req.Payload) > 0 {
		if ev, err := pluginsdk.DecodeUIActionEvent(req); err == nil {
			if ev.ActionID != "" {
				actionID = ev.ActionID
			}
			values = ev.Values
		}
	}

	switch actionID {
	case ActionNextQuote:
		p.handleNextQuote(ctx, h, values)
	case ActionResetToday:
		p.handleResetToday(ctx, h, values)
	case ActionSaveSettings:
		p.handleSaveSettings(ctx, h, values)
	default:
		p.publishNativeSettings(h)
	}
	return nil
}

func (p *Plugin) handleNextQuote(ctx context.Context, h *pluginsdk.Host, values map[string]json.RawMessage) {
	m := messagesFor(h.Locale())
	p.mu.Lock()
	p.syncDayLocked()
	if len(values) > 0 {
		d := extractDraft(p.settings, values)
		p.draft = &d
	}
	cur := quotes.Pick(h.Locale(), p.settings, p.clock(), p.offset)
	if cur.Total > 1 {
		p.offset = (p.offset + 1) % cur.Total
	}
	if p.draft != nil {
		p.draft.FeedbackTone = uischema.ToneInfo
		p.draft.FeedbackMessage = m.msgSwitchedQuote
	}
	p.mu.Unlock()

	p.publishWelcomeLine(h)
	p.publishNativeSettings(h)
	p.notifyHost(ctx, h, m.msgSwitchedQuote, "info")
}

func (p *Plugin) handleResetToday(ctx context.Context, h *pluginsdk.Host, values map[string]json.RawMessage) {
	m := messagesFor(h.Locale())
	p.mu.Lock()
	p.syncDayLocked()
	if len(values) > 0 {
		d := extractDraft(p.settings, values)
		p.draft = &d
	}
	p.offset = 0
	if p.draft != nil {
		p.draft.FeedbackTone = uischema.ToneInfo
		p.draft.FeedbackMessage = m.msgRestoredToday
	}
	p.mu.Unlock()

	p.publishWelcomeLine(h)
	p.publishNativeSettings(h)
	p.notifyHost(ctx, h, m.msgRestoredToday, "info")
}

func (p *Plugin) handleSaveSettings(ctx context.Context, h *pluginsdk.Host, values map[string]json.RawMessage) {
	m := messagesFor(h.Locale())
	p.mu.Lock()
	base := p.settings
	p.mu.Unlock()

	draft := extractDraft(base, values)
	parsedCustom, parseErr := quotes.ParseCustomQuotes(draft.CustomQuotesText)
	if parseErr != nil {
		switch {
		case errors.Is(parseErr, quotes.ErrCustomInputTooLong):
			draft.CustomQuotesErr = m.errCustomTooLong
		case errors.Is(parseErr, quotes.ErrCustomQuotesTooMany):
			draft.CustomQuotesErr = m.errCustomTooMany
		default:
			draft.CustomQuotesErr = parseErr.Error()
		}
		draft.FeedbackTone = uischema.ToneDanger
		draft.FeedbackMessage = m.errValidation
		p.mu.Lock()
		p.draft = &draft
		p.mu.Unlock()
		p.publishNativeSettings(h)
		return
	}

	next := quotes.Settings{
		Enabled:      draft.Enabled,
		Source:       quotes.NormalizeSource(string(draft.Source)),
		CustomQuotes: parsedCustom,
	}
	sc := h.Settings()
	if err := sc.Set(ctx, settingsKeyEnabled, next.Enabled); err != nil {
		p.setSaveError(h, draft, m.errSavePrefix+err.Error())
		return
	}
	if err := sc.Set(ctx, settingsKeySource, string(next.Source)); err != nil {
		p.setSaveError(h, draft, m.errSavePrefix+err.Error())
		return
	}
	if err := sc.Set(ctx, settingsKeyCustomQuotes, next.CustomQuotes); err != nil {
		p.setSaveError(h, draft, m.errSavePrefix+err.Error())
		return
	}

	savedDraft := DraftFromSettings(next)
	savedDraft.FeedbackTone = uischema.ToneSuccess
	switch {
	case !next.Enabled:
		savedDraft.FeedbackMessage = m.msgSavedHidden
	case next.Source == quotes.SourceCustom && len(next.CustomQuotes) == 0:
		savedDraft.FeedbackTone = uischema.ToneWarning
		savedDraft.FeedbackMessage = m.msgSavedFallback
	default:
		savedDraft.FeedbackMessage = m.msgSaved
	}

	p.mu.Lock()
	sourceChanged := p.settings.Source != next.Source || !equalStringSlice(p.settings.CustomQuotes, next.CustomQuotes)
	p.settings = next
	p.settingsLoaded = true
	if sourceChanged {
		p.offset = 0
	}
	p.syncDayLocked()
	p.draft = &savedDraft
	p.mu.Unlock()

	p.publishWelcomeLine(h)
	p.publishNativeSettings(h)
	toastType := "success"
	if savedDraft.FeedbackTone == uischema.ToneWarning {
		toastType = "warning"
	}
	p.notifyHost(ctx, h, savedDraft.FeedbackMessage, toastType)
}

func (p *Plugin) setSaveError(h *pluginsdk.Host, draft SettingsFormDraft, msg string) {
	draft.FeedbackTone = uischema.ToneDanger
	draft.FeedbackMessage = msg
	p.mu.Lock()
	p.draft = &draft
	p.mu.Unlock()
	p.publishNativeSettings(h)
}

func extractDraft(base quotes.Settings, values map[string]json.RawMessage) SettingsFormDraft {
	d := DraftFromSettings(base)
	if raw, ok := values[ControlEnabled]; ok {
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			d.Enabled = b
		}
	}
	if raw, ok := values[ControlSource]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			d.Source = quotes.NormalizeSource(s)
		}
	}
	if raw, ok := values[ControlCustomQuotes]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			d.CustomQuotesText = s
		}
	}
	return d
}

func (p *Plugin) publishWelcomeLine(h *pluginsdk.Host) {
	if h == nil {
		return
	}
	p.mu.Lock()
	p.syncDayLocked()
	sel := quotes.Pick(h.Locale(), p.settings, p.clock(), p.offset)
	enabled := p.settings.Enabled
	p.welcomeRev++
	rev := p.welcomeRev
	p.mu.Unlock()

	doc := BuildWelcomeLineDocument(enabled, sel.Text)
	if err := publishDocument(h, WelcomeLineID, string(uischema.SlotWelcomeLine), rev, doc); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] publish welcome_line failed: %v\n", PluginID, err)
	}
}

func (p *Plugin) publishNativeSettings(h *pluginsdk.Host) {
	if h == nil {
		return
	}
	p.mu.Lock()
	p.syncDayLocked()
	sel := quotes.Pick(h.Locale(), p.settings, p.clock(), p.offset)
	form := DraftFromSettings(p.settings)
	if p.draft != nil {
		form = *p.draft
	}
	snap := SettingsSnapshot{
		Locale:    h.Locale(),
		Settings:  p.settings,
		Selection: sel,
		Offset:    p.offset,
		Form:      form,
	}
	p.settingsRev++
	rev := p.settingsRev
	p.mu.Unlock()

	doc := BuildNativeSettingsDocument(snap)
	if err := publishDocument(h, NativeSettingsID, string(uischema.SlotNativeSettings), rev, doc); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] publish native_settings failed: %v\n", PluginID, err)
	}
}

func publishDocument(h *pluginsdk.Host, surfaceID, slotID string, rev uint64, doc uischema.Document) error {
	if err := doc.Validate(); err != nil {
		return fmt.Errorf("validate ui document %s: %w", doc.ID, err)
	}
	rawDoc, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return h.PublishUI(context.Background(), pluginapi.UIPublishBody{
		SurfaceID: surfaceID,
		SlotID:    slotID,
		Revision:  rev,
		Document:  rawDoc,
	})
}

func (p *Plugin) notifyHost(ctx context.Context, h *pluginsdk.Host, message, toastType string) {
	if h == nil || strings.TrimSpace(message) == "" {
		return
	}
	if err := h.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionNotify,
		Payload: map[string]any{"message": message, "type": toastType},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "[%s] host notify skipped: %v\n", PluginID, err)
	}
}

func equalStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
