// alignment_test.go 覆盖与 OpenAI 官方 Sign in with ChatGPT DevKit 对齐的协议安全、状态机、刷新检查点与模型发现测试。
package chatgpt

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

func TestPR_A1CallbackSecurityHeadersHostCheckAndClientIDExchange(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-a1"
	store := newMemSecretStore()

	var (
		mu             sync.Mutex
		lastNonce      string
		exchangeCID    string
		cbRespHeaders  http.Header
		cbRespBody     string
		badHostStatus  int
		dupStateStatus int
	)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                srv.URL,
				AuthorizationEndpoint: srv.URL + "/authorize",
				TokenEndpoint:         srv.URL + "/oauth/token",
				RevocationEndpoint:    srv.URL + "/oauth/revoke",
				JWKSURI:               srv.URL + "/jwks.json",
			})
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&priv.PublicKey, kid)}})
		case "/oauth/token":
			_ = r.ParseForm()
			mu.Lock()
			exchangeCID = r.Form.Get("client_id")
			wantNonce := lastNonce
			mu.Unlock()
			nowSec := time.Now().Unix()
			idTok := signRS256JWT(t, priv, kid, map[string]any{
				"iss":   srv.URL,
				"sub":   "sub-a1",
				"aud":   "oaiapp_callback_1",
				"nonce": wantNonce,
				"name":  "Tester",
				"email": "tester@example.com",
				"iat":   nowSec,
				"exp":   nowSec + 3600,
			})
			// 刻意省略响应体里的 client_id，验证完全由回调 query 参数驱动换码与落盘。
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  "at-a1",
				RefreshToken: "rt-a1",
				IDToken:      idTok,
				TokenType:    "Bearer",
				Scope:        chatGPTScopes,
				ExpiresIn:    3600,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewOAuthManager(OAuthConfig{
		IssuerURL:  srv.URL,
		HTTPClient: srv.Client(),
		Store:      store,
		OpenBrowser: func(_ context.Context, authURL string) error {
			u, err := url.Parse(authURL)
			if err != nil {
				return err
			}
			q := u.Query()
			mu.Lock()
			lastNonce = q.Get("nonce")
			mu.Unlock()
			redir := q.Get("redirect_uri")
			state := q.Get("state")

			go func() {
				// 1. 伪造 Host 头必须被 404 拦截，不得消费回调。
				badHostReq, _ := http.NewRequest(http.MethodGet, redir+"?code=evil&client_id=oaiapp_evil&state="+url.QueryEscape(state), nil)
				badHostReq.Host = "evil.example.com"
				if resp, gerr := http.DefaultClient.Do(badHostReq); gerr == nil {
					mu.Lock()
					badHostStatus = resp.StatusCode
					mu.Unlock()
					_ = resp.Body.Close()
				}
				// 2. 重复 state 参数必须被 400 拦截，不得消费回调。
				if resp, gerr := http.Get(redir + "?code=evil&state=" + url.QueryEscape(state) + "&state=" + url.QueryEscape(state)); gerr == nil {
					mu.Lock()
					dupStateStatus = resp.StatusCode
					mu.Unlock()
					_ = resp.Body.Close()
				}
				// 3. 合法回调携带服务端签发的 oaiapp_callback_1。
				if resp, gerr := http.Get(redir + "?code=good-code&client_id=oaiapp_callback_1&state=" + url.QueryEscape(state)); gerr == nil {
					body, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					mu.Lock()
					cbRespHeaders = resp.Header.Clone()
					cbRespBody = string(body)
					mu.Unlock()
				}
			}()
			return nil
		},
	})

	st, err := mgr.Authorize(context.Background())
	if err != nil {
		t.Fatalf("Authorize failed: %v", err)
	}
	if st.ClientID != "oaiapp_callback_1" || st.Status != StatusConnected || !st.IsUsable() || st.AccountName != "Tester" {
		t.Fatalf("unexpected AuthState: %+v", st)
	}
	mu.Lock()
	defer mu.Unlock()
	if exchangeCID != "oaiapp_callback_1" {
		t.Fatalf("expected token exchange client_id=oaiapp_callback_1, got %q", exchangeCID)
	}
	if badHostStatus != http.StatusNotFound {
		t.Fatalf("expected 404 on forged Host header, got %d", badHostStatus)
	}
	if dupStateStatus != http.StatusBadRequest {
		t.Fatalf("expected 400 on duplicate state param, got %d", dupStateStatus)
	}
	if cbRespHeaders.Get("cache-control") != "no-store" || cbRespHeaders.Get("referrer-policy") != "no-referrer" || !strings.Contains(cbRespHeaders.Get("content-security-policy"), "sha256-") {
		t.Fatalf("missing required callback security headers: %+v", cbRespHeaders)
	}
	if !strings.Contains(cbRespBody, callbackCleanupScript) {
		t.Fatalf("callback page missing history.replaceState cleanup script: %s", cbRespBody)
	}
}

func TestPR_A1PendingClientIDReuseAndReconnectSubjectGuard(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-rec"
	store := newMemSecretStore()

	var (
		mu         sync.Mutex
		authReqs   []url.Values
		lastNonce  string
		failToken  bool
		issueSub   = "sub-original"
		issueEmail = "orig@example.com"
	)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                srv.URL,
				AuthorizationEndpoint: srv.URL + "/authorize",
				TokenEndpoint:         srv.URL + "/oauth/token",
				RevocationEndpoint:    srv.URL + "/oauth/revoke",
				JWKSURI:               srv.URL + "/jwks.json",
			})
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&priv.PublicKey, kid)}})
		case "/oauth/token":
			_ = r.ParseForm()
			mu.Lock()
			shouldFail := failToken
			sub := issueSub
			email := issueEmail
			wantNonce := lastNonce
			mu.Unlock()
			if shouldFail {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			cid := r.Form.Get("client_id")
			nowSec := time.Now().Unix()
			idTok := signRS256JWT(t, priv, kid, map[string]any{
				"iss":   srv.URL,
				"sub":   sub,
				"aud":   cid,
				"nonce": wantNonce,
				"email": email,
				"iat":   nowSec,
				"exp":   nowSec + 3600,
			})
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  "at-" + sub,
				RefreshToken: "rt-" + sub,
				IDToken:      idTok,
				TokenType:    "Bearer",
				Scope:        chatGPTScopes,
				ExpiresIn:    3600,
			})
		}
	}))
	defer srv.Close()

	mgr := NewOAuthManager(OAuthConfig{
		IssuerURL:  srv.URL,
		HTTPClient: srv.Client(),
		Store:      store,
		OpenBrowser: func(_ context.Context, authURL string) error {
			u, err := url.Parse(authURL)
			if err != nil {
				return err
			}
			q := u.Query()
			mu.Lock()
			authReqs = append(authReqs, q)
			lastNonce = q.Get("nonce")
			mu.Unlock()
			cbURL := q.Get("redirect_uri") + "?code=c-ok&state=" + url.QueryEscape(q.Get("state"))
			if q.Get("client_id") == chatGPTDynamicClientID {
				cbURL += "&client_id=oaiapp_pending_1"
			}
			go func() {
				if resp, gerr := http.Get(cbURL); gerr == nil {
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})

	// 1. 首次注册回调拿到 oaiapp_pending_1，但换码失败：必须持久化 PendingClientID。
	mu.Lock()
	failToken = true
	mu.Unlock()
	if _, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{Mode: AuthModeConnect}); err == nil {
		t.Fatal("expected first authorize to fail on token exchange")
	}
	stAfterFail, connected, err := mgr.Load(context.Background())
	if err != nil || connected || stAfterFail.PendingClientID != "oaiapp_pending_1" {
		t.Fatalf("expected PendingClientID=oaiapp_pending_1 preserved, got %+v conn=%v err=%v", stAfterFail, connected, err)
	}

	// 2. 再次连接必须复用 PendingClientID（不重发 dynamic_agent_client 与 agent_name_hint），成功后清空 PendingClientID。
	mu.Lock()
	failToken = false
	mu.Unlock()
	stOK, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{Mode: AuthModeConnect})
	if err != nil {
		t.Fatalf("second connect failed: %v", err)
	}
	if stOK.ClientID != "oaiapp_pending_1" || stOK.PendingClientID != "" {
		t.Fatalf("expected reused client_id and cleared pending, got %+v", stOK)
	}
	mu.Lock()
	req0, req1 := authReqs[0], authReqs[1]
	mu.Unlock()
	if req0.Get("client_id") != chatGPTDynamicClientID || req0.Get("agent_name_hint") != chatGPTAgentNameHint {
		t.Fatalf("first attempt should register dynamically: %v", req0)
	}
	if req1.Get("client_id") != "oaiapp_pending_1" || req1.Get("agent_name_hint") != "" {
		t.Fatalf("second attempt must reuse PendingClientID without agent_name_hint: %v", req1)
	}

	// 3. AuthModeReconnect + Reconsent 复用 ClientID + login_hint + prompt=consent，返回不同 sub 必须报 ErrAccountMismatch 且保住原凭据。
	mu.Lock()
	issueSub = "sub-intruder"
	issueEmail = "other@example.com"
	mu.Unlock()
	if _, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{Mode: AuthModeReconnect, Reconsent: true}); !errors.Is(err, ErrAccountMismatch) {
		t.Fatalf("expected ErrAccountMismatch on reconnect with different subject, got %v", err)
	}
	mu.Lock()
	req2 := authReqs[2]
	mu.Unlock()
	if req2.Get("client_id") != "oaiapp_pending_1" || req2.Get("login_hint") != "orig@example.com" || req2.Get("prompt") != "consent" {
		t.Fatalf("reconnect request missing expected params: %v", req2)
	}
	cur, ok, err := mgr.Load(context.Background())
	if err != nil || !ok || cur.AccountSub != "sub-original" || cur.AccessToken != "at-sub-original" {
		t.Fatalf("account mismatch must preserve original credentials: %+v ok=%v err=%v", cur, ok, err)
	}
}

func TestPR_A1SharingDeclinedHidesProviderAndBlocksToken(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-noshare"

	var (
		mu        sync.Mutex
		lastNonce string
	)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                srv.URL,
				AuthorizationEndpoint: srv.URL + "/authorize",
				TokenEndpoint:         srv.URL + "/oauth/token",
				JWKSURI:               srv.URL + "/jwks.json",
			})
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&priv.PublicKey, kid)}})
		case "/oauth/token":
			mu.Lock()
			wantNonce := lastNonce
			mu.Unlock()
			nowSec := time.Now().Unix()
			idTok := signRS256JWT(t, priv, kid, map[string]any{
				"iss":   srv.URL,
				"sub":   "sub-noshare",
				"aud":   "oaiapp_noshare",
				"nonce": wantNonce,
				"email": "noshare@example.com",
				"iat":   nowSec,
				"exp":   nowSec + 3600,
			})
			// 模拟用户在同意页拒绝用量共享：仅返回身份 scope 与 id_token，无 access_token。
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				IDToken: idTok,
				Scope:   "openid profile email",
			})
		}
	}))
	defer srv.Close()

	p, err := New(Options{
		IssuerURL:   srv.URL,
		HTTPClient:  srv.Client(),
		AuthTimeout: 10 * time.Second,
		OpenBrowser: func(_ context.Context, authURL string) error {
			u, _ := url.Parse(authURL)
			q := u.Query()
			mu.Lock()
			lastNonce = q.Get("nonce")
			mu.Unlock()
			go func() {
				resp, gerr := http.Get(q.Get("redirect_uri") + "?code=c1&client_id=oaiapp_noshare&state=" + url.QueryEscape(q.Get("state")))
				if gerr == nil {
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := plugintest.New(t, p.Server(), plugintest.WithCapabilities(
		pluginapi.CapSecretsSeal,
		pluginapi.CapSecretsUnseal,
		pluginapi.CapStoreRead,
		pluginapi.CapStoreWrite,
	))

	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsSlotID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  "connect",
		Payload:   makeUIActionEventPayload(t, "connect", "0123456789abcdef", nil),
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		st, connected, _ := p.OAuth().Load(context.Background())
		return connected && st.AccountSub == "sub-noshare"
	}, "signed in without sharing")

	st, connected, err := p.OAuth().Load(context.Background())
	if err != nil || !connected || st.HasSharingScope() || st.IsUsable() || st.Enabled {
		t.Fatalf("expected connected but sharing disabled, got %+v conn=%v err=%v", st, connected, err)
	}
	listResp, err := h.ListProviders()
	if err != nil || len(listResp.Providers) != 0 {
		t.Fatalf("sharing-disabled connection must not expose provider in provider.list: %+v err=%v", listResp, err)
	}
	if _, _, err := p.OAuth().EnsureAccessToken(context.Background()); !errors.Is(err, ErrSharingDisabled) {
		t.Fatalf("expected ErrSharingDisabled from EnsureAccessToken, got %v", err)
	}
}

func TestPR_A1DiscoverySameOriginAndLegacyV1Normalization(t *testing.T) {
	// 1. 跨源 HTTPS 端点必须被 validateOIDCEndpoint 拒绝。
	if err := validateOIDCEndpoint("https://evil.openai.com/oauth/token", defaultChatGPTIssuer); err == nil {
		t.Fatal("expected cross-origin https endpoint rejected")
	}
	if err := validateOIDCEndpoint("https://auth.openai.com:443/oauth/token", defaultChatGPTIssuer); err != nil {
		t.Fatalf("expected canonical default port accepted, got %v", err)
	}
	if isValidIssuedClientID(chatGPTDynamicClientID) {
		t.Fatal("dynamic_agent_client must never be treated as valid issued client_id")
	}

	// 2. 旧版 v1 存盘在加载边界自动归一化为 StatusConnected + 共享 scope；但 dynamic_agent_client 视为无效。
	store := newMemSecretStore()
	mgr := NewOAuthManager(OAuthConfig{Store: store})
	sealedAT, _ := store.Seal(context.Background(), "v1-at")
	sealedRT, _ := store.Seal(context.Background(), "v1-rt")
	if err := store.Set(context.Background(), authStoreKey, map[string]any{
		"version":            1,
		"agentHostId":        "urn:uuid:11111111-2222-4333-8444-555555555555",
		"clientId":           "oaiapp_legacy_1",
		"sealedAccessToken":  sealedAT,
		"sealedRefreshToken": sealedRT,
		"expiresAt":          time.Now().Add(time.Hour).Unix(),
		"enabled":            true,
	}); err != nil {
		t.Fatal(err)
	}
	st, connected, err := mgr.Load(context.Background())
	if err != nil || !connected || !st.IsUsable() || st.Status != StatusConnected {
		t.Fatalf("v1 record normalization failed: %+v conn=%v err=%v", st, connected, err)
	}

	// dynamic_agent_client 作为旧 clientId 绝不得判为已连接。
	if err := store.Set(context.Background(), authStoreKey, map[string]any{
		"version":           1,
		"agentHostId":       "urn:uuid:11111111-2222-4333-8444-555555555555",
		"clientId":          chatGPTDynamicClientID,
		"sealedAccessToken": sealedAT,
		"enabled":           true,
	}); err != nil {
		t.Fatal(err)
	}
	_, connected, err = mgr.Load(context.Background())
	if err != nil || connected {
		t.Fatalf("dynamic_agent_client record must not be connected: conn=%v err=%v", connected, err)
	}
}

func TestPR_A2PendingRefreshCheckpointSurvivesJWKSOutageAndRestart(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-pr"
	store := newMemSecretStore()

	nowMu := sync.Mutex{}
	now := time.Unix(1750000000, 0)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	var (
		mu           sync.Mutex
		jwksOutage   = true
		refreshCalls int
		lastRT       string
	)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                srv.URL,
				AuthorizationEndpoint: srv.URL + "/authorize",
				TokenEndpoint:         srv.URL + "/oauth/token",
				RevocationEndpoint:    srv.URL + "/oauth/revoke",
				JWKSURI:               srv.URL + "/jwks.json",
			})
		case "/jwks.json":
			mu.Lock()
			down := jwksOutage
			mu.Unlock()
			if down {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&priv.PublicKey, kid)}})
		case "/oauth/token":
			_ = r.ParseForm()
			mu.Lock()
			refreshCalls++
			callNum := refreshCalls
			lastRT = r.Form.Get("refresh_token")
			mu.Unlock()
			curSec := getNow().Unix()
			if callNum == 1 {
				// 首次刷新返回带新 id_token 的轮转令牌，此时 JWKS 处于 503 故障期。
				idTok := signRS256JWT(t, priv, kid, map[string]any{
					"iss":   srv.URL,
					"sub":   "sub-pr",
					"aud":   "oaiapp_pr",
					"email": "updated@example.com",
					"iat":   curSec,
					"exp":   curSec + 1800,
				})
				_ = json.NewEncoder(w).Encode(oauthTokenResponse{
					AccessToken:  "rotated-at-1",
					RefreshToken: "rotated-rt-1",
					IDToken:      idTok,
					TokenType:    "Bearer",
					Scope:        chatGPTScopes,
					ExpiresIn:    1800,
				})
				return
			}
			// 第二次刷新必须使用从检查点恢复出来的 rotated-rt-1。
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  "rotated-at-2",
				RefreshToken: "rotated-rt-2",
				TokenType:    "Bearer",
				Scope:        chatGPTScopes,
				ExpiresIn:    3600,
			})
		}
	}))
	defer srv.Close()

	mgr1 := NewOAuthManager(OAuthConfig{
		IssuerURL:  srv.URL,
		HTTPClient: srv.Client(),
		Store:      store,
		Now:        getNow,
	})
	if err := mgr1.SaveState(context.Background(), AuthState{
		Status:       StatusConnected,
		AgentHostID:  newAgentHostUUID(),
		ClientID:     "oaiapp_pr",
		AccessToken:  "old-at",
		RefreshToken: "old-rt",
		ExpiresAt:    getNow().Unix() + 10,
		TTLSeconds:   3600,
		Scopes:       []string{chatGPTSharingScope, "offline_access"},
		AccountSub:   "sub-pr",
		AccountEmail: "old@example.com",
		TokenURL:     srv.URL + "/oauth/token",
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. JWKS 503 时：返回 ErrIdentityVerifyUnavailable（映射为可重试 CodeBusy），绝不吐出未验签令牌，同时密文落盘 PendingRefresh。
	if _, _, err := mgr1.EnsureAccessToken(context.Background()); !errors.Is(err, ErrIdentityVerifyUnavailable) {
		t.Fatalf("expected ErrIdentityVerifyUnavailable during JWKS outage, got %v", err)
	}
	var perr *pluginapi.Error
	if !errors.As(mapTokenError(ErrIdentityVerifyUnavailable), &perr) || perr.Code != pluginapi.CodeBusy || !perr.Retryable {
		t.Fatalf("ErrIdentityVerifyUnavailable must map to retryable CodeBusy")
	}
	rawDisk := store.rawString(authStoreKey)
	if strings.Contains(rawDisk, "rotated-at-1") || strings.Contains(rawDisk, "rotated-rt-1") {
		t.Fatalf("pending refresh secrets leaked in plaintext: %s", rawDisk)
	}
	stPending, connected, err := mgr1.Load(context.Background())
	if err != nil || !connected || stPending.PendingRefresh == nil || stPending.AccessToken != "old-at" {
		t.Fatalf("expected encrypted PendingRefresh checkpoint preserving old access token: %+v conn=%v err=%v", stPending, connected, err)
	}

	// 2. 模拟故障持续超过 1 小时（原 id_token 与 rotated-at-1 均已过期），随后新建插件实例（模拟进程重启）并恢复 JWKS。
	advance(2 * time.Hour)
	mu.Lock()
	jwksOutage = false
	mu.Unlock()

	mgr2 := NewOAuthManager(OAuthConfig{
		IssuerURL:  srv.URL,
		HTTPClient: srv.Client(),
		Store:      store,
		Now:        getNow,
	})
	// 按 receivedAt 完成历史 id_token 验签并提升检查点，但不发出已过期的 rotated-at-1，返回可重试 ErrRefreshNotReady。
	if _, _, err := mgr2.EnsureAccessToken(context.Background()); !errors.Is(err, ErrRefreshNotReady) {
		t.Fatalf("expected ErrRefreshNotReady after recovering expired pending access token, got %v", err)
	}
	mu.Lock()
	callsAfterRecover := refreshCalls
	mu.Unlock()
	if callsAfterRecover != 1 {
		t.Fatalf("checkpoint recovery must not call /oauth/token again, got %d", callsAfterRecover)
	}
	stRecovered, connected, err := mgr2.Load(context.Background())
	if err != nil || !connected || stRecovered.PendingRefresh != nil || stRecovered.RefreshToken != "rotated-rt-1" || stRecovered.AccountEmail != "updated@example.com" {
		t.Fatalf("expected checkpoint promoted to verified state: %+v conn=%v err=%v", stRecovered, connected, err)
	}

	// 3. 下一次请求用已恢复的 rotated-rt-1 顺利刷新出 rotated-at-2。
	tok, _, err := mgr2.EnsureAccessToken(context.Background())
	if err != nil || tok != "rotated-at-2" {
		t.Fatalf("expected follow-up refresh with recovered refresh_token to return rotated-at-2, got %q err=%v", tok, err)
	}
	mu.Lock()
	gotLastRT := lastRT
	mu.Unlock()
	if gotLastRT != "rotated-rt-1" {
		t.Fatalf("expected second refresh to use rotated-rt-1, got %q", gotLastRT)
	}
}

func TestPR_A2PendingRefreshMismatchMarksReauthRequired(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-mismatch"
	store := newMemSecretStore()
	paused := false

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                srv.URL,
				AuthorizationEndpoint: srv.URL + "/authorize",
				TokenEndpoint:         srv.URL + "/oauth/token",
				JWKSURI:               srv.URL + "/jwks.json",
			})
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&priv.PublicKey, kid)}})
		case "/oauth/token":
			nowSec := time.Now().Unix()
			idTok := signRS256JWT(t, priv, kid, map[string]any{
				"iss": srv.URL,
				"sub": "sub-other-person",
				"aud": "oaiapp_mm",
				"iat": nowSec,
				"exp": nowSec + 3600,
			})
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  "at-bad",
				RefreshToken: "rt-bad",
				IDToken:      idTok,
				TokenType:    "Bearer",
				Scope:        chatGPTScopes,
				ExpiresIn:    3600,
			})
		}
	}))
	defer srv.Close()

	mgr := NewOAuthManager(OAuthConfig{
		IssuerURL:    srv.URL,
		HTTPClient:   srv.Client(),
		Store:        store,
		OnAutoPaused: func(context.Context) { paused = true },
	})
	if err := mgr.SaveState(context.Background(), AuthState{
		Status:       StatusConnected,
		AgentHostID:  newAgentHostUUID(),
		ClientID:     "oaiapp_mm",
		AccessToken:  "old-at",
		RefreshToken: "old-rt",
		ExpiresAt:    time.Now().Unix() + 10,
		TTLSeconds:   3600,
		Scopes:       []string{chatGPTSharingScope, "offline_access"},
		AccountSub:   "sub-expected",
		AccountEmail: "keep@example.com",
		TokenURL:     srv.URL + "/oauth/token",
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := mgr.EnsureAccessToken(context.Background()); !errors.Is(err, ErrAccountMismatch) {
		t.Fatalf("expected ErrAccountMismatch, got %v", err)
	}
	if !paused {
		t.Fatal("expected OnAutoPaused invoked on refreshed subject mismatch")
	}
	st, connected, err := mgr.Load(context.Background())
	if err != nil || connected || st.Status != StatusReauthRequired || st.AccessToken != "" || st.RefreshToken != "" || st.PendingRefresh != nil {
		t.Fatalf("expected credentials cleared and StatusReauthRequired: %+v conn=%v err=%v", st, connected, err)
	}
	if st.ClientID != "oaiapp_mm" || st.AccountEmail != "keep@example.com" {
		t.Fatalf("expected ClientID and AccountEmail preserved for reconnect: %+v", st)
	}
}

func TestPR_A2EarliestRefreshAtAllPermanentCodesAndRevokeRetry(t *testing.T) {
	// 1. earliest_refresh_at：未到窗口且未硬过期直接复用旧 token；已硬过期返回 ErrRefreshNotReady，0 次上游请求。
	now := time.Unix(1750000000, 0)
	nowFn := func() time.Time { return now }
	upstreamHits := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	store := newMemSecretStore()
	mgr := NewOAuthManager(OAuthConfig{IssuerURL: srv.URL, HTTPClient: srv.Client(), Store: store, Now: nowFn})
	if err := mgr.SaveState(context.Background(), AuthState{
		Status:            StatusConnected,
		AgentHostID:       newAgentHostUUID(),
		ClientID:          "oaiapp_ear",
		AccessToken:       "still-valid-at",
		RefreshToken:      "rt-ear",
		ExpiresAt:         now.Unix() + 30,
		TTLSeconds:        3600,
		EarliestRefreshAt: now.Unix() + 120,
		Scopes:            []string{chatGPTSharingScope, "offline_access"},
		TokenURL:          srv.URL + "/oauth/token",
		Enabled:           true,
	}); err != nil {
		t.Fatal(err)
	}
	tok, _, err := mgr.EnsureAccessToken(context.Background())
	if err != nil || tok != "still-valid-at" || upstreamHits != 0 {
		t.Fatalf("expected existing unexpired token reused before earliest_refresh_at: tok=%q hits=%d err=%v", tok, upstreamHits, err)
	}
	now = now.Add(45 * time.Second)
	if _, _, err := mgr.EnsureAccessToken(context.Background()); !errors.Is(err, ErrRefreshNotReady) || upstreamHits != 0 {
		t.Fatalf("expected ErrRefreshNotReady without calling upstream: hits=%d err=%v", upstreamHits, err)
	}

	// 2. 验证官方 6 个刷新永久失效码（含嵌套 JSON）全部被识别，普通 401 / invalid_client 不触发误清。
	for _, body := range []string{
		`{"error":"invalid_grant"}`,
		`{"error":"invalid_refresh_token"}`,
		`{"error":"token_expired"}`,
		`{"error":"refresh_token_expired"}`,
		`{"error":"refresh_token_invalidated"}`,
		`{"error":"refresh_token_reused"}`,
		`{"error":{"code":"refresh_token_reused"}}`,
		`{"detail":{"code":"invalid_grant"}}`,
	} {
		if !isPermanentRefreshError(body) {
			t.Fatalf("expected %s recognized as permanent refresh error", body)
		}
	}
	for _, body := range []string{
		``,
		`{"error":"invalid_client"}`,
		`{"error":"unauthorized_client"}`,
		`{"error":"server_error"}`,
	} {
		if isPermanentRefreshError(body) {
			t.Fatalf("expected %s NOT recognized as permanent refresh error", body)
		}
	}

	// 3. 吊销优先使用 PendingRefresh.RefreshToken，遇 500 重试 1 次；2 次均失败时仍清空本地凭据并返回 ErrRevocationUnconfirmed。
	var (
		revMu       sync.Mutex
		revAttempts int
		revToken    string
	)
	var revSrv *httptest.Server
	revSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		revMu.Lock()
		revAttempts++
		revToken = r.Form.Get("token")
		revMu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer revSrv.Close()

	revStore := newMemSecretStore()
	revMgr := NewOAuthManager(OAuthConfig{IssuerURL: revSrv.URL, HTTPClient: revSrv.Client(), Store: revStore})
	if err := revMgr.SaveState(context.Background(), AuthState{
		Status:       StatusConnected,
		AgentHostID:  newAgentHostUUID(),
		ClientID:     "oaiapp_rev",
		AccessToken:  "old-at",
		RefreshToken: "old-rt",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		Scopes:       []string{chatGPTSharingScope, "offline_access"},
		RevokeURL:    revSrv.URL + "/oauth/revoke",
		PendingRefresh: &PendingRefresh{
			AccessToken:  "pending-at",
			RefreshToken: "pending-rt",
			ExpiresAt:    time.Now().Add(time.Hour).Unix(),
			Scopes:       []string{chatGPTSharingScope, "offline_access"},
			IDToken:      "pending-id",
			ReceivedAt:   time.Now().UnixMilli(),
		},
		Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := revMgr.RevokeAndClear(context.Background()); !errors.Is(err, ErrRevocationUnconfirmed) {
		t.Fatalf("expected ErrRevocationUnconfirmed on double 500 revoke, got %v", err)
	}
	revMu.Lock()
	gotAttempts, gotRevTok := revAttempts, revToken
	revMu.Unlock()
	if gotAttempts != 2 || gotRevTok != "pending-rt" {
		t.Fatalf("expected 2 revoke attempts using pending-rt, got attempts=%d token=%q", gotAttempts, gotRevTok)
	}
	afterRev, connAfterRev, err := revMgr.Load(context.Background())
	if err != nil || connAfterRev || afterRev.Status != StatusDisconnected || afterRev.RefreshToken != "" || afterRev.PendingRefresh != nil {
		t.Fatalf("local credentials must be cleared even if remote revoke fails: %+v conn=%v err=%v", afterRev, connAfterRev, err)
	}
	if afterRev.ClientID != "oaiapp_rev" {
		t.Fatalf("expected ClientID preserved on disconnect for future reconnect, got %+v", afterRev)
	}
}

func TestPR_A3ModelDiscoveryMergeCancelAuthAndAllUIStates(t *testing.T) {
	// 1. FetchModels 仅保留 visibility=="list"，校验字段边界，并与已有自定义模型合并保留参数、全 0 定价。
	var apiSrv *httptest.Server
	apiSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("authorization") != "Bearer test-models-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{
			"models": [
				{"slug": "gpt-5.4", "display_name": "GPT-5.4", "visibility": "list"},
				{"slug": "o4-mini", "display_name": "o4-mini", "visibility": "list"},
				{"slug": "gpt-6.1-sol", "display_name": "GPT-6.1 Sol", "visibility": "list", "context_window": 500000, "supported_reasoning_levels": [{"effort": "low"}, {"effort": "high"}], "input_modalities": ["text", "image"]},
				{"slug": "internal-hidden", "display_name": "Hidden", "visibility": "hide"}
			]
		}`))
	}))
	defer apiSrv.Close()

	discovered, err := FetchModels(context.Background(), apiSrv.Client(), apiSrv.URL, "test-models-token")
	if err != nil || len(discovered) != 3 || discovered[0].Slug != "gpt-5.4" || discovered[1].Slug != "o4-mini" || discovered[2].Slug != "gpt-6.1-sol" {
		t.Fatalf("unexpected discovered models: %+v err=%v", discovered, err)
	}
	if discovered[2].ContextWindow != 500000 || len(discovered[2].ThinkingLevels) != 2 || discovered[2].SupportsImages == nil || !*discovered[2].SupportsImages {
		t.Fatalf("expected upstream context_window/reasoning/modalities parsed, got %+v", discovered[2])
	}
	merged := MergeDiscoveredModels([]ProviderModel{
		{
			ModelID:         "gpt-5.4",
			Name:            "Custom GPT-5.4",
			ContextWindow:   500000,
			MaxOutputTokens: 64000,
			Pricing:         &ModelPricing{Input: 10, Output: 20},
		},
		{
			// 模拟旧版插件硬编码 128k/32k 存量兜底：同步时必须清零，交给上游值或宿主模型目录补齐。
			ModelID:         "o4-mini",
			Name:            "o4-mini",
			ContextWindow:   128000,
			MaxOutputTokens: 32768,
		},
	}, discovered)
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged models, got %d", len(merged))
	}
	if merged[0].Name != "Custom GPT-5.4" || merged[0].ContextWindow != 500000 || merged[0].Pricing.Input != 0 {
		t.Fatalf("existing model customizations lost or non-zero pricing: %+v", merged[0])
	}
	if merged[1].ModelID != "o4-mini" || merged[1].ContextWindow != 0 || merged[1].MaxOutputTokens != 0 || merged[1].Pricing.Input != 0 {
		t.Fatalf("o4-mini without upstream context_window must clear legacy 128k fallback for host catalog enrichment: %+v", merged[1])
	}
	if merged[2].ModelID != "gpt-6.1-sol" || merged[2].ContextWindow != 500000 || !merged[2].SupportsThinking || !merged[2].SupportsImages || merged[2].Pricing.Input != 0 {
		t.Fatalf("gpt-6.1-sol should preserve upstream 500k context and capabilities: %+v", merged[2])
	}
	// 用户经设置页显式保存的 128k/32k（CustomSpecs=true）绝不能被当成旧兜底清零。
	custom128k := MergeDiscoveredModels([]ProviderModel{{
		ModelID:         "o4-mini",
		Name:            "o4-mini",
		ContextWindow:   128000,
		MaxOutputTokens: 32768,
		CustomSpecs:     true,
	}}, []DiscoveredModel{{Slug: "o4-mini", DisplayName: "o4-mini"}})
	if len(custom128k) != 1 || custom128k[0].ContextWindow != 128000 {
		t.Fatalf("explicit user CustomSpecs must not be cleared: %+v", custom128k)
	}

	// 异常模型目录（缺 models 字段）必须返回错误而非静默清空。
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"}]}`))
	}))
	defer badSrv.Close()
	if _, err := FetchModels(context.Background(), badSrv.Client(), badSrv.URL, "tok"); err == nil {
		t.Fatal("expected FetchModels error when models array is missing")
	}

	// 2. 端到端测试：cancel_auth 立即取消等待中的授权；随后授权成功自动同步模型；sync_models 手动同步也可工作。
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-a3"
	var (
		mu             sync.Mutex
		lastNonce      string
		blockAuth      = true
		browserOpened  = make(chan struct{}, 2)
		enableSharingQ url.Values
	)
	var oauthSrv *httptest.Server
	oauthSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                oauthSrv.URL,
				AuthorizationEndpoint: oauthSrv.URL + "/authorize",
				TokenEndpoint:         oauthSrv.URL + "/oauth/token",
				JWKSURI:               oauthSrv.URL + "/jwks.json",
			})
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&priv.PublicKey, kid)}})
		case "/oauth/token":
			mu.Lock()
			wantNonce := lastNonce
			mu.Unlock()
			nowSec := time.Now().Unix()
			idTok := signRS256JWT(t, priv, kid, map[string]any{
				"iss":   oauthSrv.URL,
				"sub":   "sub-a3",
				"aud":   "oaiapp_a3",
				"nonce": wantNonce,
				"email": "a3@example.com",
				"iat":   nowSec,
				"exp":   nowSec + 3600,
			})
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  "test-models-token",
				RefreshToken: "rt-a3",
				IDToken:      idTok,
				TokenType:    "Bearer",
				Scope:        chatGPTScopes,
				ExpiresIn:    3600,
			})
		}
	}))
	defer oauthSrv.Close()

	p, err := New(Options{
		IssuerURL:   oauthSrv.URL,
		APIBaseURL:  apiSrv.URL,
		HTTPClient:  oauthSrv.Client(),
		AuthTimeout: 10 * time.Second,
		OpenBrowser: func(_ context.Context, authURL string) error {
			u, _ := url.Parse(authURL)
			q := u.Query()
			mu.Lock()
			lastNonce = q.Get("nonce")
			shouldBlock := blockAuth
			if q.Get("prompt") == "consent" {
				enableSharingQ = q
			}
			mu.Unlock()
			select {
			case browserOpened <- struct{}{}:
			default:
			}
			if shouldBlock {
				return nil
			}
			go func() {
				resp, gerr := http.Get(q.Get("redirect_uri") + "?code=c-a3&client_id=oaiapp_a3&state=" + url.QueryEscape(q.Get("state")))
				if gerr == nil {
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := plugintest.New(t, p.Server(), plugintest.WithCapabilities(
		pluginapi.CapSecretsSeal,
		pluginapi.CapSecretsUnseal,
		pluginapi.CapStoreRead,
		pluginapi.CapStoreWrite,
	))

	// 发起 connect 后卡住等待回调，点击 cancel_auth 立即取消且不残留 lastErr。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsSlotID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  "connect",
		Payload:   makeUIActionEventPayload(t, "connect", "0123456789abcdef", nil),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-browserOpened:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for browser open")
	}
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsSlotID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  "cancel_auth",
		Payload:   makeUIActionEventPayload(t, "cancel_auth", "", nil),
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.busyOp == busyNone
	}, "busy cleared after cancel_auth")
	p.mu.Lock()
	cancelErr := p.lastErr
	p.mu.Unlock()
	if cancelErr != "" {
		t.Fatalf("cancel_auth should not leave error banner: %q", cancelErr)
	}

	// 允许回调完成：自动触发模型同步，provider.list 返回同步后的 2 个模型。
	mu.Lock()
	blockAuth = false
	mu.Unlock()
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsSlotID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  "enable_sharing",
		Payload:   makeUIActionEventPayload(t, "enable_sharing", "0123456789abcdef", nil),
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		for _, ch := range h.ProviderChanges() {
			if ch.Reason == "models_synced" {
				return true
			}
		}
		return false
	}, "auto models_synced after sign-in")

	mu.Lock()
	gotPrompt := enableSharingQ.Get("prompt")
	mu.Unlock()
	if gotPrompt != "consent" {
		t.Fatalf("enable_sharing must send prompt=consent, got %q", gotPrompt)
	}
	listResp, err := h.ListProviders()
	if err != nil || len(listResp.Providers) != 1 || len(listResp.Providers[0].Models) != 3 {
		t.Fatalf("expected 3 synced models in provider.list, got %+v err=%v", listResp, err)
	}

	// 3. 验证全部设置页状态在双语下均通过 uischema.Document.Validate() 且文档大小 < 16 KiB。
	extraCases := []struct {
		name string
		view SettingsViewState
	}{
		{
			name: "disconnected-with-saved-client",
			view: SettingsViewState{
				State: AuthState{Status: StatusDisconnected, ClientID: "oaiapp_prev", AccountEmail: "prev@example.com"},
			},
		},
		{
			name: "reauth-required",
			view: SettingsViewState{
				State: AuthState{Status: StatusReauthRequired, ClientID: "oaiapp_old", AccountEmail: "old@example.com"},
			},
		},
		{
			name: "sharing-off",
			view: SettingsViewState{
				State:     AuthState{Status: StatusConnected, ClientID: "oaiapp_ns", AccountSub: "sub-1", AccountEmail: "ns@example.com", Scopes: []string{"openid", "profile", "email"}},
				Connected: true,
			},
		},
		{
			name: "connected-usable-with-sync",
			view: SettingsViewState{
				State:     AuthState{Status: StatusConnected, ClientID: "oaiapp_ok", AccountSub: "sub-1", AccountEmail: "ok@example.com", Scopes: []string{chatGPTSharingScope}, Enabled: true, Models: DefaultModels()},
				Connected: true,
			},
		},
		{
			name: "busy-cancellable",
			view: SettingsViewState{BusyOp: busyAuthorizing},
		},
	}
	for _, locale := range []string{pluginapi.LocaleZhHans, pluginapi.LocaleEn} {
		for _, tc := range extraCases {
			doc := BuildSettingsDocument(locale, tc.view)
			if err := doc.Validate(); err != nil {
				t.Fatalf("BuildSettingsDocument(%s, %s) failed Validate: %v", locale, tc.name, err)
			}
			raw, _ := json.Marshal(doc)
			if len(raw) > 16*1024 {
				t.Fatalf("settings document too large (%d bytes) for %s/%s", len(raw), locale, tc.name)
			}
		}
	}
}

type failingSecretStore struct {
	*memSecretStore
	failGet    error
	failSet    error
	failUnseal error
}

func (s *failingSecretStore) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	if s.failGet != nil {
		return nil, false, s.failGet
	}
	return s.memSecretStore.Get(ctx, key)
}

func (s *failingSecretStore) Set(ctx context.Context, key string, value any) error {
	if s.failSet != nil {
		return s.failSet
	}
	return s.memSecretStore.Set(ctx, key, value)
}

func (s *failingSecretStore) Unseal(ctx context.Context, sealed string) (string, error) {
	if s.failUnseal != nil {
		return "", s.failUnseal
	}
	return s.memSecretStore.Unseal(ctx, sealed)
}

func TestCodexRegressionDisconnectPreservesStoreOnReadErrorAndJWKSMissingKey(t *testing.T) {
	// 1. RevokeAndClear 在存储读取/解密失败时必须直接报错返回，绝不覆盖或清空本地可恢复凭据。
	baseStore := newMemSecretStore()
	mgr := NewOAuthManager(OAuthConfig{Store: baseStore})
	if err := mgr.SaveState(context.Background(), AuthState{
		Status:       StatusConnected,
		AgentHostID:  newAgentHostUUID(),
		ClientID:     "oaiapp_keep",
		AccessToken:  "at-keep",
		RefreshToken: "rt-keep",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		Scopes:       []string{chatGPTSharingScope, "offline_access"},
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}
	beforeRaw := baseStore.rawString(authStoreKey)

	failStore := &failingSecretStore{memSecretStore: baseStore, failUnseal: errors.New("keychain temporarily locked")}
	failMgr := NewOAuthManager(OAuthConfig{Store: failStore})
	if err := failMgr.RevokeAndClear(context.Background()); err == nil || !strings.Contains(err.Error(), "keychain temporarily locked") {
		t.Fatalf("expected RevokeAndClear to fail on unseal error, got %v", err)
	}
	if afterRaw := baseStore.rawString(authStoreKey); afterRaw != beforeRaw {
		t.Fatalf("RevokeAndClear corrupted stored credentials on read error: before=%s after=%s", beforeRaw, afterRaw)
	}

	// 2. JWKS 缺少 kid 或公钥畸形时必须归类为可重试 ErrIdentityVerifyUnavailable，保住 PendingRefresh；
	// 仅当匹配合法公钥且签名为伪造时才判 ErrOAuthInvalidToken。
	privA, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privB, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu       sync.Mutex
		jwksMode = "missing-kid"
	)
	var jwksSrv *httptest.Server
	jwksSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		mode := jwksMode
		mu.Unlock()
		switch mode {
		case "missing-kid":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&privA.PublicKey, "other-kid")}})
		case "malformed-key":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{{Kty: "RSA", Kid: "kid-1", Alg: "RS256", Use: "sig", N: "!!!bad!!!", E: "AQAB"}}})
		case "wrong-key":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&privB.PublicKey, "kid-1")}})
		}
	}))
	defer jwksSrv.Close()

	now := time.Now()
	idTok := signRS256JWT(t, privA, "kid-1", map[string]any{
		"iss": jwksSrv.URL,
		"sub": "sub-1",
		"aud": "oaiapp_1",
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	})

	if _, err := verifyIDToken(context.Background(), jwksSrv.Client(), idTok, jwksSrv.URL, "oaiapp_1", jwksSrv.URL+"/jwks.json", "", now); !errors.Is(err, ErrIdentityVerifyUnavailable) {
		t.Fatalf("missing kid must return ErrIdentityVerifyUnavailable, got %v", err)
	}
	mu.Lock()
	jwksMode = "malformed-key"
	mu.Unlock()
	if _, err := verifyIDToken(context.Background(), jwksSrv.Client(), idTok, jwksSrv.URL, "oaiapp_1", jwksSrv.URL+"/jwks.json", "", now); !errors.Is(err, ErrIdentityVerifyUnavailable) {
		t.Fatalf("malformed jwk must return ErrIdentityVerifyUnavailable, got %v", err)
	}
	mu.Lock()
	jwksMode = "wrong-key"
	mu.Unlock()
	if _, err := verifyIDToken(context.Background(), jwksSrv.Client(), idTok, jwksSrv.URL, "oaiapp_1", jwksSrv.URL+"/jwks.json", "", now); !errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("bad signature against valid key must return ErrOAuthInvalidToken, got %v", err)
	}
}

func TestCodexRegressionDiscoveryCacheHostIDPersistSwitchPendingAndRefreshEdgeCases(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-edge"
	store := newMemSecretStore()

	var (
		mu             sync.Mutex
		discHits       int
		discFailOnce   = true
		lastNonce      string
		authReqs       []url.Values
		tokenBehavior  = "ok"
		stateChanged   []string
		failNextReturn = false
	)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			mu.Lock()
			discHits++
			shouldFail := discFailOnce
			discFailOnce = false
			mu.Unlock()
			if shouldFail {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                srv.URL,
				AuthorizationEndpoint: srv.URL + "/authorize",
				TokenEndpoint:         srv.URL + "/oauth/token",
				RevocationEndpoint:    srv.URL + "/oauth/revoke",
				JWKSURI:               srv.URL + "/jwks.json",
			})
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&priv.PublicKey, kid)}})
		case "/oauth/token":
			_ = r.ParseForm()
			mu.Lock()
			beh := tokenBehavior
			wantNonce := lastNonce
			mu.Unlock()
			cid := r.Form.Get("client_id")
			nowSec := time.Now().Unix()
			switch beh {
			case "fail-exchange":
				http.Error(w, `{"error":"temporarily_unavailable"}`, http.StatusServiceUnavailable)
			case "zero-expires":
				_ = json.NewEncoder(w).Encode(oauthTokenResponse{
					AccessToken:  "at-zero",
					RefreshToken: "rt-zero",
					TokenType:    "Bearer",
					Scope:        chatGPTScopes,
					ExpiresIn:    0,
				})
			case "bad-earliest-and-revoke-sharing":
				_, _ = w.Write([]byte(`{"access_token":"at-noshare","refresh_token":"rt-noshare","token_type":"Bearer","scope":"openid profile email offline_access","expires_in":3600,"earliest_refresh_at":"not-a-timestamp"}`))
			case "plain-401":
				http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			default:
				idTok := signRS256JWT(t, priv, kid, map[string]any{
					"iss":   srv.URL,
					"sub":   "sub-" + cid,
					"aud":   cid,
					"nonce": wantNonce,
					"email": cid + "@example.com",
					"iat":   nowSec,
					"exp":   nowSec + 3600,
				})
				_ = json.NewEncoder(w).Encode(oauthTokenResponse{
					AccessToken:  "at-" + cid,
					RefreshToken: "rt-" + cid,
					IDToken:      idTok,
					TokenType:    "Bearer",
					Scope:        chatGPTScopes,
					ExpiresIn:    3600,
				})
			}
		case "/oauth/revoke":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	mgr := NewOAuthManager(OAuthConfig{
		IssuerURL:  srv.URL,
		HTTPClient: srv.Client(),
		Store:      store,
		OnStateChanged: func(_ context.Context, reason string) {
			mu.Lock()
			stateChanged = append(stateChanged, reason)
			mu.Unlock()
		},
		OpenBrowser: func(_ context.Context, authURL string) error {
			u, _ := url.Parse(authURL)
			q := u.Query()
			mu.Lock()
			authReqs = append(authReqs, q)
			lastNonce = q.Get("nonce")
			shouldCancel := failNextReturn
			failNextReturn = false
			mu.Unlock()
			if shouldCancel {
				return context.Canceled
			}
			cbURL := q.Get("redirect_uri") + "?code=c1&state=" + url.QueryEscape(q.Get("state"))
			if q.Get("client_id") == chatGPTDynamicClientID {
				cbURL += "&client_id=oaiapp_dyn_" + string(rune('a'+len(authReqs)))
			}
			go func() {
				if resp, gerr := http.Get(cbURL); gerr == nil {
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})

	// 1. 首次 Discovery 502 失败不被缓存，第二次自动重试成功并缓存（后续操作不再重复请求 Discovery）。
	if _, err := mgr.discover(context.Background()); err == nil {
		t.Fatal("expected initial discovery 502 to fail")
	}
	if _, err := mgr.discover(context.Background()); err != nil {
		t.Fatalf("expected discovery retry to succeed, got %v", err)
	}

	// 2. 首次授权即使打开浏览器被取消，也必须在打开浏览器前持久化稳定的 AgentHostID。
	mu.Lock()
	failNextReturn = true
	mu.Unlock()
	if _, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{Mode: AuthModeConnect}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	stAfterCancel, _, err := mgr.Load(context.Background())
	if err != nil || stAfterCancel.AgentHostID == "" {
		t.Fatalf("expected AgentHostID persisted before browser launch: %+v err=%v", stAfterCancel, err)
	}

	// 3. 完成首登，再以 AuthModeSwitchAccount 发起换号但换码失败：必须持久化 PendingClientID+PendingAuthMode，
	// 下次同模式换号重试必须复用 PendingClientID，且远端吊销失败时设置 RevokeUnconfirmed=true。
	first, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{Mode: AuthModeConnect})
	if err != nil || first.AgentHostID != stAfterCancel.AgentHostID {
		t.Fatalf("first connect failed or rotated AgentHostID unexpectedly: %+v err=%v", first, err)
	}
	mu.Lock()
	tokenBehavior = "fail-exchange"
	mu.Unlock()
	if _, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{Mode: AuthModeSwitchAccount}); err == nil {
		t.Fatal("expected switch-account exchange failure")
	}
	stAfterSwitchFail, _, _ := mgr.Load(context.Background())
	if stAfterSwitchFail.PendingClientID == "" || stAfterSwitchFail.PendingAuthMode != AuthModeSwitchAccount {
		t.Fatalf("expected PendingClientID & PendingAuthMode saved on failed switch: %+v", stAfterSwitchFail)
	}
	mu.Lock()
	tokenBehavior = "ok"
	mu.Unlock()
	switched, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{Mode: AuthModeSwitchAccount})
	if err != nil {
		t.Fatalf("switch-account retry failed: %v", err)
	}
	if switched.ClientID != stAfterSwitchFail.PendingClientID || !switched.RevokeUnconfirmed {
		t.Fatalf("expected reused PendingClientID and RevokeUnconfirmed=true, got %+v", switched)
	}

	// 4. 刷新边界：HTTP 401 + invalid_client 不得误清凭据；expires_in<=0 被拒；
	// 畸形 earliest_refresh_at 被忽略不阻断刷新；刷新后 scope 失去共享权限触发 OnStateChanged。
	switched.ExpiresAt = time.Now().Unix() + 10
	if err := mgr.SaveState(context.Background(), switched); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	tokenBehavior = "plain-401"
	mu.Unlock()
	if _, _, err := mgr.EnsureAccessToken(context.Background()); err == nil || errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("invalid_client 401 must not trigger permanent ErrOAuthInvalidToken wipe, got %v", err)
	}
	stStillAlive, connAlive, _ := mgr.Load(context.Background())
	if !connAlive || stStillAlive.RefreshToken == "" {
		t.Fatalf("invalid_client 401 must preserve credentials: %+v conn=%v", stStillAlive, connAlive)
	}

	mu.Lock()
	tokenBehavior = "zero-expires"
	mu.Unlock()
	if _, _, err := mgr.EnsureAccessToken(context.Background()); !errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("expires_in=0 must be rejected as ErrOAuthInvalidToken, got %v", err)
	}

	mu.Lock()
	tokenBehavior = "bad-earliest-and-revoke-sharing"
	mu.Unlock()
	if _, _, err := mgr.EnsureAccessToken(context.Background()); !errors.Is(err, ErrSharingDisabled) {
		t.Fatalf("refresh losing sharing scope with malformed earliest_refresh_at should succeed refresh and return ErrSharingDisabled, got %v", err)
	}
	mu.Lock()
	gotDiscHits := discHits
	gotStateChanges := append([]string(nil), stateChanged...)
	mu.Unlock()
	if gotDiscHits != 2 {
		t.Fatalf("discovery cache should execute only 1 failed + 1 cached hit, got %d", gotDiscHits)
	}
	if len(gotStateChanges) == 0 {
		t.Fatalf("expected OnStateChanged fired when refresh changed sharing scope")
	}
}

func TestCodexRegressionModelsEdgeCasesSyncGenFenceAndUINodeCap(t *testing.T) {
	// 1. FetchModels 忽略畸形隐藏项、按 rune 统计中文展示名、且支持合法空目录（不回退 DefaultModels）。
	longZhName := strings.Repeat("模", 200) // 200 runes (600 UTF-8 bytes)
	emptyCatalog := false
	var apiSrv *httptest.Server
	apiSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if emptyCatalog {
			_, _ = w.Write([]byte(`{"models":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"models": [
				"not-an-object",
				{"slug": "", "display_name": "", "visibility": "hide"},
				{"slug": "gpt-zh", "display_name": "` + longZhName + `", "visibility": "list"}
			]
		}`))
	}))
	defer apiSrv.Close()

	models, err := FetchModels(context.Background(), apiSrv.Client(), apiSrv.URL, "tok")
	if err != nil || len(models) != 1 || models[0].Slug != "gpt-zh" {
		t.Fatalf("FetchModels should skip malformed hidden items and accept 200-rune zh name: %+v err=%v", models, err)
	}
	emptyCatalog = true
	emptyModels, err := FetchModels(context.Background(), apiSrv.Client(), apiSrv.URL, "tok")
	if err != nil || emptyModels == nil || len(emptyModels) != 0 {
		t.Fatalf("FetchModels empty catalog should return non-nil empty slice: %#v err=%v", emptyModels, err)
	}
	mergedEmpty := MergeDiscoveredModels(DefaultModels(), emptyModels)
	if len(mergedEmpty) != 0 {
		t.Fatalf("confirmed empty catalog must clear models instead of keeping defaults: %+v", mergedEmpty)
	}
	if eff := effectiveModels(AuthState{Models: mergedEmpty, ModelsInitialized: true}); len(eff) != 0 {
		t.Fatalf("effectiveModels must not revive DefaultModels once ModelsInitialized=true: %+v", eff)
	}

	// 2. 并发模型同步世代围栏：在途 FetchModels 期间换号后，旧同步结果绝不覆盖新账号模型列表。
	syncStarted := make(chan struct{}, 1)
	releaseSync := make(chan struct{})
	slowModelsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case syncStarted <- struct{}{}:
		default:
		}
		<-releaseSync
		_, _ = w.Write([]byte(`{"models":[{"slug":"stale-old-model","display_name":"Stale","visibility":"list"}]}`))
	}))
	defer slowModelsSrv.Close()

	store := newMemSecretStore()
	p, err := New(Options{
		APIBaseURL: slowModelsSrv.URL,
		HTTPClient: slowModelsSrv.Client(),
		Store:      store,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.OAuth().SaveState(context.Background(), AuthState{
		Status:       StatusConnected,
		AgentHostID:  newAgentHostUUID(),
		ClientID:     "oaiapp_old",
		AccessToken:  "at-old",
		RefreshToken: "rt-old",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		Scopes:       []string{chatGPTSharingScope, "offline_access"},
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}

	syncErrCh := make(chan error, 1)
	go func() {
		_, serr := p.syncModelsNow(context.Background(), nil)
		syncErrCh <- serr
	}()
	<-syncStarted

	// 模拟同步在途发生账号切换（写入新账号状态递增 authGen）。
	if err := p.OAuth().SaveState(context.Background(), AuthState{
		Status:            StatusConnected,
		AgentHostID:       newAgentHostUUID(),
		ClientID:          "oaiapp_new",
		AccessToken:       "at-new",
		RefreshToken:      "rt-new",
		ExpiresAt:         time.Now().Add(time.Hour).Unix(),
		Scopes:            []string{chatGPTSharingScope, "offline_access"},
		Enabled:           true,
		Models:            []ProviderModel{{ModelID: "new-account-model", Name: "New"}},
		ModelsInitialized: true,
	}); err != nil {
		t.Fatal(err)
	}
	close(releaseSync)
	if serr := <-syncErrCh; !errors.Is(serr, context.Canceled) {
		t.Fatalf("stale model sync must abort with context.Canceled, got %v", serr)
	}
	afterSt, _, _ := p.OAuth().Load(context.Background())
	if len(afterSt.Models) != 1 || afterSt.Models[0].ModelID != "new-account-model" {
		t.Fatalf("stale model sync clobbered newer account models: %+v", afterSt.Models)
	}

	// 3. 设置页 UI 校验：150 个模型必须截断保持 <= uischema.MaxNodes(128) 且通过 Validate()；
	// 同步/断开忙碌态不得出现 cancel_auth 按钮。
	many := make([]ProviderModel, 150)
	for i := range many {
		many[i] = ProviderModel{ModelID: "gpt-m-" + string(rune('a'+i%26)) + "-" + strings.Repeat("1", 1), Name: "Model"}
	}
	docLarge := BuildSettingsDocument(pluginapi.LocaleZhHans, SettingsViewState{
		State: AuthState{
			Status:            StatusConnected,
			ClientID:          "oaiapp_big",
			AccountEmail:      "big@example.com",
			Scopes:            []string{chatGPTSharingScope},
			Enabled:           true,
			Models:            many,
			ModelsInitialized: true,
		},
		Connected: true,
	})
	if err := docLarge.Validate(); err != nil {
		t.Fatalf("150-model settings doc must stay within uischema.MaxNodes and pass Validate(): %v", err)
	}
	if docLarge.Nodes[2].Value != "150" {
		t.Fatalf("KPI model count must report full count 150, got %q", docLarge.Nodes[2].Value)
	}

	for _, op := range []busyOpKind{busySyncingModels, busyDisconnecting} {
		docBusy := BuildSettingsDocument(pluginapi.LocaleEn, SettingsViewState{
			State:     AuthState{Status: StatusConnected, ClientID: "oaiapp_b", Scopes: []string{chatGPTSharingScope}, Enabled: true},
			Connected: true,
			BusyOp:    op,
		})
		if err := docBusy.Validate(); err != nil {
			t.Fatalf("busy op %d failed Validate(): %v", op, err)
		}
		raw, _ := json.Marshal(docBusy)
		if strings.Contains(string(raw), `"id":"cancel_auth"`) {
			t.Fatalf("busy op %d must not render cancel_auth button: %s", op, string(raw))
		}
	}
}
