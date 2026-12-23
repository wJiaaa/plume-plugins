// plugin.go 装配 com.plumeai.chatgpt 的 pluginsdk.Server，
// 编排 provider.list/save/remove/failed/token 契约、native_settings 交互、单飞模型同步与可取消异步 OAuth 授权流程。
package chatgpt

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk"
	"github.com/wJiaaa/plume/pkg/uischema"
)

const (
	// defaultAuthTimeout 对齐官方 DevKit 的 10 分钟浏览器授权超时，覆盖企业 SSO 与双因素认证耗时。
	defaultAuthTimeout       = 10 * time.Minute
	defaultSyncModelsTimeout = 15 * time.Second
	defaultDisconnectTimeout = 25 * time.Second
	defaultPublishTimeout    = 10 * time.Second
)

// Options 配置 ChatGPT 订阅插件的可选端点、HTTP 客户端、存储、浏览器回调与时钟（留空走运行期默认实现）。
type Options struct {
	IssuerURL   string
	APIBaseURL  string
	HTTPClient  *http.Client
	Store       SecretStore
	OpenBrowser func(ctx context.Context, authURL string) error
	NowFn       func() time.Time
	AuthTimeout time.Duration
}

type modelSyncFlight struct {
	authGen uint64
	done    chan struct{}
	count   int
	err     error
}

// Plugin 是 com.plumeai.chatgpt 独立原生插件的主控制器。
type Plugin struct {
	server              *pluginsdk.Server
	oauth               *OAuthManager
	apiBaseURL          string
	autoSyncModels      bool
	hasCustomStore      bool
	openBrowserOverride func(ctx context.Context, authURL string) error
	authTimeout         time.Duration

	mu              sync.Mutex
	host            *pluginsdk.Host
	settingsRev     uint64
	busyOp          busyOpKind
	opEpoch         uint64
	authCancel      context.CancelFunc
	lastErr         string
	errOp           errOpKind
	cachedState     AuthState
	cachedConnected bool

	syncMu       sync.Mutex
	syncCancel   context.CancelFunc
	syncInflight *modelSyncFlight
}

// New 构造并装配 com.plumeai.chatgpt 插件服务端实例。
func New(opts Options) (*Plugin, error) {
	timeout := opts.AuthTimeout
	if timeout <= 0 {
		timeout = defaultAuthTimeout
	}
	apiBase := strings.TrimSpace(opts.APIBaseURL)
	autoSync := true
	if apiBase == "" {
		apiBase = ChatGPTBaseURL
		// 测试覆盖了自定义 IssuerURL 但未提供 APIBaseURL 时禁止向公网 api.openai.com 发起自动探测。
		if iss := strings.TrimSpace(opts.IssuerURL); iss != "" && strings.TrimRight(iss, "/") != defaultChatGPTIssuer {
			autoSync = false
		}
	}
	srv := pluginsdk.New(pluginapi.Identity{
		ID:      PluginID,
		Version: PluginVersion,
		API:     pluginapi.VersionRange{Major: 2, MinMinor: 11, MaxMinor: 11},
	})
	p := &Plugin{
		server:              srv,
		apiBaseURL:          apiBase,
		autoSyncModels:      autoSync,
		hasCustomStore:      opts.Store != nil,
		openBrowserOverride: opts.OpenBrowser,
		authTimeout:         timeout,
	}
	p.oauth = NewOAuthManager(OAuthConfig{
		IssuerURL:      opts.IssuerURL,
		HTTPClient:     opts.HTTPClient,
		Store:          opts.Store,
		OpenBrowser:    opts.OpenBrowser,
		Now:            opts.NowFn,
		OnAutoPaused:   p.handleAutoPaused,
		OnStateChanged: p.handleStateChanged,
	})
	if err := p.registerHandlers(); err != nil {
		return nil, err
	}
	return p, nil
}

// Server 返回底层 pluginsdk.Server 供 main 或 plugintest 启动。
func (p *Plugin) Server() *pluginsdk.Server { return p.server }

// OAuth 返回底层 OAuth 管理器供单元测试验证状态机行为。
func (p *Plugin) OAuth() *OAuthManager { return p.oauth }

func (p *Plugin) registerHandlers() error {
	if err := p.server.OnStarted(p.handleStarted); err != nil {
		return err
	}
	if err := p.server.OnUIMount(p.handleUIMount); err != nil {
		return err
	}
	if err := p.server.OnLocaleChanged(p.handleLocaleChanged); err != nil {
		return err
	}
	if err := p.server.OnUIAction(p.handleUIAction); err != nil {
		return err
	}
	return p.server.OnProvider(pluginsdk.ProviderHandlers{
		List:   p.handleProviderList,
		Save:   p.handleProviderSave,
		Remove: p.handleProviderRemove,
		Failed: p.handleProviderFailed,
		Token:  p.handleProviderToken,
	})
}

func (p *Plugin) ensureHost(host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	firstBind := p.host == nil
	p.host = host
	p.mu.Unlock()
	if firstBind && !p.hasCustomStore {
		p.oauth.SetStore(newHostSecretStore(host))
	}
}

func (p *Plugin) handleStarted(ctx context.Context, host *pluginsdk.Host) {
	p.ensureHost(host)
	st, _, _ := p.refreshSnapshot(ctx)
	p.publishSettings(ctx, host)
	if st.IsUsable() {
		_ = host.NotifyProviderChanged(ctx, "startup")
	}
}

func (p *Plugin) handleUIMount(ctx context.Context, _ pluginapi.UIMountRequest, host *pluginsdk.Host) error {
	p.ensureHost(host)
	_, _, _ = p.refreshSnapshot(ctx)
	p.publishSettings(ctx, host)
	return nil
}

func (p *Plugin) handleLocaleChanged(ctx context.Context, _ string, host *pluginsdk.Host) error {
	p.ensureHost(host)
	p.publishSettings(ctx, host)
	return nil
}

func (p *Plugin) handleProviderList(ctx context.Context, host *pluginsdk.Host) ([]pluginapi.ProviderInfo, error) {
	p.ensureHost(host)
	st, _, err := p.refreshSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if !st.IsUsable() {
		return []pluginapi.ProviderInfo{}, nil
	}
	models := effectiveModels(st)
	modelIDs := make([]string, 0, len(models))
	for _, mdl := range models {
		if mid := strings.TrimSpace(mdl.ModelID); mid != "" {
			modelIDs = append(modelIDs, mid)
		}
	}
	enabled := st.Enabled
	rawCfg, err := json.Marshal(providerConfigMeta{
		API:                APIOpenAIResponses,
		Route:              RouteChatGPTPlan,
		Enabled:            &enabled,
		ReadOnlyConnection: true,
		HasKey:             st.AccessToken != "" || st.RefreshToken != "" || st.PendingRefresh != nil,
		Models:             models,
	})
	if err != nil {
		return nil, pluginapi.NewError(pluginapi.CodeHandlerError, "failed to encode chatgpt provider config")
	}
	return []pluginapi.ProviderInfo{{
		ID:      ProviderID,
		Name:    cmp.Or(strings.TrimSpace(st.Name), "ChatGPT"),
		Kind:    APIOpenAIResponses,
		BaseURL: ChatGPTBaseURL,
		Models:  modelIDs,
		Config:  rawCfg,
	}}, nil
}

func (p *Plugin) handleProviderSave(ctx context.Context, req pluginapi.ProviderSaveRequest, host *pluginsdk.Host) error {
	p.ensureHost(host)
	info := req.Provider
	if strings.TrimSpace(info.ID) != ProviderID {
		return pluginapi.NewError(pluginapi.CodeNotFound, fmt.Sprintf("unknown provider %q", info.ID))
	}

	var meta providerConfigMeta
	if trimmed := bytes.TrimSpace(info.Config); len(trimmed) > 0 && trimmed[0] == '{' {
		if err := json.Unmarshal(trimmed, &meta); err != nil {
			return pluginapi.NewError(pluginapi.CodeInvalidArgument, "invalid provider config json")
		}
	}

	if u := strings.TrimRight(strings.TrimSpace(info.BaseURL), "/"); u != "" && !isExactChatGPTBaseURL(u) {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, ErrReadOnlyConnection.Error())
	}
	if api := strings.TrimSpace(meta.API); api != "" && api != APIOpenAIResponses {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, ErrReadOnlyConnection.Error())
	}
	if kind := strings.TrimSpace(info.Kind); kind != "" && kind != APIOpenAIResponses && kind != RouteChatGPTPlan {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, ErrReadOnlyConnection.Error())
	}
	if route := strings.TrimSpace(meta.Route); route != "" && route != RouteChatGPTPlan {
		return pluginapi.NewError(pluginapi.CodeInvalidArgument, ErrReadOnlyConnection.Error())
	}

	name := cmp.Or(strings.TrimSpace(info.Name), "ChatGPT")
	enabled := true
	if meta.Enabled != nil {
		enabled = *meta.Enabled
	}
	models := normalizeSavedModels(meta.Models, info.Models)

	_, err := p.oauth.UpdateMetadata(ctx, func(st *AuthState) bool {
		st.Name = name
		st.Enabled = enabled
		st.Models = models
		st.ModelsInitialized = true
		return true
	})
	if err != nil {
		if errors.Is(err, ErrOAuthInvalidToken) {
			return pluginapi.NewError(pluginapi.CodePermissionDenied, err.Error())
		}
		return err
	}
	_, _, _ = p.refreshSnapshot(ctx)
	p.publishSettings(ctx, host)
	return nil
}

func (p *Plugin) handleProviderRemove(ctx context.Context, req pluginapi.ProviderRemoveRequest, host *pluginsdk.Host) error {
	p.ensureHost(host)
	if strings.TrimSpace(req.ProviderID) != ProviderID {
		return pluginapi.NewError(pluginapi.CodeNotFound, fmt.Sprintf("unknown provider %q", req.ProviderID))
	}
	// 先取消在途授权与模型同步并推进操作世代，避免后台异步任务在断开完成后覆盖最新状态。
	p.cancelBackgroundOps()
	err := p.oauth.RevokeAndClear(ctx)
	if err != nil && !errors.Is(err, ErrRevocationUnconfirmed) {
		return err
	}
	p.mu.Lock()
	p.busyOp = busyNone
	p.lastErr = ""
	p.errOp = errNone
	p.mu.Unlock()

	pubCtx, pubCancel := context.WithTimeout(context.Background(), defaultPublishTimeout)
	defer pubCancel()
	_, _, _ = p.refreshSnapshot(pubCtx)
	p.publishSettings(pubCtx, host)
	_ = host.NotifyProviderChanged(pubCtx, "removed")
	if errors.Is(err, ErrRevocationUnconfirmed) {
		p.notify(pubCtx, host, messagesFor(host.Locale()).toastRevokeUnconfirmed, "", "warning")
	}
	return nil
}

func (p *Plugin) handleProviderFailed(ctx context.Context, req pluginapi.ProviderFailedRequest, host *pluginsdk.Host) error {
	p.ensureHost(host)
	if strings.TrimSpace(req.ProviderID) != ProviderID {
		return nil
	}
	if !shouldPauseOnFailureCode(req.Code) {
		return nil
	}
	changed, err := p.oauth.UpdateMetadata(ctx, func(st *AuthState) bool {
		if !st.Enabled {
			return false
		}
		st.Enabled = false
		return true
	})
	if err != nil {
		if errors.Is(err, ErrOAuthInvalidToken) {
			return nil
		}
		return err
	}
	if changed {
		pubCtx, pubCancel := context.WithTimeout(context.Background(), defaultPublishTimeout)
		defer pubCancel()
		_, _, _ = p.refreshSnapshot(pubCtx)
		p.publishSettings(pubCtx, host)
		_ = host.NotifyProviderChanged(pubCtx, "paused")
		p.notify(pubCtx, host, messagesFor(host.Locale()).toastPaused, "", "warning")
	}
	return nil
}

func (p *Plugin) handleProviderToken(ctx context.Context, req pluginapi.ProviderTokenRequest, host *pluginsdk.Host) (pluginapi.ProviderTokenResponse, error) {
	p.ensureHost(host)
	if strings.TrimSpace(req.ProviderID) != ProviderID {
		return pluginapi.ProviderTokenResponse{}, pluginapi.NewError(pluginapi.CodeNotFound, fmt.Sprintf("unknown provider %q", req.ProviderID))
	}
	tok, exp, err := p.oauth.EnsureAccessToken(ctx)
	if err != nil {
		return pluginapi.ProviderTokenResponse{}, mapTokenError(err)
	}
	return pluginapi.ProviderTokenResponse{
		Token:     tok,
		ExpiresAt: exp,
	}, nil
}

func (p *Plugin) handleUIAction(ctx context.Context, req pluginapi.UIActionRequest, host *pluginsdk.Host) error {
	p.ensureHost(host)
	actionID := req.ActionID
	var values map[string]json.RawMessage
	gestureToken := ""
	if len(req.Payload) > 0 {
		if ev, err := pluginsdk.DecodeUIActionEvent(req); err == nil {
			if ev.ActionID != "" {
				actionID = ev.ActionID
			}
			values = ev.Values
			gestureToken = ev.GestureToken
		}
	}

	switch actionID {
	case "connect":
		return p.startAuthorize(ctx, host, gestureToken, AuthModeConnect, false)
	case "reconnect":
		return p.startAuthorize(ctx, host, gestureToken, AuthModeReconnect, false)
	case "enable_sharing":
		return p.startAuthorize(ctx, host, gestureToken, AuthModeReconnect, true)
	case "switch_account":
		return p.startAuthorize(ctx, host, gestureToken, AuthModeSwitchAccount, false)
	case "switch_workspace":
		return p.startAuthorize(ctx, host, gestureToken, AuthModeSwitchWorkspace, false)
	case "cancel_auth":
		p.cancelAuthorize()
		return nil
	case "sync_models":
		return p.startSyncModels(ctx, host)
	case "open_usage":
		return p.openExternal(ctx, host, ChatGPTUsageURL, gestureToken)
	case "disconnect":
		return p.startDisconnect(ctx, host)
	case "enabled":
		if on, ok := decodeBoolValue(values, "enabled"); ok {
			_, err := p.oauth.UpdateMetadata(ctx, func(st *AuthState) bool {
				if st.Enabled == on {
					return false
				}
				st.Enabled = on
				return true
			})
			if err != nil && !errors.Is(err, ErrOAuthInvalidToken) {
				return err
			}
			_, _, _ = p.refreshSnapshot(ctx)
			p.publishSettings(ctx, host)
			_ = host.NotifyProviderChanged(ctx, "toggled")
		}
	}
	return nil
}

func (p *Plugin) cancelAuthorize() {
	p.mu.Lock()
	var cancel context.CancelFunc
	if p.busyOp == busyAuthorizing {
		cancel = p.authCancel
	}
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *Plugin) cancelSync() {
	p.syncMu.Lock()
	cancel := p.syncCancel
	p.syncCancel = nil
	p.syncInflight = nil
	p.syncMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *Plugin) cancelBackgroundOps() {
	p.mu.Lock()
	p.opEpoch++
	authCancel := p.authCancel
	p.authCancel = nil
	p.mu.Unlock()
	if authCancel != nil {
		authCancel()
	}
	p.cancelSync()
}

func (p *Plugin) startAuthorize(ctx context.Context, host *pluginsdk.Host, gestureToken string, mode AuthMode, reconsent bool) error {
	if p.openBrowserOverride == nil && strings.TrimSpace(gestureToken) == "" {
		return pluginapi.NewError(pluginapi.CodePermissionDenied, "missing gesture token for browser authorization")
	}

	// 因为 ui.action 返回后宿主会立即取消当次请求 ctx，所以浏览器 OAuth 必须脱离请求取消信号并设定独立有界超时。
	bgBase := context.WithoutCancel(ctx)
	authCtx, cancel := context.WithTimeout(bgBase, p.authTimeout)

	p.mu.Lock()
	if p.busyOp != busyNone {
		p.mu.Unlock()
		cancel()
		p.notify(ctx, host, messagesFor(host.Locale()).toastBusy, "", "warning")
		return nil
	}
	p.opEpoch++
	myEpoch := p.opEpoch
	p.busyOp = busyAuthorizing
	p.authCancel = cancel
	p.lastErr = ""
	p.errOp = errNone
	p.mu.Unlock()

	p.publishSettings(ctx, host)

	go func() {
		defer cancel()

		st, err := p.oauth.AuthorizeWithOptions(authCtx, AuthorizeOptions{
			Mode:         mode,
			RotateHostID: mode == AuthModeSwitchWorkspace,
			Reconsent:    reconsent,
			OpenBrowser: func(callCtx context.Context, authURL string) error {
				return p.openExternal(callCtx, host, authURL, gestureToken)
			},
		})

		pubCtx, pubCancel := context.WithTimeout(context.Background(), defaultPublishTimeout)
		defer pubCancel()

		m := messagesFor(host.Locale())
		if err != nil {
			latestSt, latestConn, _ := p.oauth.Load(pubCtx)
			cancelled := errors.Is(err, context.Canceled)
			p.mu.Lock()
			if p.opEpoch != myEpoch {
				p.mu.Unlock()
				return
			}
			p.busyOp = busyNone
			p.authCancel = nil
			if cancelled {
				p.lastErr = ""
				p.errOp = errNone
			} else {
				p.lastErr = err.Error()
				p.errOp = errAuth
			}
			p.cachedState = latestSt
			p.cachedConnected = latestConn
			p.mu.Unlock()

			p.publishSettings(pubCtx, host)
			if cancelled {
				p.notify(pubCtx, host, m.toastAuthCancelled, "", "info")
			} else {
				p.notify(pubCtx, host, m.toastAuthFailed, truncateRunes(err.Error(), 200), "error")
			}
			return
		}

		p.mu.Lock()
		if p.opEpoch != myEpoch {
			p.mu.Unlock()
			return
		}
		p.busyOp = busyNone
		p.authCancel = nil
		p.lastErr = ""
		p.errOp = errNone
		p.cachedState = st
		p.cachedConnected = st.IsConnected()
		p.mu.Unlock()

		// 授权完成后中止任何旧账号在途的模型同步，再为当前连接启动新同步。
		p.cancelSync()

		p.publishSettings(pubCtx, host)
		_ = host.NotifyProviderChanged(pubCtx, "authorized")
		if !st.HasSharingScope() {
			p.notify(pubCtx, host, m.toastSharingOff, formatAccountLabel(st), "warning")
			if st.RevokeUnconfirmed {
				p.notify(pubCtx, host, m.toastSwitchRevokeUnconfirmed, "", "warning")
			}
			return
		}
		if st.RevokeUnconfirmed {
			p.notify(pubCtx, host, m.toastSwitchRevokeUnconfirmed, formatAccountLabel(st), "warning")
		} else {
			p.notify(pubCtx, host, m.toastConnected, formatAccountLabel(st), "success")
		}

		if p.autoSyncModels {
			go p.syncModelsBestEffort(host)
		}
	}()
	return nil
}

func (p *Plugin) syncModelsBestEffort(host *pluginsdk.Host) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultSyncModelsTimeout)
	defer cancel()
	_, err := p.syncModelsNow(ctx, host)
	if err != nil {
		// 登录后自动同步失败仅保留现有/默认模型列表，不干扰已完成的授权体验。
		return
	}
}

func (p *Plugin) startSyncModels(ctx context.Context, host *pluginsdk.Host) error {
	p.mu.Lock()
	if p.busyOp != busyNone {
		p.mu.Unlock()
		p.notify(ctx, host, messagesFor(host.Locale()).toastBusy, "", "warning")
		return nil
	}
	p.opEpoch++
	myEpoch := p.opEpoch
	p.busyOp = busySyncingModels
	p.lastErr = ""
	p.errOp = errNone
	p.mu.Unlock()

	p.publishSettings(ctx, host)

	bgBase := context.WithoutCancel(ctx)
	go func() {
		opCtx, cancel := context.WithTimeout(bgBase, defaultSyncModelsTimeout)
		defer cancel()

		count, err := p.syncModelsNow(opCtx, host)

		// 收尾读库、推送设置页与通知必须使用独立 pubCtx，避免 opCtx 刚超时时无法退出忙碌态。
		pubCtx, pubCancel := context.WithTimeout(context.Background(), defaultPublishTimeout)
		defer pubCancel()
		latestSt, latestConn, _ := p.oauth.Load(pubCtx)

		p.mu.Lock()
		if p.opEpoch != myEpoch {
			p.mu.Unlock()
			return
		}
		p.busyOp = busyNone
		if err != nil {
			p.lastErr = err.Error()
			p.errOp = errSync
		} else {
			p.lastErr = ""
			p.errOp = errNone
		}
		p.cachedState = latestSt
		p.cachedConnected = latestConn
		p.mu.Unlock()

		p.publishSettings(pubCtx, host)
		m := messagesFor(host.Locale())
		if err != nil {
			p.notify(pubCtx, host, m.toastModelsSyncFailed, truncateRunes(err.Error(), 200), "error")
			return
		}
		p.notify(pubCtx, host, m.modelsSyncedToast(count), "", "success")
	}()
	return nil
}

// syncModelsNow 对同一连接世代执行单飞模型同步，并通过 UpdateModelsIfGen 围栏防止换号或断开后旧目录回写。
func (p *Plugin) syncModelsNow(ctx context.Context, host *pluginsdk.Host) (int, error) {
	startGen := p.oauth.AuthGen()

	p.syncMu.Lock()
	if f := p.syncInflight; f != nil && f.authGen == startGen {
		p.syncMu.Unlock()
		select {
		case <-f.done:
			return f.count, f.err
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if p.syncCancel != nil {
		p.syncCancel()
	}
	flightCtx, flightCancel := context.WithTimeout(context.Background(), defaultSyncModelsTimeout)
	flight := &modelSyncFlight{
		authGen: startGen,
		done:    make(chan struct{}),
	}
	p.syncCancel = flightCancel
	p.syncInflight = flight
	p.syncMu.Unlock()

	go func() {
		defer func() {
			flightCancel()
			p.syncMu.Lock()
			if p.syncInflight == flight {
				p.syncInflight = nil
				p.syncCancel = nil
			}
			p.syncMu.Unlock()
			close(flight.done)
		}()

		flight.count, flight.err = p.runModelSync(flightCtx, host, startGen)
	}()

	select {
	case <-flight.done:
		return flight.count, flight.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (p *Plugin) runModelSync(ctx context.Context, host *pluginsdk.Host, startGen uint64) (int, error) {
	tok, _, err := p.oauth.EnsureAccessToken(ctx)
	if err != nil {
		return 0, err
	}
	if p.oauth.AuthGen() != startGen {
		return 0, context.Canceled
	}
	discovered, err := FetchModels(ctx, p.oauth.HTTPClient(), p.apiBaseURL, tok)
	if err != nil {
		return 0, err
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}

	var mergedCount int
	updated, err := p.oauth.UpdateModelsIfGen(ctx, startGen, func(st *AuthState) bool {
		merged := MergeDiscoveredModels(st.Models, discovered)
		mergedCount = len(merged)
		st.Models = merged
		st.ModelsInitialized = true
		return true
	})
	if err != nil {
		return 0, err
	}
	if !updated {
		return 0, context.Canceled
	}

	pubCtx, pubCancel := context.WithTimeout(context.Background(), defaultPublishTimeout)
	defer pubCancel()
	_, _, _ = p.refreshSnapshot(pubCtx)
	p.publishSettings(pubCtx, host)
	if host != nil {
		_ = host.NotifyProviderChanged(pubCtx, "models_synced")
	}
	return mergedCount, nil
}

func (p *Plugin) startDisconnect(ctx context.Context, host *pluginsdk.Host) error {
	p.mu.Lock()
	if p.busyOp != busyNone {
		p.mu.Unlock()
		p.notify(ctx, host, messagesFor(host.Locale()).toastBusy, "", "warning")
		return nil
	}
	p.opEpoch++
	myEpoch := p.opEpoch
	p.busyOp = busyDisconnecting
	p.lastErr = ""
	p.errOp = errNone
	p.mu.Unlock()

	// 断开前中止在途模型同步，防止同步并发回写。
	p.cancelSync()
	p.publishSettings(ctx, host)

	bgBase := context.WithoutCancel(ctx)
	go func() {
		opCtx, cancel := context.WithTimeout(bgBase, defaultDisconnectTimeout)
		defer cancel()

		err := p.oauth.RevokeAndClear(opCtx)
		unconfirmed := errors.Is(err, ErrRevocationUnconfirmed)

		pubCtx, pubCancel := context.WithTimeout(context.Background(), defaultPublishTimeout)
		defer pubCancel()
		latestSt, latestConn, _ := p.oauth.Load(pubCtx)

		p.mu.Lock()
		if p.opEpoch != myEpoch {
			p.mu.Unlock()
			return
		}
		p.busyOp = busyNone
		if err != nil && !unconfirmed {
			p.lastErr = err.Error()
			p.errOp = errDisconnect
		} else {
			p.lastErr = ""
			p.errOp = errNone
		}
		p.cachedState = latestSt
		p.cachedConnected = latestConn
		p.mu.Unlock()

		p.publishSettings(pubCtx, host)
		if err == nil || unconfirmed {
			_ = host.NotifyProviderChanged(pubCtx, "disconnected")
		}

		m := messagesFor(host.Locale())
		switch {
		case unconfirmed:
			p.notify(pubCtx, host, m.toastRevokeUnconfirmed, "", "warning")
		case err != nil:
			p.notify(pubCtx, host, m.toastDisconnectFailed, truncateRunes(err.Error(), 200), "error")
		default:
			p.notify(pubCtx, host, m.toastDisconnected, "", "info")
		}
	}()
	return nil
}

func (p *Plugin) handleAutoPaused(_ context.Context) {
	p.mu.Lock()
	host := p.host
	p.mu.Unlock()
	if host == nil {
		return
	}
	pubCtx, pubCancel := context.WithTimeout(context.Background(), defaultPublishTimeout)
	defer pubCancel()
	_, _, _ = p.refreshSnapshot(pubCtx)
	p.publishSettings(pubCtx, host)
	_ = host.NotifyProviderChanged(pubCtx, "auth_expired")
	p.notify(pubCtx, host, messagesFor(host.Locale()).toastPaused, "", "warning")
}

func (p *Plugin) handleStateChanged(_ context.Context, reason string) {
	p.mu.Lock()
	host := p.host
	p.mu.Unlock()
	if host == nil {
		return
	}
	pubCtx, pubCancel := context.WithTimeout(context.Background(), defaultPublishTimeout)
	defer pubCancel()
	_, _, _ = p.refreshSnapshot(pubCtx)
	p.publishSettings(pubCtx, host)
	_ = host.NotifyProviderChanged(pubCtx, cmp.Or(strings.TrimSpace(reason), "refreshed"))
}

func (p *Plugin) openExternal(ctx context.Context, host *pluginsdk.Host, targetURL, gestureToken string) error {
	if p.openBrowserOverride != nil {
		return p.openBrowserOverride(ctx, targetURL)
	}
	return host.HostAction(ctx, uischema.HostAction{
		Kind:         uischema.HostActionOpenExternal,
		Target:       targetURL,
		GestureToken: gestureToken,
	})
}

func (p *Plugin) refreshSnapshot(ctx context.Context) (AuthState, bool, error) {
	st, connected, err := p.oauth.Load(ctx)
	if err != nil {
		return AuthState{}, false, err
	}
	p.mu.Lock()
	p.cachedState = st
	p.cachedConnected = connected
	p.mu.Unlock()
	return st, connected, nil
}

func (p *Plugin) publishSettings(ctx context.Context, host *pluginsdk.Host) {
	if host == nil {
		return
	}
	p.mu.Lock()
	p.settingsRev++
	rev := p.settingsRev
	view := SettingsViewState{
		State:     p.cachedState,
		Connected: p.cachedConnected,
		BusyOp:    p.busyOp,
		LastErr:   p.lastErr,
		ErrOp:     p.errOp,
	}
	p.mu.Unlock()

	doc := BuildSettingsDocument(host.Locale(), view)
	if err := doc.Validate(); err != nil {
		return
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return
	}
	_ = host.PublishUI(ctx, pluginapi.UIPublishBody{
		SurfaceID: doc.ID,
		SlotID:    string(doc.Slot),
		Revision:  rev,
		Document:  raw,
	})
}

func (p *Plugin) notify(ctx context.Context, host *pluginsdk.Host, title, body, level string) {
	if host == nil {
		return
	}
	payload := map[string]any{"title": title, "level": level}
	if strings.TrimSpace(body) != "" {
		payload["body"] = body
	}
	_ = host.HostAction(ctx, uischema.HostAction{
		Kind:    uischema.HostActionNotify,
		Payload: payload,
	})
}

func normalizeSavedModels(detailed []ProviderModel, ids []string) []ProviderModel {
	out := make([]ProviderModel, 0, len(detailed)+len(ids))
	seen := make(map[string]struct{}, len(detailed)+len(ids))
	add := func(m ProviderModel) {
		mid := strings.TrimSpace(m.ModelID)
		if mid == "" {
			return
		}
		if _, dup := seen[mid]; dup {
			return
		}
		seen[mid] = struct{}{}
		m.ModelID = mid
		m.Name = cmp.Or(strings.TrimSpace(m.Name), mid)
		m.Pricing = ZeroPricing()
		m.CustomSpecs = true
		out = append(out, m)
	}
	for _, m := range detailed {
		add(m)
	}
	for _, rawID := range ids {
		add(ProviderModel{ModelID: rawID})
	}
	return out
}

func shouldPauseOnFailureCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case failureCodeUsageLimit, failureCodeNotEligible,
		"subscription_sharing_usage_limit_exceeded",
		"subscription_sharing_user_not_eligible",
		"subscription_sharing_v2_user_not_eligible",
		"subscription_sharing_v2_client_not_enabled":
		return true
	default:
		return false
	}
}

func mapTokenError(err error) error {
	if errors.Is(err, ErrIdentityVerifyUnavailable) || errors.Is(err, ErrRefreshNotReady) {
		return pluginapi.NewError(pluginapi.CodeBusy, err.Error())
	}
	var statusErr interface{ HTTPStatusCode() int }
	if errors.As(err, &statusErr) {
		code := statusErr.HTTPStatusCode()
		if code == http.StatusTooManyRequests || code >= 500 {
			return pluginapi.NewError(pluginapi.CodeBusy, err.Error())
		}
	}
	if errors.Is(err, ErrOAuthInvalidToken) || errors.Is(err, ErrSharingDisabled) || errors.Is(err, ErrAccountMismatch) {
		return pluginapi.NewError(pluginapi.CodePermissionDenied, err.Error())
	}
	return pluginapi.NewError(pluginapi.CodeHandlerError, err.Error())
}

func decodeBoolValue(vals map[string]json.RawMessage, key string) (bool, bool) {
	raw, ok := vals[key]
	if !ok || len(raw) == 0 {
		return false, false
	}
	var out bool
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, false
	}
	return out, true
}
