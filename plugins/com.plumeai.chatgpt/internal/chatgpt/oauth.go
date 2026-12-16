// oauth.go 实现 ChatGPT 订阅 OAuth 2.0 + DCR + PKCE S256 授权、回调安全防护、nonce/scope 校验、
// Discovery 单飞缓存、状态世代互斥、加密检查点断点恢复与先落盘后吊销换号流程。
package chatgpt

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	callbackCleanupScript = `history.replaceState(null, "", "/auth/complete");`
	revokeAttemptTimeout  = 10 * time.Second
)

// OAuthConfig 配置 ChatGPT 订阅 OAuth 通道的端点、客户端、存储与生命周期回调钩子。
type OAuthConfig struct {
	IssuerURL      string
	HTTPClient     *http.Client
	Store          SecretStore
	OpenBrowser    func(ctx context.Context, authURL string) error
	Now            func() time.Time
	OnAutoPaused   func(ctx context.Context)
	OnStateChanged func(ctx context.Context, reason string)
}

type refreshFlight struct {
	done      chan struct{}
	tok       string
	expiresAt int64
	err       error
}

type discoveryFlight struct {
	done chan struct{}
	doc  oidcDiscovery
	err  error
}

// OAuthManager 负责 ChatGPT 订阅 OAuth 的完整生命周期、单飞刷新与加密状态持久化。
type OAuthManager struct {
	cfg   OAuthConfig
	store SecretStore

	stateMu sync.Mutex
	authGen uint64

	refreshMu sync.Mutex
	inflight  *refreshFlight

	discMu       sync.Mutex
	discCached   *oidcDiscovery
	discInflight *discoveryFlight
}

type oauthHTTPStatusError struct {
	status       int
	label        string
	code         string
	invalidToken bool
}

func (e *oauthHTTPStatusError) Error() string {
	label := e.label
	if label == "" {
		label = "token"
	}
	if !e.invalidToken {
		if e.code != "" {
			return fmt.Sprintf("oauth %s HTTP %d (%s)", label, e.status, e.code)
		}
		return fmt.Sprintf("oauth %s HTTP %d", label, e.status)
	}
	if e.code != "" {
		return fmt.Sprintf("%v: %s HTTP %d (%s)", ErrOAuthInvalidToken, label, e.status, e.code)
	}
	return fmt.Sprintf("%v: %s HTTP %d", ErrOAuthInvalidToken, label, e.status)
}

func (e *oauthHTTPStatusError) Unwrap() error {
	if !e.invalidToken {
		return nil
	}
	return ErrOAuthInvalidToken
}

func (e *oauthHTTPStatusError) HTTPStatusCode() int {
	return e.status
}

type oauthTokenResponse struct {
	AccessToken       string          `json:"access_token"`
	RefreshToken      string          `json:"refresh_token"`
	IDToken           string          `json:"id_token"`
	TokenType         string          `json:"token_type"`
	Scope             string          `json:"scope"`
	ExpiresIn         float64         `json:"expires_in"`
	ClientID          string          `json:"client_id"`
	EarliestRefreshAt json.RawMessage `json:"earliest_refresh_at"`
}

// NewOAuthManager 构造 ChatGPT OAuth 管理器，默认继承系统代理环境变量并禁止自动重定向。
func NewOAuthManager(cfg OAuthConfig) *OAuthManager {
	if strings.TrimSpace(cfg.IssuerURL) == "" {
		cfg.IssuerURL = defaultChatGPTIssuer
	}
	noRedirect := func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if cfg.HTTPClient == nil {
		// 默认客户端继承 HTTP_PROXY/HTTPS_PROXY 并禁止自动重定向，防止 POST 表单凭据被转发到第三方主机。
		tr := &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
		if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
			tr = base.Clone()
			tr.Proxy = http.ProxyFromEnvironment
		}
		cfg.HTTPClient = &http.Client{
			Timeout:       30 * time.Second,
			Transport:     tr,
			CheckRedirect: noRedirect,
		}
	} else if cfg.HTTPClient.CheckRedirect == nil {
		cloned := *cfg.HTTPClient
		cloned.CheckRedirect = noRedirect
		cfg.HTTPClient = &cloned
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &OAuthManager{
		cfg:   cfg,
		store: cfg.Store,
	}
}

// HTTPClient 返回配置好禁重定向与系统代理的 HTTP 客户端供同包模型发现复用。
func (m *OAuthManager) HTTPClient() *http.Client {
	return m.cfg.HTTPClient
}

// Authorize 执行完整的 DCR + PKCE S256 + 环回回调授权流程（默认复用既有 AgentHostID）。
func (m *OAuthManager) Authorize(ctx context.Context) (AuthState, error) {
	return m.AuthorizeWithOptions(ctx, AuthorizeOptions{})
}

type authPlan struct {
	mode            AuthMode
	requestClientID string
	reusedClientID  string
	hostID          string
	sendNameHint    bool
	loginHint       string
	promptConsent   bool
	requireSameSub  string
	rotateHostID    bool
}

func resolveAuthPlan(prev AuthState, prevConnected bool, opts AuthorizeOptions) authPlan {
	mode := opts.Mode
	if mode == "" {
		if opts.RotateHostID {
			mode = AuthModeSwitchWorkspace
		} else {
			mode = AuthModeConnect
		}
	}

	plan := authPlan{
		mode:          mode,
		hostID:        prev.AgentHostID,
		promptConsent: opts.Reconsent,
		rotateHostID:  opts.RotateHostID || mode == AuthModeSwitchWorkspace,
	}
	if plan.rotateHostID || plan.hostID == "" {
		plan.hostID = newAgentHostUUID()
	}

	switch mode {
	case AuthModeReconnect:
		if prev.HasValidClientID() {
			plan.requestClientID = prev.ClientID
			plan.reusedClientID = prev.ClientID
			plan.loginHint = strings.TrimSpace(prev.AccountEmail)
			plan.requireSameSub = strings.TrimSpace(prev.AccountSub)
		} else if isValidIssuedClientID(prev.PendingClientID) {
			plan.requestClientID = prev.PendingClientID
			plan.reusedClientID = prev.PendingClientID
		} else {
			plan.requestClientID = chatGPTDynamicClientID
			plan.sendNameHint = true
		}
	case AuthModeSwitchAccount, AuthModeSwitchWorkspace:
		// 若上次同模式的切换注册在换码前失败，复用该次未完成注册避免重复在 ChatGPT 侧创建垃圾应用。
		if isValidIssuedClientID(prev.PendingClientID) && prev.PendingAuthMode == mode {
			plan.requestClientID = prev.PendingClientID
			plan.reusedClientID = prev.PendingClientID
			if prev.PendingHostID != "" {
				plan.hostID = prev.PendingHostID
			}
		} else {
			plan.requestClientID = chatGPTDynamicClientID
			plan.sendNameHint = true
		}
	default: // AuthModeConnect
		if !prevConnected {
			if isValidIssuedClientID(prev.PendingClientID) {
				plan.requestClientID = prev.PendingClientID
				plan.reusedClientID = prev.PendingClientID
				if prev.PendingHostID != "" {
					plan.hostID = prev.PendingHostID
				}
			} else if prev.HasValidClientID() {
				plan.requestClientID = prev.ClientID
				plan.reusedClientID = prev.ClientID
				plan.loginHint = strings.TrimSpace(prev.AccountEmail)
			} else {
				plan.requestClientID = chatGPTDynamicClientID
				plan.sendNameHint = true
			}
		} else {
			plan.requestClientID = chatGPTDynamicClientID
			plan.sendNameHint = true
		}
	}
	return plan
}

// AuthorizeWithOptions 按指定模式执行 DCR + PKCE S256 + nonce + 环回回调授权流程；
// 仅在新账号验签且加密落盘成功后，才用旧 client_id 吊销旧 refresh_token，授权失败或取消绝不破坏既有凭据。
func (m *OAuthManager) AuthorizeWithOptions(ctx context.Context, opts AuthorizeOptions) (AuthState, error) {
	openBrowser := opts.OpenBrowser
	if openBrowser == nil {
		openBrowser = m.cfg.OpenBrowser
	}
	if openBrowser == nil {
		return AuthState{}, errors.New("oauth open browser callback is required")
	}

	m.stateMu.Lock()
	initPrev, initConnected, loadErr := m.loadLocked(ctx)
	if loadErr != nil {
		m.stateMu.Unlock()
		return AuthState{}, loadErr
	}
	plan := resolveAuthPlan(initPrev, initConnected, opts)
	// 首次拉起浏览器前先持久化稳定 AgentHostID，确保即使用户取消首次授权也不丢失宿主身份。
	if initPrev.AgentHostID == "" && !plan.rotateHostID {
		if herr := m.ensureHostIDPersistedLocked(ctx, plan.hostID); herr != nil {
			m.stateMu.Unlock()
			return AuthState{}, herr
		}
	}
	m.stateMu.Unlock()

	disc, err := m.discover(ctx)
	if err != nil {
		return AuthState{}, err
	}
	verifier := randomBase64URL(32)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	state := randomBase64URL(32)
	nonce := randomBase64URL(32)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return AuthState{}, err
	}
	defer func() { _ = ln.Close() }()
	expectedHost := ln.Addr().String()
	redirectURI := fmt.Sprintf("http://%s/auth/callback", expectedHost)

	type cbResult struct {
		code     string
		clientID string
		err      error
	}
	cbCh := make(chan cbResult, 1)
	var cbMu sync.Mutex
	cbSettled := false
	sendResult := func(res cbResult) {
		cbMu.Lock()
		if cbSettled {
			cbMu.Unlock()
			return
		}
		cbSettled = true
		cbMu.Unlock()
		select {
		case cbCh <- res:
		default:
		}
	}

	scriptHashSum := sha256.Sum256([]byte(callbackCleanupScript))
	cspHeader := fmt.Sprintf(
		"default-src 'none'; script-src 'sha256-%s'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'",
		base64.StdEncoding.EncodeToString(scriptHashSum[:]),
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("cache-control", "no-store")
		w.Header().Set("referrer-policy", "no-referrer")
		w.Header().Set("content-security-policy", cspHeader)
		cbMu.Lock()
		alreadySettled := cbSettled
		cbMu.Unlock()
		if r.Method != http.MethodGet || r.Host != expectedHost || alreadySettled {
			http.Error(w, "Not found", http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		// 严格要求 state 单值并以恒定时间校验，防止伪造或重复参数请求借 ?error= 打断授权。
		stateVals := q["state"]
		if len(stateVals) != 1 || subtle.ConstantTimeCompare([]byte(stateVals[0]), []byte(state)) != 1 {
			http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
			return
		}
		w.Header().Set("content-type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><html lang=\"en\"><meta charset=\"utf-8\"><title>Return to Plume</title><style>body{font:17px system-ui;max-width:32rem;margin:18vh auto;padding:24px;color:#202123}h1{font-size:24px}</style><h1>Return to Plume</h1><p>Authorization response received. You may close this tab.</p><script>"+callbackCleanupScript+"</script></html>")

		if errParam := strings.TrimSpace(q.Get("error")); errParam != "" {
			sendResult(cbResult{err: fmt.Errorf("oauth authorization error: %s (%s)", errParam, q.Get("error_description"))})
			return
		}
		codeVals := q["code"]
		clientVals := q["client_id"]
		if len(codeVals) != 1 || strings.TrimSpace(codeVals[0]) == "" || len(clientVals) > 1 {
			sendResult(cbResult{err: fmt.Errorf("%w: incomplete authorization callback", ErrOAuthInvalidToken)})
			return
		}
		code := strings.TrimSpace(codeVals[0])
		returnedClientID := ""
		if len(clientVals) == 1 {
			returnedClientID = strings.TrimSpace(clientVals[0])
			if !isValidIssuedClientID(returnedClientID) {
				sendResult(cbResult{err: fmt.Errorf("%w: invalid callback client_id", ErrOAuthInvalidToken)})
				return
			}
			if plan.reusedClientID != "" && returnedClientID != plan.reusedClientID {
				sendResult(cbResult{err: fmt.Errorf("%w: callback client_id mismatch", ErrOAuthInvalidToken)})
				return
			}
		}
		cbClientID := returnedClientID
		if cbClientID == "" {
			cbClientID = plan.reusedClientID
		}
		sendResult(cbResult{code: code, clientID: cbClientID})
	})
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
	go func() {
		if serr := srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			sendResult(cbResult{err: fmt.Errorf("oauth callback listener stopped: %w", serr)})
		}
	}()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			_ = srv.Close()
		}
	}()

	authURL := buildAuthorizeURL(disc.AuthorizationEndpoint, plan, challenge, redirectURI, state, nonce)
	if err := openBrowser(ctx, authURL); err != nil {
		return AuthState{}, err
	}

	var cb cbResult
	select {
	case <-ctx.Done():
		return AuthState{}, ctx.Err()
	case cb = <-cbCh:
		if cb.err != nil {
			return AuthState{}, cb.err
		}
	}

	// 回调签发了正式 client_id 后先可靠持久化 PendingClientID 再换码，写盘失败时中止换码以防产生重复应用注册。
	if isValidIssuedClientID(cb.clientID) && cb.clientID != plan.reusedClientID {
		m.stateMu.Lock()
		perr := m.savePendingClientIDLocked(ctx, plan.hostID, cb.clientID, plan.mode)
		m.stateMu.Unlock()
		if perr != nil {
			return AuthState{}, fmt.Errorf("persist pending client registration: %w", perr)
		}
	}

	exchangeClientID := cb.clientID
	if exchangeClientID == "" {
		exchangeClientID = plan.requestClientID
	}
	tokResp, err := m.exchangeCode(ctx, disc.TokenEndpoint, exchangeClientID, cb.code, verifier, redirectURI)
	if err != nil {
		return AuthState{}, err
	}
	issuedClientID := cb.clientID
	if issuedClientID == "" {
		issuedClientID = strings.TrimSpace(tokResp.ClientID)
	}
	if !isValidIssuedClientID(issuedClientID) {
		return AuthState{}, fmt.Errorf("%w: missing issued client_id", ErrOAuthInvalidToken)
	}
	if strings.TrimSpace(tokResp.IDToken) == "" {
		return AuthState{}, fmt.Errorf("%w: missing id_token", ErrOAuthInvalidToken)
	}
	claims, err := verifyIDToken(ctx, m.cfg.HTTPClient, tokResp.IDToken, disc.Issuer, issuedClientID, disc.JWKSURI, nonce, m.cfg.Now())
	if err != nil {
		return AuthState{}, err
	}
	if plan.requireSameSub != "" && claims.Subject != plan.requireSameSub {
		return AuthState{}, ErrAccountMismatch
	}

	scopes, ttl, earliestRefreshAt, err := parseTokenFields(tokResp, nil, false)
	if err != nil {
		return AuthState{}, err
	}
	nowUnix := m.cfg.Now().Unix()
	var expiresAt int64
	if strings.TrimSpace(tokResp.AccessToken) != "" {
		expiresAt = nowUnix + ttl
	}
	hasSharing := slices.Contains(scopes, chatGPTSharingScope)
	if ctx.Err() != nil {
		return AuthState{}, ctx.Err()
	}

	// 在 stateMu 临界区内重读最新盘面合并元数据并加密落盘，保留期间编辑的名称与模型列表。
	m.stateMu.Lock()
	latestPrev, latestPrevConnected, lerr := m.loadLocked(ctx)
	if lerr != nil {
		m.stateMu.Unlock()
		return AuthState{}, lerr
	}
	hostID := plan.hostID
	if !plan.rotateHostID && latestPrev.AgentHostID != "" {
		hostID = latestPrev.AgentHostID
	}
	keepModels := latestPrev.Models
	keepModelsInit := latestPrev.ModelsInitialized
	if plan.mode == AuthModeSwitchAccount || plan.mode == AuthModeSwitchWorkspace {
		// 切换账号/工作区时仅在同账号内保留已同步目录，跨账号重置以便重新同步新账号的可用模型。
		if latestPrev.AccountSub != "" && latestPrev.AccountSub != claims.Subject {
			keepModels = nil
			keepModelsInit = false
		}
	}
	next := AuthState{
		Status:            StatusConnected,
		AgentHostID:       hostID,
		ClientID:          issuedClientID,
		PendingClientID:   "",
		PendingAuthMode:   "",
		PendingHostID:     "",
		AccessToken:       tokResp.AccessToken,
		RefreshToken:      tokResp.RefreshToken,
		ExpiresAt:         expiresAt,
		TTLSeconds:        ttl,
		EarliestRefreshAt: earliestRefreshAt,
		Scopes:            scopes,
		AccountSub:        claims.Subject,
		AccountName:       claims.Name,
		AccountEmail:      claims.Email,
		WorkspaceID:       claims.WorkspaceID,
		RevokeURL:         disc.RevocationEndpoint,
		TokenURL:          disc.TokenEndpoint,
		PendingRefresh:    nil,
		Name:              latestPrev.Name,
		Enabled:           hasSharing,
		Models:            keepModels,
		ModelsInitialized: keepModelsInit,
	}
	saveErr := m.saveStateLocked(ctx, next)
	if saveErr == nil {
		m.authGen++
	}
	m.stateMu.Unlock()
	if saveErr != nil {
		return AuthState{}, saveErr
	}

	// 仅在新账号校验且加密落盘成功后，才用旧 client_id 吊销旧 refresh_token；若未能确认远端吊销，标记反馈而不回滚新登录。
	oldRefresh := latestPrev.RefreshToken
	if latestPrev.PendingRefresh != nil && latestPrev.PendingRefresh.RefreshToken != "" {
		oldRefresh = latestPrev.PendingRefresh.RefreshToken
	}
	if latestPrevConnected && oldRefresh != "" && oldRefresh != next.RefreshToken && isValidIssuedClientID(latestPrev.ClientID) {
		revokeEndpoint := latestPrev.RevokeURL
		if revokeEndpoint == "" {
			revokeEndpoint = disc.RevocationEndpoint
		}
		if rerr := m.revokeToken(ctx, revokeEndpoint, latestPrev.ClientID, oldRefresh); rerr != nil {
			next.RevokeUnconfirmed = true
		}
	}
	return next, nil
}

// RevokeAndClear 原子清空本地加密凭据（保留 agentHostId 与注册元数据）并递增世代号防止进行中刷新回写复活，
// 随后尝试远端吊销服务端令牌。首次读取存储失败时直接返回错误，绝不覆盖可能可恢复的已有连接。
func (m *OAuthManager) RevokeAndClear(ctx context.Context) error {
	m.stateMu.Lock()
	st, connected, loadErr := m.loadLocked(ctx)
	if loadErr != nil {
		m.stateMu.Unlock()
		return loadErr
	}
	hostID := st.AgentHostID
	m.authGen++
	var clearErr error
	if hostID != "" || st.HasValidClientID() {
		clearErr = m.saveStateLocked(ctx, AuthState{
			Status:            StatusDisconnected,
			AgentHostID:       hostID,
			ClientID:          st.ClientID,
			PendingClientID:   "",
			PendingAuthMode:   "",
			PendingHostID:     "",
			AccountSub:        st.AccountSub,
			AccountName:       st.AccountName,
			AccountEmail:      st.AccountEmail,
			WorkspaceID:       st.WorkspaceID,
			RevokeURL:         st.RevokeURL,
			TokenURL:          st.TokenURL,
			Name:              st.Name,
			Models:            st.Models,
			ModelsInitialized: st.ModelsInitialized,
			Enabled:           false,
		})
	} else if m.store != nil {
		sctx, cancel := ensureStoreCtx(ctx)
		clearErr = m.store.Delete(sctx, authStoreKey)
		cancel()
	}
	m.stateMu.Unlock()

	refreshToRevoke := st.RefreshToken
	if st.PendingRefresh != nil && st.PendingRefresh.RefreshToken != "" {
		refreshToRevoke = st.PendingRefresh.RefreshToken
	}
	if connected && refreshToRevoke != "" && st.HasValidClientID() {
		revokeURL := st.RevokeURL
		if revokeURL == "" {
			if disc, derr := m.discover(ctx); derr == nil {
				revokeURL = disc.RevocationEndpoint
			}
		}
		if rerr := m.revokeToken(ctx, revokeURL, st.ClientID, refreshToRevoke); rerr != nil {
			if clearErr != nil {
				return clearErr
			}
			return ErrRevocationUnconfirmed
		}
	}
	return clearErr
}

// EnsureAccessToken 返回可用的 access_token 与过期时间戳；
// 若存在待验签刷新检查点则优先恢复验签，临近过期时尊重 earliest_refresh_at 并以独立 flight 单飞刷新。
func (m *OAuthManager) EnsureAccessToken(ctx context.Context) (string, int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := m.cfg.Now()
	m.stateMu.Lock()
	st, connected, err := m.loadLocked(ctx)
	m.stateMu.Unlock()
	if err != nil {
		return "", 0, err
	}
	if !connected {
		return "", 0, ErrOAuthInvalidToken
	}
	if st.PendingRefresh == nil {
		if !st.HasSharingScope() {
			return "", 0, ErrSharingDisabled
		}
		if isAccessTokenFresh(st, now) {
			return st.AccessToken, st.ExpiresAt, nil
		}
		if st.EarliestRefreshAt > 0 && now.Unix() < st.EarliestRefreshAt {
			if st.AccessToken != "" && now.Unix() < st.ExpiresAt {
				return st.AccessToken, st.ExpiresAt, nil
			}
			return "", 0, ErrRefreshNotReady
		}
	}

	m.refreshMu.Lock()
	flight := m.inflight
	isLeader := false
	if flight == nil {
		flight = &refreshFlight{done: make(chan struct{})}
		m.inflight = flight
		isLeader = true
	}
	m.refreshMu.Unlock()

	if isLeader {
		// 使用独立有界超时执行上游刷新，避免单个短超时调用者取消时拖垮同批所有等待者。
		go func(f *refreshFlight) {
			rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			tok, exp, rerr := m.refreshWithGenCheck(rctx)
			f.tok = tok
			f.expiresAt = exp
			f.err = rerr
			m.refreshMu.Lock()
			if m.inflight == f {
				m.inflight = nil
			}
			close(f.done)
			m.refreshMu.Unlock()
		}(flight)
	}

	select {
	case <-ctx.Done():
		return "", 0, ctx.Err()
	case <-flight.done:
		return flight.tok, flight.expiresAt, flight.err
	}
}

func (m *OAuthManager) refreshWithGenCheck(ctx context.Context) (string, int64, error) {
	now := m.cfg.Now()
	m.stateMu.Lock()
	st, connected, err := m.loadLocked(ctx)
	startGen := m.authGen
	m.stateMu.Unlock()
	if err != nil || !connected {
		return "", 0, ErrOAuthInvalidToken
	}

	var rotation *PendingRefresh
	if st.PendingRefresh != nil {
		// 先前的刷新已消费旧 refresh_token，直接从加密检查点恢复身份验签，不重复发 /token 请求。
		rotation = clonePendingRefresh(st.PendingRefresh)
	} else {
		if !st.HasSharingScope() {
			return "", 0, ErrSharingDisabled
		}
		if isAccessTokenFresh(st, now) {
			return st.AccessToken, st.ExpiresAt, nil
		}
		if st.EarliestRefreshAt > 0 && now.Unix() < st.EarliestRefreshAt {
			if st.AccessToken != "" && now.Unix() < st.ExpiresAt {
				return st.AccessToken, st.ExpiresAt, nil
			}
			return "", 0, ErrRefreshNotReady
		}
		if st.RefreshToken == "" {
			return "", 0, ErrOAuthInvalidToken
		}
		tokenURL := st.TokenURL
		if tokenURL == "" {
			disc, derr := m.discover(ctx)
			if derr != nil {
				return "", 0, derr
			}
			tokenURL = disc.TokenEndpoint
		}
		form := url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {st.RefreshToken},
			"client_id":     {st.ClientID},
			"resource":      {ChatGPTBaseURL},
		}
		tokResp, _, rawErr, postErr := m.postTokenForm(ctx, tokenURL, form)
		if postErr != nil {
			if isPermanentRefreshError(rawErr) {
				m.markReauthRequired(ctx, startGen)
			}
			return "", 0, postErr
		}
		scopes, ttl, earliestRefreshAt, ferr := parseTokenFields(tokResp, st.Scopes, true)
		if ferr != nil {
			// 畸形刷新响应不直接清除本地凭据，避免上游或代理瞬时异常误损登录态；若服务端已轮转旧令牌，下次刷新会返回明确永久失效码再切入重登。
			return "", 0, ferr
		}
		nextRefresh := strings.TrimSpace(tokResp.RefreshToken)
		if strings.TrimSpace(tokResp.IDToken) != "" {
			// 刷新带回新 id_token 时先加密落盘检查点再拉 JWKS 验签，防止网络抖动或进程崩溃丢失轮转后的新 refresh_token。
			receiptTime := m.cfg.Now()
			rotation = &PendingRefresh{
				AccessToken:       tokResp.AccessToken,
				RefreshToken:      nextRefresh,
				ExpiresAt:         receiptTime.Unix() + ttl,
				TTLSeconds:        ttl,
				EarliestRefreshAt: earliestRefreshAt,
				Scopes:            scopes,
				IDToken:           strings.TrimSpace(tokResp.IDToken),
				ReceivedAt:        receiptTime.UnixMilli(),
			}
			m.stateMu.Lock()
			if m.authGen != startGen {
				latest, latestOK, lerr := m.loadLocked(ctx)
				m.stateMu.Unlock()
				if lerr == nil && latestOK && latest.AccessToken != "" && latest.PendingRefresh == nil {
					return latest.AccessToken, latest.ExpiresAt, nil
				}
				return "", 0, ErrOAuthInvalidToken
			}
			cur, curOK, cerr := m.loadLocked(ctx)
			if cerr != nil || !curOK {
				m.stateMu.Unlock()
				return "", 0, ErrOAuthInvalidToken
			}
			cur.PendingRefresh = clonePendingRefresh(rotation)
			if perr := m.saveStateLocked(ctx, cur); perr != nil {
				m.stateMu.Unlock()
				return "", 0, perr
			}
			m.stateMu.Unlock()
		} else {
			return m.commitRefreshedTokens(ctx, startGen, tokResp, nextRefresh, scopes, ttl, earliestRefreshAt)
		}
	}

	return m.verifyAndPromotePendingRefresh(ctx, startGen, st, rotation)
}

func (m *OAuthManager) commitRefreshedTokens(
	ctx context.Context,
	startGen uint64,
	tokResp oauthTokenResponse,
	nextRefresh string,
	scopes []string,
	ttl, earliestRefreshAt int64,
) (string, int64, error) {
	var stateChanged bool
	m.stateMu.Lock()
	// 刷新请求期间若已被换号或解绑（authGen 变化），绝不将过时令牌回写覆盖盘面。
	if m.authGen != startGen {
		latest, latestOK, lerr := m.loadLocked(ctx)
		m.stateMu.Unlock()
		if lerr == nil && latestOK && latest.AccessToken != "" && latest.PendingRefresh == nil {
			return latest.AccessToken, latest.ExpiresAt, nil
		}
		return "", 0, ErrOAuthInvalidToken
	}
	latest, latestOK, lerr := m.loadLocked(ctx)
	if lerr != nil || !latestOK {
		m.stateMu.Unlock()
		return "", 0, ErrOAuthInvalidToken
	}
	prevEnabled, prevSharing := latest.Enabled, latest.HasSharingScope()
	latest.AccessToken = tokResp.AccessToken
	latest.RefreshToken = nextRefresh
	if isValidIssuedClientID(tokResp.ClientID) {
		latest.ClientID = tokResp.ClientID
	}
	latest.Scopes = scopes
	latest.TTLSeconds = ttl
	latest.EarliestRefreshAt = earliestRefreshAt
	latest.ExpiresAt = m.cfg.Now().Unix() + ttl
	latest.PendingRefresh = nil
	if !latest.HasSharingScope() {
		latest.Enabled = false
	}
	stateChanged = prevEnabled != latest.Enabled || prevSharing != latest.HasSharingScope()
	if err := m.saveStateLocked(ctx, latest); err != nil {
		m.stateMu.Unlock()
		return "", 0, err
	}
	m.authGen++
	m.stateMu.Unlock()

	if stateChanged && m.cfg.OnStateChanged != nil {
		m.cfg.OnStateChanged(ctx, "refreshed")
	}
	if !latest.HasSharingScope() {
		return "", 0, ErrSharingDisabled
	}
	return latest.AccessToken, latest.ExpiresAt, nil
}

func (m *OAuthManager) verifyAndPromotePendingRefresh(
	ctx context.Context,
	startGen uint64,
	st AuthState,
	rotation *PendingRefresh,
) (string, int64, error) {
	disc, derr := m.discover(ctx)
	if derr != nil {
		return "", 0, fmt.Errorf("%w: %v", ErrIdentityVerifyUnavailable, derr)
	}
	verifyAt := time.UnixMilli(rotation.ReceivedAt)
	claims, verr := verifyIDToken(ctx, m.cfg.HTTPClient, rotation.IDToken, disc.Issuer, st.ClientID, disc.JWKSURI, "", verifyAt)
	if verr != nil {
		if errors.Is(verr, ErrIdentityVerifyUnavailable) {
			return "", 0, verr
		}
		m.markReauthRequired(ctx, startGen)
		return "", 0, verr
	}
	if st.AccountSub != "" && claims.Subject != st.AccountSub {
		m.markReauthRequired(ctx, startGen)
		return "", 0, ErrAccountMismatch
	}

	m.stateMu.Lock()
	if m.authGen != startGen {
		latest, latestOK, lerr := m.loadLocked(ctx)
		m.stateMu.Unlock()
		if lerr == nil && latestOK && latest.AccessToken != "" && latest.PendingRefresh == nil {
			return latest.AccessToken, latest.ExpiresAt, nil
		}
		return "", 0, ErrOAuthInvalidToken
	}
	latest, latestOK, lerr := m.loadLocked(ctx)
	if lerr != nil || !latestOK {
		m.stateMu.Unlock()
		return "", 0, ErrOAuthInvalidToken
	}
	prevEnabled, prevSharing := latest.Enabled, latest.HasSharingScope()
	prevLabel := formatAccountLabel(latest)
	hadPending := latest.PendingRefresh != nil

	latest.Status = StatusConnected
	latest.AccessToken = rotation.AccessToken
	latest.RefreshToken = rotation.RefreshToken
	latest.ExpiresAt = rotation.ExpiresAt
	latest.TTLSeconds = rotation.TTLSeconds
	latest.EarliestRefreshAt = rotation.EarliestRefreshAt
	latest.Scopes = slices.Clone(rotation.Scopes)
	latest.AccountSub = claims.Subject
	if claims.Name != "" {
		latest.AccountName = claims.Name
	}
	if claims.Email != "" {
		latest.AccountEmail = claims.Email
	}
	if claims.WorkspaceID != "" {
		latest.WorkspaceID = claims.WorkspaceID
	}
	latest.PendingRefresh = nil
	if !latest.HasSharingScope() {
		latest.Enabled = false
	}
	stateChanged := hadPending || prevEnabled != latest.Enabled || prevSharing != latest.HasSharingScope() || prevLabel != formatAccountLabel(latest)
	if err := m.saveStateLocked(ctx, latest); err != nil {
		m.stateMu.Unlock()
		return "", 0, err
	}
	m.authGen++
	m.stateMu.Unlock()

	if stateChanged && m.cfg.OnStateChanged != nil {
		m.cfg.OnStateChanged(ctx, "refreshed")
	}
	if !latest.HasSharingScope() {
		return "", 0, ErrSharingDisabled
	}
	// 若长时间断网导致恢复出来的 access_token 已过期，绝不发出过期令牌；已安全落盘新 refresh_token，返回可重试由下次请求续期。
	if latest.ExpiresAt <= m.cfg.Now().Unix() {
		return "", 0, ErrRefreshNotReady
	}
	return latest.AccessToken, latest.ExpiresAt, nil
}

func (m *OAuthManager) markReauthRequired(ctx context.Context, startGen uint64) {
	paused := false
	m.stateMu.Lock()
	if m.authGen == startGen {
		cur, curOK, _ := m.loadLocked(ctx)
		if curOK {
			cur.Status = StatusReauthRequired
			cur.Enabled = false
			cur.AccessToken = ""
			cur.RefreshToken = ""
			cur.PendingRefresh = nil
			if m.saveStateLocked(ctx, cur) == nil {
				m.authGen++
				paused = true
			}
		}
	}
	m.stateMu.Unlock()
	if paused && m.cfg.OnAutoPaused != nil {
		m.cfg.OnAutoPaused(ctx)
	}
}

func parseTokenFields(resp oauthTokenResponse, fallbackScopes []string, isRefresh bool) ([]string, int64, int64, error) {
	scopes := parseScopes(resp.Scope)
	if len(scopes) == 0 {
		if isRefresh && len(fallbackScopes) > 0 {
			scopes = slices.Clone(fallbackScopes)
		} else {
			return nil, 0, 0, fmt.Errorf("%w: missing scope in token response", ErrOAuthInvalidToken)
		}
	}
	accessTok := strings.TrimSpace(resp.AccessToken)
	if accessTok == "" {
		if isRefresh || slices.Contains(scopes, "offline_access") || slices.Contains(scopes, chatGPTSharingScope) {
			return nil, 0, 0, fmt.Errorf("%w: missing access_token", ErrOAuthInvalidToken)
		}
		return scopes, 0, 0, nil
	}
	if tt := strings.TrimSpace(resp.TokenType); tt != "" && !strings.EqualFold(tt, "bearer") {
		return nil, 0, 0, fmt.Errorf("%w: unsupported token_type %q", ErrOAuthInvalidToken, tt)
	}
	if math.IsNaN(resp.ExpiresIn) || math.IsInf(resp.ExpiresIn, 0) || resp.ExpiresIn <= 0 {
		return nil, 0, 0, fmt.Errorf("%w: invalid expires_in", ErrOAuthInvalidToken)
	}
	ttl := int64(resp.ExpiresIn)
	if ttl <= 0 {
		ttl = 1
	}
	if (isRefresh || slices.Contains(scopes, "offline_access")) && strings.TrimSpace(resp.RefreshToken) == "" {
		return nil, 0, 0, fmt.Errorf("%w: missing refresh_token", ErrOAuthInvalidToken)
	}
	// earliest_refresh_at 属于可选提示字段，格式异常时忽略提示，不误判令牌响应非法。
	earliest := parseEarliestRefreshAtOptional(resp.EarliestRefreshAt)
	return scopes, ttl, earliest, nil
}

func parseEarliestRefreshAtOptional(raw json.RawMessage) int64 {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return 0
	}
	var num float64
	if err := json.Unmarshal(trimmed, &num); err == nil {
		if math.IsNaN(num) || math.IsInf(num, 0) || num <= 0 {
			return 0
		}
		sec := int64(num)
		if sec > 1_000_000_000_000 {
			sec /= 1000
		}
		return sec
	}
	var str string
	if err := json.Unmarshal(trimmed, &str); err == nil {
		str = strings.TrimSpace(str)
		if str == "" {
			return 0
		}
		if parsed, perr := time.Parse(time.RFC3339, str); perr == nil && parsed.Unix() > 0 {
			return parsed.Unix()
		}
	}
	return 0
}

// extractOAuthErrorCode 按官方 errors.ts 语义展开最多 4 层嵌套 error/detail 对象提取机器错误码。
func extractOAuthErrorCode(rawBody string) string {
	trimmed := strings.TrimSpace(rawBody)
	if trimmed == "" || trimmed[0] != '{' {
		return ""
	}
	var cur map[string]any
	if err := json.Unmarshal([]byte(trimmed), &cur); err != nil {
		return ""
	}
	for range 4 {
		if next, ok := cur["error"].(map[string]any); ok {
			cur = next
			continue
		}
		if next, ok := cur["detail"].(map[string]any); ok {
			cur = next
			continue
		}
		break
	}
	if s, ok := cur["error"].(string); ok && strings.TrimSpace(s) != "" {
		return strings.ToLower(strings.TrimSpace(s))
	}
	if s, ok := cur["code"].(string); ok && strings.TrimSpace(s) != "" {
		return strings.ToLower(strings.TrimSpace(s))
	}
	return ""
}

// isPermanentRefreshError 严格对齐官方 requiresReauthentication：仅对 6 个刷新令牌失效机器码清凭据并要求重登，
// 普通 401、invalid_client 与未知错误保留本地连接等待排查或恢复。
func isPermanentRefreshError(rawBody string) bool {
	switch extractOAuthErrorCode(rawBody) {
	case "invalid_grant", "invalid_refresh_token", "token_expired",
		"refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
		return true
	default:
		return false
	}
}

func isAccessTokenFresh(st AuthState, now time.Time) bool {
	if st.AccessToken == "" || st.ExpiresAt <= 0 {
		return false
	}
	lead := int64(chatGPTRefreshLeadSeconds)
	if st.TTLSeconds > 0 {
		half := st.TTLSeconds / 2
		if half < lead {
			lead = max(int64(1), half)
		}
	}
	return now.Unix()+lead < st.ExpiresAt
}

// discover 对 OIDC Discovery 做单飞合并与成功缓存（失败不缓存，确保故障恢复后可重新拉取）。
func (m *OAuthManager) discover(ctx context.Context) (oidcDiscovery, error) {
	m.discMu.Lock()
	if m.discCached != nil {
		doc := *m.discCached
		m.discMu.Unlock()
		return doc, nil
	}
	flight := m.discInflight
	isLeader := false
	if flight == nil {
		flight = &discoveryFlight{done: make(chan struct{})}
		m.discInflight = flight
		isLeader = true
	}
	m.discMu.Unlock()

	if isLeader {
		go func(f *discoveryFlight) {
			dctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			// 安全 fail-closed：OIDC discovery 失败时绝不降级到无 jwks_uri 的静态端点。
			doc, err := fetchOIDCDiscovery(dctx, m.cfg.HTTPClient, m.cfg.IssuerURL)
			f.doc = doc
			f.err = err
			m.discMu.Lock()
			if err == nil {
				cp := doc
				m.discCached = &cp
			}
			if m.discInflight == f {
				m.discInflight = nil
			}
			close(f.done)
			m.discMu.Unlock()
		}(flight)
	}

	select {
	case <-ctx.Done():
		return oidcDiscovery{}, ctx.Err()
	case <-flight.done:
		return flight.doc, flight.err
	}
}

func buildAuthorizeURL(authEndpoint string, plan authPlan, challenge, redirectURI, state, nonce string) string {
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {plan.requestClientID},
		"ext_agent_host_id":     {plan.hostID},
		"redirect_uri":          {redirectURI},
		"scope":                 {chatGPTScopes},
		"resource":              {ChatGPTBaseURL},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
	}
	if plan.sendNameHint {
		q.Set("agent_name_hint", chatGPTAgentNameHint)
	}
	if plan.loginHint != "" {
		q.Set("login_hint", plan.loginHint)
	}
	if plan.promptConsent {
		q.Set("prompt", "consent")
	}
	sep := "?"
	if strings.Contains(authEndpoint, "?") {
		sep = "&"
	}
	return authEndpoint + sep + q.Encode()
}

func (m *OAuthManager) exchangeCode(ctx context.Context, tokenEndpoint, clientID, code, verifier, redirectURI string) (oauthTokenResponse, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {ChatGPTBaseURL},
	}
	resp, _, _, err := m.postTokenForm(ctx, tokenEndpoint, form)
	return resp, err
}

func (m *OAuthManager) postTokenForm(ctx context.Context, tokenEndpoint string, form url.Values) (oauthTokenResponse, int, string, error) {
	if err := validateOIDCEndpoint(tokenEndpoint, m.cfg.IssuerURL); err != nil {
		return oauthTokenResponse{}, 0, "", fmt.Errorf("%w: invalid token endpoint: %v", ErrOAuthInvalidToken, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthTokenResponse{}, 0, "", err
	}
	req.Header.Set("content-type", "application/x-www-form-urlencoded")
	req.Header.Set("accept", "application/json")
	req.Header.Set("user-agent", "Plume")
	resp, err := m.cfg.HTTPClient.Do(req)
	if err != nil {
		return oauthTokenResponse{}, 0, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return oauthTokenResponse{}, resp.StatusCode, "", err
	}
	if resp.StatusCode != http.StatusOK {
		rawStr := string(raw)
		isRefreshGrant := form.Get("grant_type") == "refresh_token"
		invalidTok := resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500
		if isRefreshGrant {
			invalidTok = isPermanentRefreshError(rawStr)
		}
		return oauthTokenResponse{}, resp.StatusCode, rawStr, &oauthHTTPStatusError{
			status:       resp.StatusCode,
			label:        "token",
			code:         extractOAuthErrorCode(rawStr),
			invalidToken: invalidTok,
		}
	}
	var out oauthTokenResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return oauthTokenResponse{}, resp.StatusCode, string(raw), fmt.Errorf("%w: invalid token payload", ErrOAuthInvalidToken)
	}
	if strings.TrimSpace(out.AccessToken) == "" && strings.TrimSpace(out.IDToken) == "" {
		return oauthTokenResponse{}, resp.StatusCode, string(raw), fmt.Errorf("%w: invalid token payload", ErrOAuthInvalidToken)
	}
	return out, resp.StatusCode, "", nil
}

func (m *OAuthManager) revokeToken(ctx context.Context, revokeEndpoint, clientID, refreshToken string) error {
	if strings.TrimSpace(revokeEndpoint) == "" || strings.TrimSpace(refreshToken) == "" {
		return ErrRevocationUnconfirmed
	}
	if err := validateOIDCEndpoint(revokeEndpoint, m.cfg.IssuerURL); err != nil {
		return fmt.Errorf("%w: invalid revocation endpoint: %v", ErrOAuthInvalidToken, err)
	}
	form := url.Values{
		"token":           {refreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {clientID},
	}
	encodedForm := form.Encode()
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, revokeAttemptTimeout)
		req, err := http.NewRequestWithContext(attemptCtx, http.MethodPost, revokeEndpoint, strings.NewReader(encodedForm))
		if err != nil {
			cancel()
			return err
		}
		req.Header.Set("content-type", "application/x-www-form-urlencoded")
		req.Header.Set("user-agent", "Plume")
		resp, err := m.cfg.HTTPClient.Do(req)
		retryable := false
		if err != nil {
			lastErr = err
			retryable = ctx.Err() == nil
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				cancel()
				return nil
			}
			lastErr = &oauthHTTPStatusError{status: resp.StatusCode, label: "revoke"}
			retryable = resp.StatusCode >= 500
		}
		cancel()
		if !retryable || attempt == 1 {
			break
		}
		timer := time.NewTimer(300 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func randomBase64URL(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

func newAgentHostUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("urn:uuid:%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
