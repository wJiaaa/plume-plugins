// ui_rpc.go 实现供外部 TSX 面板与设置页调用的 ui.rpc 接口（状态查询、上下换句、今日复位、收藏夹、快捷新增与偏好保存）。
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/wJiaaa/plume-plugins/plugins/com.plumeai.daily-quote/internal/quotes"
	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
)

// QuoteStateSnapshot 是每次 ui.rpc 返回给 TSX 界面的完整状态快照。
type QuoteStateSnapshot struct {
	Enabled          bool     `json:"enabled"`
	Source           string   `json:"source"`
	CustomQuotes     []string `json:"customQuotes"`
	CustomQuotesText string   `json:"customQuotesText"`
	Favorites        []string `json:"favorites"`
	Text             string   `json:"text"`
	DayKey           string   `json:"dayKey"`
	Index            int      `json:"index"`
	Total            int      `json:"total"`
	Offset           int      `json:"offset"`
	UsingFallback    bool     `json:"usingFallback"`
	IsFavorite       bool     `json:"isFavorite"`
	Locale           string   `json:"locale"`
}

func (p *Plugin) handleUIRPC(ctx context.Context, req pluginapi.UIRPCRequest, h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	p.bindHostAndWatcher(h)
	p.ensureSettingsLoaded(ctx, h)

	switch strings.TrimSpace(req.Method) {
	case "quote.state":
		return encodeRPCResult(p.snapshot(h))
	case "quote.next":
		return p.rpcStepQuote(h, 1)
	case "quote.prev":
		return p.rpcStepQuote(h, -1)
	case "quote.reset":
		return p.rpcResetToday(h)
	case "quote.toggleFavorite":
		return p.rpcToggleFavorite(ctx, h, req.Args)
	case "quote.addCustom":
		return p.rpcAddCustom(ctx, h, req.Args)
	case "quote.saveSettings":
		return p.rpcSaveSettings(ctx, h, req.Args)
	default:
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeUnsupported, "unsupported ui.rpc method: "+req.Method)
	}
}

func (p *Plugin) snapshot(h *pluginsdk.Host) QuoteStateSnapshot {
	locale := "zh-Hans"
	if h != nil && strings.TrimSpace(h.Locale()) != "" {
		locale = strings.TrimSpace(h.Locale())
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	p.syncDayLocked()
	sel := quotes.Pick(locale, p.settings, p.clock(), p.offset)
	customCopy := make([]string, len(p.settings.CustomQuotes))
	copy(customCopy, p.settings.CustomQuotes)
	favCopy := make([]string, len(p.favorites))
	copy(favCopy, p.favorites)
	return QuoteStateSnapshot{
		Enabled:          p.settings.Enabled,
		Source:           string(quotes.NormalizeSource(string(p.settings.Source))),
		CustomQuotes:     customCopy,
		CustomQuotesText: quotes.FormatCustomQuotes(customCopy),
		Favorites:        favCopy,
		Text:             sel.Text,
		DayKey:           p.dayKey,
		Index:            sel.Index,
		Total:            sel.Total,
		Offset:           p.offset,
		UsingFallback:    sel.UsingFallback,
		IsFavorite:       slices.Contains(favCopy, sel.Text),
		Locale:           locale,
	}
}

func (p *Plugin) rpcStepQuote(h *pluginsdk.Host, delta int) (pluginapi.UIRPCResponse, error) {
	locale := "zh-Hans"
	if h != nil && strings.TrimSpace(h.Locale()) != "" {
		locale = strings.TrimSpace(h.Locale())
	}
	p.mu.Lock()
	p.syncDayLocked()
	cur := quotes.Pick(locale, p.settings, p.clock(), p.offset)
	if cur.Total > 1 {
		next := (p.offset + delta) % cur.Total
		if next < 0 {
			next += cur.Total
		}
		p.offset = next
	}
	wMounted := p.welcomeMounted
	p.mu.Unlock()

	if wMounted {
		p.publishWelcomeLine(h)
	}
	return encodeRPCResult(p.snapshot(h))
}

func (p *Plugin) rpcResetToday(h *pluginsdk.Host) (pluginapi.UIRPCResponse, error) {
	p.mu.Lock()
	p.syncDayLocked()
	p.offset = 0
	wMounted := p.welcomeMounted
	p.mu.Unlock()

	if wMounted {
		p.publishWelcomeLine(h)
	}
	return encodeRPCResult(p.snapshot(h))
}

func (p *Plugin) rpcToggleFavorite(ctx context.Context, h *pluginsdk.Host, rawArgs json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var args struct {
		Text string `json:"text"`
	}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args) // 缺省参数时默认切换当前语录收藏状态
	}

	snap := p.snapshot(h)
	target := quotes.SanitizeQuote(args.Text)
	if target == "" {
		target = snap.Text
	}
	if target == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "quote text is empty")
	}

	p.mu.Lock()
	nextFavs := make([]string, 0, len(p.favorites)+1)
	removed := false
	for _, f := range p.favorites {
		if f == target {
			removed = true
			continue
		}
		nextFavs = append(nextFavs, f)
	}
	if !removed {
		nextFavs = append([]string{target}, nextFavs...)
		if len(nextFavs) > maxFavorites {
			nextFavs = nextFavs[:maxFavorites]
		}
	}
	p.mu.Unlock()

	if h != nil {
		if err := h.Settings().Set(ctx, settingsKeyFavorites, nextFavs); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
	}

	p.mu.Lock()
	p.favorites = nextFavs
	p.mu.Unlock()
	return encodeRPCResult(p.snapshot(h))
}

func (p *Plugin) rpcAddCustom(ctx context.Context, h *pluginsdk.Host, rawArgs json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid addCustom args")
	}
	msg := messagesFor(localeOf(h))
	clean := quotes.SanitizeQuote(args.Text)
	if clean == "" {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, msg.errQuoteEmpty)
	}

	p.mu.Lock()
	next := p.settings
	nextCustom := append([]string(nil), p.settings.CustomQuotes...)
	p.mu.Unlock()

	if !slices.Contains(nextCustom, clean) {
		if len(nextCustom) >= quotes.MaxCustomQuotes {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, msg.errCustomTooMany)
		}
		nextCustom = append([]string{clean}, nextCustom...)
	}
	next.CustomQuotes = nextCustom
	if next.Source == quotes.SourceBuiltin {
		next.Source = quotes.SourceMixed
	}

	if h != nil {
		sc := h.Settings()
		if err := sc.Set(ctx, settingsKeySource, string(next.Source)); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		if err := sc.Set(ctx, settingsKeyCustomQuotes, next.CustomQuotes); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
	}

	p.mu.Lock()
	p.settings = next
	p.settingsLoaded = true
	p.offset = 0
	wMounted := p.welcomeMounted
	p.mu.Unlock()

	if wMounted {
		p.publishWelcomeLine(h)
	}
	return encodeRPCResult(p.snapshot(h))
}

func (p *Plugin) rpcSaveSettings(ctx context.Context, h *pluginsdk.Host, rawArgs json.RawMessage) (pluginapi.UIRPCResponse, error) {
	var args struct {
		Enabled          bool   `json:"enabled"`
		Source           string `json:"source"`
		CustomQuotesText string `json:"customQuotesText"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid saveSettings args")
	}

	msg := messagesFor(localeOf(h))
	parsedCustom, err := quotes.ParseCustomQuotes(args.CustomQuotesText)
	if err != nil {
		switch {
		case errors.Is(err, quotes.ErrCustomInputTooLong):
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, msg.errCustomTooLong)
		case errors.Is(err, quotes.ErrCustomQuotesTooMany):
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, msg.errCustomTooMany)
		default:
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidArgument, err.Error())
		}
	}

	next := quotes.Settings{
		Enabled:      args.Enabled,
		Source:       quotes.NormalizeSource(args.Source),
		CustomQuotes: parsedCustom,
	}
	if h != nil {
		sc := h.Settings()
		if err := sc.Set(ctx, settingsKeyEnabled, next.Enabled); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		if err := sc.Set(ctx, settingsKeySource, string(next.Source)); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
		if err := sc.Set(ctx, settingsKeyCustomQuotes, next.CustomQuotes); err != nil {
			return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
		}
	}

	p.mu.Lock()
	sourceChanged := p.settings.Source != next.Source || !slices.Equal(p.settings.CustomQuotes, next.CustomQuotes)
	p.settings = next
	p.settingsLoaded = true
	if sourceChanged {
		p.offset = 0
	}
	p.syncDayLocked()
	wMounted := p.welcomeMounted
	p.mu.Unlock()

	if wMounted {
		p.publishWelcomeLine(h)
	}
	return encodeRPCResult(p.snapshot(h))
}

func localeOf(h *pluginsdk.Host) string {
	if h != nil && strings.TrimSpace(h.Locale()) != "" {
		return strings.TrimSpace(h.Locale())
	}
	return "zh-Hans"
}

func encodeRPCResult(v any) (pluginapi.UIRPCResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return pluginapi.UIRPCResponse{}, pluginapi.NewError(pluginapi.CodeInvalidResult, err.Error())
	}
	return pluginapi.UIRPCResponse{Result: raw}, nil
}
