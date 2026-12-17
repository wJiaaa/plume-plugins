// plugin_test.go 验证 com.plumeai.chatgpt 的完整 OAuth 安全不变量、单飞刷新、换号/切工作区、
// 瞬态/永久刷新分类、native_settings 文档校验以及基于 plugintest.Harness 的 v2.4 端到端闭环。
package chatgpt

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wJiaaa/plume/pkg/pluginapi"
	"github.com/wJiaaa/plume/pkg/pluginsdk/plugintest"
	"github.com/wJiaaa/plume/pkg/uischema"
)

type memSecretStore struct {
	mu   sync.Mutex
	data map[string]json.RawMessage
}

func newMemSecretStore() *memSecretStore {
	return &memSecretStore{data: make(map[string]json.RawMessage)}
}

func (s *memSecretStore) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[key]
	if !ok {
		return nil, false, nil
	}
	cp := make(json.RawMessage, len(v))
	copy(cp, v)
	return cp, true, nil
}

func (s *memSecretStore) Set(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.data[key] = raw
	s.mu.Unlock()
	return nil
}

func (s *memSecretStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	delete(s.data, key)
	s.mu.Unlock()
	return nil
}

func (s *memSecretStore) Seal(_ context.Context, plaintext string) (string, error) {
	return "mem-sealed:" + base64.StdEncoding.EncodeToString([]byte(plaintext)), nil
}

func (s *memSecretStore) Unseal(_ context.Context, sealed string) (string, error) {
	if !strings.HasPrefix(sealed, "mem-sealed:") {
		return "", errors.New("corrupted sealed blob")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, "mem-sealed:"))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (s *memSecretStore) rawString(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.data[key])
}

func signRS256JWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": kid})
	pl, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pl)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign rs256 jwt: %v", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func signES256JWT(t *testing.T, key *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]any{"alg": "ES256", "typ": "JWT", "kid": kid})
	pl, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pl)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatalf("sign es256 jwt: %v", err)
	}
	sig := make([]byte, 64)
	rBytes := r.Bytes()
	sBytes := s.Bytes()
	copy(sig[32-len(rBytes):32], rBytes)
	copy(sig[64-len(sBytes):64], sBytes)
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func rsaPublicJWK(pub *rsa.PublicKey, kid string) jwkKey {
	eBytes := big.NewInt(int64(pub.E)).Bytes()
	return jwkKey{
		Kty: "RSA",
		Kid: kid,
		Alg: "RS256",
		Use: "sig",
		N:   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		E:   base64.RawURLEncoding.EncodeToString(eBytes),
	}
}

func ecPublicJWK(pub *ecdsa.PublicKey, kid string) jwkKey {
	xPad := make([]byte, 32)
	yPad := make([]byte, 32)
	xb := pub.X.Bytes()
	yb := pub.Y.Bytes()
	copy(xPad[32-len(xb):], xb)
	copy(yPad[32-len(yb):], yb)
	return jwkKey{
		Kty: "EC",
		Kid: kid,
		Alg: "ES256",
		Use: "sig",
		Crv: "P-256",
		X:   base64.RawURLEncoding.EncodeToString(xPad),
		Y:   base64.RawURLEncoding.EncodeToString(yPad),
	}
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func makeUIActionEventPayload(t *testing.T, actionID, gesture string, values map[string]any) json.RawMessage {
	t.Helper()
	rawVals := make(map[string]json.RawMessage, len(values))
	for k, v := range values {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		rawVals[k] = b
	}
	ev := uischema.ActionEvent{
		DocumentID:   NativeSettingsSlotID,
		Slot:         uischema.SlotNativeSettings,
		Revision:     1,
		ActionID:     actionID,
		GestureToken: gesture,
		Values:       rawVals,
	}
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPluginE2ELifecycleAndSealedStorage(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-e2e"

	var (
		mu             sync.Mutex
		lastChallenge  string
		lastNonce      string
		gotExchangeCID string
		revokeEvents   []url.Values
	)

	var oauthSrv *httptest.Server
	oauthSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                oauthSrv.URL,
				AuthorizationEndpoint: oauthSrv.URL + "/authorize",
				TokenEndpoint:         oauthSrv.URL + "/oauth/token",
				RevocationEndpoint:    oauthSrv.URL + "/oauth/revoke",
				JWKSURI:               oauthSrv.URL + "/jwks.json",
			})
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{rsaPublicJWK(&priv.PublicKey, kid)}})
		case "/oauth/token":
			_ = r.ParseForm()
			if r.Form.Get("grant_type") != "authorization_code" {
				http.Error(w, "unexpected grant", http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			mu.Lock()
			wantChallenge := lastChallenge
			wantNonce := lastNonce
			gotExchangeCID = r.Form.Get("client_id")
			mu.Unlock()
			if gotChallenge != wantChallenge {
				http.Error(w, "pkce mismatch", http.StatusBadRequest)
				return
			}
			nowSec := time.Now().Unix()
			idTok := signRS256JWT(t, priv, kid, map[string]any{
				"iss":          oauthSrv.URL,
				"sub":          "user-e2e",
				"aud":          "oaiapp_e2e",
				"nonce":        wantNonce,
				"name":         "Alice",
				"email":        "alice@example.com",
				"workspace_id": "ws-e2e",
				"iat":          nowSec,
				"exp":          nowSec + 3600,
			})
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  "secret-access-token-e2e",
				RefreshToken: "secret-refresh-token-e2e",
				IDToken:      idTok,
				TokenType:    "Bearer",
				Scope:        chatGPTScopes,
				ExpiresIn:    3600,
				ClientID:     "oaiapp_e2e",
			})
		case "/oauth/revoke":
			_ = r.ParseForm()
			mu.Lock()
			revokeEvents = append(revokeEvents, r.Form)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	p, err := New(Options{
		IssuerURL:   oauthSrv.URL,
		HTTPClient:  oauthSrv.Client(),
		AuthTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	const testGesture = "0123456789abcdef0123456789abcdef"
	var (
		openedMu   sync.Mutex
		openedURLs []string
	)
	h := plugintest.New(t, p.Server(),
		plugintest.WithCapabilities(
			pluginapi.CapSecretsSeal,
			pluginapi.CapSecretsUnseal,
			pluginapi.CapStoreRead,
			pluginapi.CapStoreWrite,
		),
		plugintest.WithHostActionHandler(func(_ context.Context, act uischema.HostAction) (json.RawMessage, error) {
			if act.Kind == uischema.HostActionOpenExternal {
				if act.GestureToken != testGesture {
					return nil, fmt.Errorf("unexpected gesture token %q", act.GestureToken)
				}
				openedMu.Lock()
				openedURLs = append(openedURLs, act.Target)
				openedMu.Unlock()

				if strings.HasPrefix(act.Target, oauthSrv.URL+"/authorize") {
					// 模拟系统浏览器完成回调（先发一条错误 state 探测确认不会误打断）。
					u, parseErr := url.Parse(act.Target)
					if parseErr != nil {
						return nil, parseErr
					}
					q := u.Query()
					mu.Lock()
					lastChallenge = q.Get("code_challenge")
					lastNonce = q.Get("nonce")
					mu.Unlock()
					redir := q.Get("redirect_uri")
					state := q.Get("state")
					go func() {
						badResp, berr := http.Get(redir + "?error=access_denied&state=wrong-state")
						if berr == nil {
							_ = badResp.Body.Close()
						}
						resp, gerr := http.Get(redir + "?code=auth-code-e2e&client_id=oaiapp_e2e&state=" + url.QueryEscape(state))
						if gerr == nil {
							_ = resp.Body.Close()
						}
					}()
				}
			}
			return json.RawMessage(`{"ok":true}`), nil
		}),
	)

	// 1. 挂载原生设置页并验证初始未连接状态。
	if err := h.MountUI(pluginapi.UIMountRequest{
		SurfaceID: NativeSettingsSlotID,
		SlotID:    string(uischema.SlotNativeSettings),
		Kind:      pluginapi.UISlotNativeSettings,
	}); err != nil {
		t.Fatalf("MountUI failed: %v", err)
	}
	listResp, err := h.ListProviders()
	if err != nil || len(listResp.Providers) != 0 {
		t.Fatalf("expected empty providers before sign-in, got %+v err=%v", listResp, err)
	}
	if _, err := h.FetchProviderToken(pluginapi.ProviderTokenRequest{ProviderID: ProviderID}); err == nil {
		t.Fatal("expected provider.token error before sign-in")
	}

	// 2. 点击「连接 ChatGPT 订阅」携带手势令牌触发异步 OAuth 流程。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsSlotID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  "connect",
		Payload:   makeUIActionEventPayload(t, "connect", testGesture, nil),
	}); err != nil {
		t.Fatalf("TriggerUIAction(connect) failed: %v", err)
	}

	waitUntil(t, 5*time.Second, func() bool {
		for _, ch := range h.ProviderChanges() {
			if ch.Reason == "authorized" {
				return true
			}
		}
		return false
	}, "authorized provider.changed event")

	// 3. 断言隔离存储中无任何明文令牌。
	rawStore, ok := h.StoreValue(authStoreKey)
	if !ok {
		t.Fatal("expected auth record in plugin store")
	}
	if strings.Contains(string(rawStore), "secret-access-token-e2e") || strings.Contains(string(rawStore), "secret-refresh-token-e2e") {
		t.Fatalf("plaintext token leaked into plugin store: %s", string(rawStore))
	}

	// 4. 断言 provider.list 脱敏返回 chatgpt-plan 只读连接与全 0 定价，provider.token 返回有效令牌。
	listResp, err = h.ListProviders()
	if err != nil || len(listResp.Providers) != 1 {
		t.Fatalf("expected 1 provider after auth, got %+v err=%v", listResp, err)
	}
	prov := listResp.Providers[0]
	if prov.ID != ProviderID || prov.BaseURL != ChatGPTBaseURL || prov.Kind != APIOpenAIResponses {
		t.Fatalf("unexpected provider info: %+v", prov)
	}
	if strings.Contains(string(prov.Config), "secret-access-token-e2e") || strings.Contains(string(prov.Config), "secret-refresh-token-e2e") {
		t.Fatalf("token leaked into provider.list Config: %s", string(prov.Config))
	}
	var meta providerConfigMeta
	if err := json.Unmarshal(prov.Config, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Route != RouteChatGPTPlan || !meta.ReadOnlyConnection || !meta.HasKey || meta.Enabled == nil || !*meta.Enabled {
		t.Fatalf("unexpected provider meta: %+v", meta)
	}
	if len(meta.Models) != 1 || meta.Models[0].ModelID != "gpt-5.4" || meta.Models[0].Pricing == nil || meta.Models[0].Pricing.Input != 0 {
		t.Fatalf("unexpected default models: %+v", meta.Models)
	}

	tokResp, err := h.FetchProviderToken(pluginapi.ProviderTokenRequest{ProviderID: ProviderID})
	if err != nil || tokResp.Token != "secret-access-token-e2e" || tokResp.ExpiresAt <= 0 {
		t.Fatalf("unexpected provider.token response: %+v err=%v", tokResp, err)
	}

	// 5. 测试 provider.save：修改只读 BaseURL 被拒，修改名称与模型成功且强制全 0 定价。
	if err := h.SaveProvider(pluginapi.ProviderSaveRequest{
		Provider: pluginapi.ProviderInfo{
			ID:      ProviderID,
			Name:    "Tampered",
			Kind:    APIOpenAIResponses,
			BaseURL: "https://evil.example.com/v1",
		},
	}); err == nil {
		t.Fatal("expected SaveProvider to reject modified BaseURL")
	}
	enabledTrue := true
	saveCfg, _ := json.Marshal(providerConfigMeta{
		API:     APIOpenAIResponses,
		Route:   RouteChatGPTPlan,
		Enabled: &enabledTrue,
		Models: []ProviderModel{{
			ModelID:         "gpt-5.4",
			Name:            "GPT-5.4 Pro",
			ContextWindow:   272000,
			MaxOutputTokens: 128000,
			Pricing:         &ModelPricing{Input: 99, Output: 199},
		}},
	})
	if err := h.SaveProvider(pluginapi.ProviderSaveRequest{
		Provider: pluginapi.ProviderInfo{
			ID:      ProviderID,
			Name:    "My ChatGPT",
			Kind:    APIOpenAIResponses,
			BaseURL: ChatGPTBaseURL,
			Models:  []string{"gpt-5.4"},
			Config:  saveCfg,
		},
	}); err != nil {
		t.Fatalf("SaveProvider valid metadata failed: %v", err)
	}
	listResp, err = h.ListProviders()
	if err != nil || len(listResp.Providers) != 1 || listResp.Providers[0].Name != "My ChatGPT" {
		t.Fatalf("expected updated name after save, got %+v err=%v", listResp, err)
	}
	_ = json.Unmarshal(listResp.Providers[0].Config, &meta)
	if len(meta.Models) != 1 || meta.Models[0].Pricing == nil || meta.Models[0].Pricing.Input != 0 || meta.Models[0].Pricing.Output != 0 {
		t.Fatalf("SaveProvider must force zero pricing: %+v", meta.Models)
	}

	// 6. 测试 open_usage 外链手势传递。
	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsSlotID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  "open_usage",
		Payload:   makeUIActionEventPayload(t, "open_usage", testGesture, nil),
	}); err != nil {
		t.Fatalf("TriggerUIAction(open_usage) failed: %v", err)
	}
	openedMu.Lock()
	foundUsage := false
	for _, u := range openedURLs {
		if u == ChatGPTUsageURL {
			foundUsage = true
		}
	}
	openedMu.Unlock()
	if !foundUsage {
		t.Fatalf("expected openExternal to %s, got %v", ChatGPTUsageURL, openedURLs)
	}

	// 7. 测试 provider.failed：非终局忽略，provider-usage-limit 自动暂停，toggle 可重新启用。
	if err := h.FailProvider(pluginapi.ProviderFailedRequest{
		ProviderID: ProviderID,
		Code:       "transient-rate-limit",
		Message:    "temporary",
	}); err != nil {
		t.Fatal(err)
	}
	listResp, _ = h.ListProviders()
	_ = json.Unmarshal(listResp.Providers[0].Config, &meta)
	if meta.Enabled == nil || !*meta.Enabled {
		t.Fatal("non-fatal code must not pause provider")
	}

	if err := h.FailProvider(pluginapi.ProviderFailedRequest{
		ProviderID: ProviderID,
		Code:       failureCodeUsageLimit,
		Message:    "usage limit reached",
	}); err != nil {
		t.Fatal(err)
	}
	listResp, _ = h.ListProviders()
	_ = json.Unmarshal(listResp.Providers[0].Config, &meta)
	if meta.Enabled == nil || *meta.Enabled {
		t.Fatal("provider-usage-limit must pause provider")
	}

	if err := h.TriggerUIAction(pluginapi.UIActionRequest{
		SurfaceID: NativeSettingsSlotID,
		SlotID:    string(uischema.SlotNativeSettings),
		ActionID:  "enabled",
		Payload:   makeUIActionEventPayload(t, "enabled", "", map[string]any{"enabled": true}),
	}); err != nil {
		t.Fatalf("TriggerUIAction(enabled) failed: %v", err)
	}
	listResp, _ = h.ListProviders()
	_ = json.Unmarshal(listResp.Providers[0].Config, &meta)
	if meta.Enabled == nil || !*meta.Enabled {
		t.Fatal("toggle enabled=true must resume provider")
	}

	// 8. 测试 provider.remove：吊销服务端令牌并清空登录态，保留 agentHostId。
	if err := h.RemoveProvider(pluginapi.ProviderRemoveRequest{ProviderID: ProviderID}); err != nil {
		t.Fatalf("RemoveProvider failed: %v", err)
	}
	listResp, err = h.ListProviders()
	if err != nil || len(listResp.Providers) != 0 {
		t.Fatalf("expected empty providers after remove, got %+v err=%v", listResp, err)
	}
	mu.Lock()
	gotRevokes := append([]url.Values(nil), revokeEvents...)
	gotCID := gotExchangeCID
	mu.Unlock()
	if gotCID != "oaiapp_e2e" {
		t.Fatalf("expected exchangeCode to send callback client_id oaiapp_e2e, got %q", gotCID)
	}
	if len(gotRevokes) != 1 || gotRevokes[0].Get("token") != "secret-refresh-token-e2e" || gotRevokes[0].Get("client_id") != "oaiapp_e2e" {
		t.Fatalf("unexpected revoke events: %+v", gotRevokes)
	}
	rawAfterRemove, ok := h.StoreValue(authStoreKey)
	if !ok || !strings.Contains(string(rawAfterRemove), `"agentHostId"`) {
		t.Fatalf("expected agentHostId preserved after remove, got %s", string(rawAfterRemove))
	}
}

func TestOAuthSwitchAccountPersistBeforeRevokeAndFailurePreservesOld(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-switch"
	store := newMemSecretStore()

	var (
		mu              sync.Mutex
		authNum         int
		lastNonce       string
		diskWhenRevoked string
		revokeEvents    []url.Values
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
			authNum++
			n := authNum
			wantNonce := lastNonce
			mu.Unlock()
			if n == 3 {
				http.Error(w, `{"error":"server_error"}`, http.StatusInternalServerError)
				return
			}
			sub := fmt.Sprintf("user-%d", n)
			cid := fmt.Sprintf("client-%d", n)
			nowSec := time.Now().Unix()
			idTok := signRS256JWT(t, priv, kid, map[string]any{
				"iss":          srv.URL,
				"sub":          sub,
				"aud":          cid,
				"nonce":        wantNonce,
				"email":        sub + "@example.com",
				"workspace_id": "ws-" + sub,
				"iat":          nowSec,
				"exp":          nowSec + 3600,
			})
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  fmt.Sprintf("at-%d", n),
				RefreshToken: fmt.Sprintf("rt-%d", n),
				IDToken:      idTok,
				TokenType:    "Bearer",
				Scope:        chatGPTScopes,
				ExpiresIn:    3600,
				ClientID:     cid,
			})
		case "/oauth/revoke":
			_ = r.ParseForm()
			mu.Lock()
			diskWhenRevoked = store.rawString(authStoreKey)
			revokeEvents = append(revokeEvents, r.Form)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	autoCallback := func(_ context.Context, authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		q := u.Query()
		mu.Lock()
		lastNonce = q.Get("nonce")
		mu.Unlock()
		go func() {
			resp, gerr := http.Get(q.Get("redirect_uri") + "?code=c1&state=" + url.QueryEscape(q.Get("state")))
			if gerr == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}

	mgr := NewOAuthManager(OAuthConfig{
		IssuerURL:   srv.URL,
		HTTPClient:  srv.Client(),
		Store:       store,
		OpenBrowser: autoCallback,
	})

	first, err := mgr.Authorize(context.Background())
	if err != nil || first.ClientID != "client-1" {
		t.Fatalf("first authorize failed: %+v err=%v", first, err)
	}

	second, err := mgr.Authorize(context.Background())
	if err != nil || second.ClientID != "client-2" {
		t.Fatalf("second authorize failed: %+v err=%v", second, err)
	}
	if second.AgentHostID != first.AgentHostID {
		t.Fatalf("standard switch must preserve AgentHostID: %q vs %q", first.AgentHostID, second.AgentHostID)
	}

	mu.Lock()
	snapshot := diskWhenRevoked
	revokes := append([]url.Values(nil), revokeEvents...)
	mu.Unlock()
	if !strings.Contains(snapshot, `"client-2"`) || !strings.Contains(snapshot, `"user-2"`) {
		t.Fatalf("new account must be persisted before revoking old token; store at revoke=%s", snapshot)
	}
	if len(revokes) != 1 || revokes[0].Get("client_id") != "client-1" || revokes[0].Get("token") != "rt-1" {
		t.Fatalf("expected revoke with old client-1 and rt-1, got %+v", revokes)
	}

	// 第三次换号失败时不得破坏 user-2 本地凭据。
	if _, err := mgr.Authorize(context.Background()); err == nil {
		t.Fatal("expected third authorize to fail on upstream 500")
	}
	cur, ok, err := mgr.Load(context.Background())
	if err != nil || !ok || cur.ClientID != "client-2" || cur.RefreshToken != "rt-2" || !cur.Enabled {
		t.Fatalf("failed re-auth corrupted existing credentials: %+v ok=%v err=%v", cur, ok, err)
	}
}

func TestOAuthSwitchWorkspaceRotateHostID(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k-ws"
	store := newMemSecretStore()

	var (
		mu              sync.Mutex
		authCallNum     int
		lastNonce       string
		authHostIDs     []string
		revoked         []url.Values
		failNextBrowser bool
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
			authCallNum++
			n := authCallNum
			wantNonce := lastNonce
			mu.Unlock()
			ws := "ws-alpha"
			cid := "client-alpha"
			rt := "rt-alpha"
			if n >= 2 {
				ws = "ws-beta"
				cid = "client-beta"
				rt = "rt-beta"
			}
			nowSec := time.Now().Unix()
			idTok := signRS256JWT(t, priv, kid, map[string]any{
				"iss":          srv.URL,
				"sub":          "user-ws",
				"aud":          cid,
				"nonce":        wantNonce,
				"email":        "ws@example.com",
				"workspace_id": ws,
				"iat":          nowSec,
				"exp":          nowSec + 3600,
			})
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  fmt.Sprintf("at-%d", n),
				RefreshToken: rt,
				IDToken:      idTok,
				TokenType:    "Bearer",
				Scope:        chatGPTScopes,
				ExpiresIn:    3600,
				ClientID:     cid,
			})
		case "/oauth/revoke":
			_ = r.ParseForm()
			mu.Lock()
			revoked = append(revoked, r.Form)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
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
			authHostIDs = append(authHostIDs, q.Get("ext_agent_host_id"))
			lastNonce = q.Get("nonce")
			shouldFail := failNextBrowser
			mu.Unlock()
			if shouldFail {
				return errors.New("browser cancelled")
			}
			go func() {
				resp, gerr := http.Get(q.Get("redirect_uri") + "?code=ok&state=" + url.QueryEscape(q.Get("state")))
				if gerr == nil {
					_ = resp.Body.Close()
				}
			}()
			return nil
		},
	})

	first, err := mgr.Authorize(context.Background())
	if err != nil || first.WorkspaceID != "ws-alpha" {
		t.Fatalf("first authorize failed: %+v err=%v", first, err)
	}
	if _, err := mgr.UpdateMetadata(context.Background(), func(st *AuthState) bool {
		st.Name = "Custom Name"
		st.Models = DefaultModels()
		return true
	}); err != nil {
		t.Fatal(err)
	}

	// 切工作区失败时保留原 AgentHostID 且不吊销旧令牌。
	mu.Lock()
	failNextBrowser = true
	mu.Unlock()
	if _, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{RotateHostID: true}); err == nil {
		t.Fatal("expected RotateHostID failure when browser fails")
	}
	cur, ok, err := mgr.Load(context.Background())
	if err != nil || !ok || cur.AgentHostID != first.AgentHostID || cur.WorkspaceID != "ws-alpha" {
		t.Fatalf("failed workspace switch corrupted state: %+v", cur)
	}

	// 切工作区成功：轮换 AgentHostID、保留 Name/Models、吊销旧令牌。
	mu.Lock()
	failNextBrowser = false
	mu.Unlock()
	second, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{RotateHostID: true})
	if err != nil {
		t.Fatalf("RotateHostID authorize failed: %v", err)
	}
	if second.AgentHostID == "" || second.AgentHostID == first.AgentHostID {
		t.Fatalf("expected rotated AgentHostID, first=%q second=%q", first.AgentHostID, second.AgentHostID)
	}
	if second.WorkspaceID != "ws-beta" || second.Name != "Custom Name" || len(second.Models) != 1 {
		t.Fatalf("expected switched workspace and preserved metadata, got %+v", second)
	}
	mu.Lock()
	gotHosts := append([]string(nil), authHostIDs...)
	gotRevoked := append([]url.Values(nil), revoked...)
	mu.Unlock()
	if len(gotHosts) != 3 || gotHosts[2] != second.AgentHostID || gotHosts[2] == gotHosts[0] {
		t.Fatalf("authorize URLs did not rotate ext_agent_host_id: %v", gotHosts)
	}
	if len(gotRevoked) != 1 || gotRevoked[0].Get("token") != "rt-alpha" || gotRevoked[0].Get("client_id") != "client-alpha" {
		t.Fatalf("expected old token revoked after save, got %+v", gotRevoked)
	}

	// RotateHostID=false 保留最新 AgentHostID。
	third, err := mgr.AuthorizeWithOptions(context.Background(), AuthorizeOptions{RotateHostID: false})
	if err != nil || third.AgentHostID != second.AgentHostID {
		t.Fatalf("RotateHostID=false must reuse AgentHostID: want=%q got=%q err=%v", second.AgentHostID, third.AgentHostID, err)
	}
}

func TestOAuthSingleflightRefreshTransientVsPermanentAndAuthGenFence(t *testing.T) {
	store := newMemSecretStore()

	var (
		refreshCalls atomic.Int32
		mode         atomic.Int32 // 0=ok, 1=503, 2=401, 3=slow-ok-with-reauth
		autoPaused   atomic.Int32
		inRefreshCh  = make(chan struct{}, 1)
		resumeCh     = make(chan struct{})
	)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			http.NotFound(w, r)
			return
		}
		refreshCalls.Add(1)
		switch mode.Load() {
		case 0:
			time.Sleep(35 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  "refreshed-at-1",
				RefreshToken: "refreshed-rt-1",
				ExpiresIn:    3600,
				ClientID:     "client-sf",
			})
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"temporarily_unavailable"}`))
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		case 3:
			select {
			case inRefreshCh <- struct{}{}:
			default:
			}
			<-resumeCh
			_ = json.NewEncoder(w).Encode(oauthTokenResponse{
				AccessToken:  "stale-refreshed-at",
				RefreshToken: "stale-refreshed-rt",
				ExpiresIn:    3600,
				ClientID:     "client-old",
			})
		}
	}))
	defer srv.Close()

	nowMu := sync.Mutex{}
	now := time.Unix(1700000000, 0)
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

	mgr := NewOAuthManager(OAuthConfig{
		IssuerURL:    srv.URL,
		HTTPClient:   srv.Client(),
		Store:        store,
		Now:          getNow,
		OnAutoPaused: func(context.Context) { autoPaused.Add(1) },
	})

	// 1. 32 并发刷新严格单飞（仅 1 次上游 /oauth/token）。
	if err := mgr.SaveState(context.Background(), AuthState{
		Status:       StatusConnected,
		AgentHostID:  newAgentHostUUID(),
		ClientID:     "client-sf",
		AccessToken:  "expiring-at",
		RefreshToken: "rt-0",
		ExpiresAt:    getNow().Unix() + 10,
		TTLSeconds:   3600,
		Scopes:       []string{chatGPTSharingScope, "offline_access"},
		TokenURL:     srv.URL + "/oauth/token",
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}

	const workers = 32
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, exp, err := mgr.EnsureAccessToken(context.Background())
			if err != nil {
				errs <- err
				return
			}
			if tok != "refreshed-at-1" || exp <= getNow().Unix() {
				errs <- fmt.Errorf("unexpected token=%q exp=%d", tok, exp)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream refresh call, got %d", got)
	}

	// 2. 瞬态 503 错误必须暴露 HTTPStatusCode()==503、不包装 ErrOAuthInvalidToken、且绝不清空本地令牌。
	advance(3550 * time.Second)
	mode.Store(1)
	_, _, err := mgr.EnsureAccessToken(context.Background())
	if err == nil {
		t.Fatal("expected 503 error")
	}
	var coder interface{ HTTPStatusCode() int }
	if !errors.As(err, &coder) || coder.HTTPStatusCode() != http.StatusServiceUnavailable {
		t.Fatalf("expected HTTPStatusCode()==503, got %T %v", err, err)
	}
	if errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("503 transient error must not wrap ErrOAuthInvalidToken: %v", err)
	}
	mapped := mapTokenError(err)
	var perr *pluginapi.Error
	if !errors.As(mapped, &perr) || perr.Code != pluginapi.CodeBusy || !perr.Retryable {
		t.Fatalf("503 must map to retryable CodeBusy, got %+v", mapped)
	}
	st, ok, _ := mgr.Load(context.Background())
	if !ok || !st.Enabled || st.RefreshToken != "refreshed-rt-1" {
		t.Fatalf("transient 503 must preserve tokens and enabled state: %+v", st)
	}

	// 3. 永久 invalid_grant 清空令牌、置 Enabled=false 并触发 OnAutoPaused。
	mode.Store(2)
	_, _, err = mgr.EnsureAccessToken(context.Background())
	if !errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("expected ErrOAuthInvalidToken on invalid_grant, got %v", err)
	}
	if autoPaused.Load() != 1 {
		t.Fatalf("expected OnAutoPaused called once, got %d", autoPaused.Load())
	}
	st, ok, _ = mgr.Load(context.Background())
	if ok || st.Enabled || st.AccessToken != "" || st.RefreshToken != "" {
		t.Fatalf("permanent invalid_grant must clear tokens and disable provider: %+v ok=%v", st, ok)
	}

	// 4. authGen 围栏：刷新在途若已换号，过期刷新返回绝不覆写新账号。
	if err := mgr.SaveState(context.Background(), AuthState{
		Status:       StatusConnected,
		AgentHostID:  newAgentHostUUID(),
		ClientID:     "client-old",
		AccessToken:  "old-expiring-at",
		RefreshToken: "old-rt",
		ExpiresAt:    getNow().Unix() + 10,
		TTLSeconds:   3600,
		Scopes:       []string{chatGPTSharingScope, "offline_access"},
		TokenURL:     srv.URL + "/oauth/token",
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}
	mode.Store(3)
	resCh := make(chan string, 1)
	go func() {
		tok, _, _ := mgr.EnsureAccessToken(context.Background())
		resCh <- tok
	}()
	<-inRefreshCh
	if err := mgr.SaveState(context.Background(), AuthState{
		Status:       StatusConnected,
		AgentHostID:  newAgentHostUUID(),
		ClientID:     "client-new",
		AccessToken:  "new-account-at",
		RefreshToken: "new-account-rt",
		ExpiresAt:    getNow().Unix() + 3600,
		TTLSeconds:   3600,
		Scopes:       []string{chatGPTSharingScope, "offline_access"},
		TokenURL:     srv.URL + "/oauth/token",
		Enabled:      true,
	}); err != nil {
		t.Fatal(err)
	}
	close(resumeCh)
	gotTok := <-resCh
	if gotTok != "new-account-at" {
		t.Fatalf("stale refresh should return latest account token, got %q", gotTok)
	}
	finalSt, ok, _ := mgr.Load(context.Background())
	if !ok || finalSt.ClientID != "client-new" || finalSt.AccessToken != "new-account-at" {
		t.Fatalf("stale refresh clobbered newer account: %+v", finalSt)
	}
}

func TestOAuthSecurityInvariantsJWKSAndDiscovery(t *testing.T) {
	ecPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const ecKid = "ec-1"

	var jwksSrv *httptest.Server
	jwksSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jwks.json":
			_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwkKey{ecPublicJWK(&ecPriv.PublicKey, ecKid)}})
		case "/.well-known/openid-configuration":
			// 刻意返回不匹配的 issuer 验证 fail-closed。
			_ = json.NewEncoder(w).Encode(oidcDiscovery{
				Issuer:                "https://evil.example.com",
				AuthorizationEndpoint: jwksSrv.URL + "/auth",
				TokenEndpoint:         jwksSrv.URL + "/token",
				JWKSURI:               jwksSrv.URL + "/jwks.json",
			})
		}
	}))
	defer jwksSrv.Close()

	// 1. Discovery issuer 不匹配必须 fail-closed 拒绝。
	if _, err := fetchOIDCDiscovery(context.Background(), jwksSrv.Client(), jwksSrv.URL); !errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("expected discovery issuer mismatch error, got %v", err)
	}
	// 2. 生产 HTTPS issuer 严禁接受 http:// 端点或带 userinfo 的 URL。
	if err := validateOIDCEndpoint("http://auth.openai.com/token", defaultChatGPTIssuer); err == nil {
		t.Fatal("expected http endpoint rejected for https issuer")
	}
	if err := validateOIDCEndpoint("https://user:pass@auth.openai.com/token", defaultChatGPTIssuer); err == nil {
		t.Fatal("expected userinfo endpoint rejected")
	}

	now := time.Now()
	// 3. ES256 合法签名 + nonce + iat + OpenAI auth 嵌套 workspace 提取通过。
	validJWT := signES256JWT(t, ecPriv, ecKid, map[string]any{
		"iss":   jwksSrv.URL,
		"sub":   "sub-ec",
		"aud":   []any{"issued-client", "other"},
		"azp":   "issued-client",
		"nonce": "nonce-ec",
		"name":  "EC User",
		"email": "ec@example.com",
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-999",
		},
	})
	claims, err := verifyIDToken(context.Background(), jwksSrv.Client(), validJWT, jwksSrv.URL, "issued-client", jwksSrv.URL+"/jwks.json", "nonce-ec", now)
	if err != nil || claims.Subject != "sub-ec" || claims.Name != "EC User" || claims.WorkspaceID != "acct-999" {
		t.Fatalf("expected valid ES256 jwt, got %+v err=%v", claims, err)
	}

	// 4. 篡改载荷、过期 exp、不匹配 aud 与错误 nonce 均必须拒绝。
	parts := strings.Split(validJWT, ".")
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"evil"}`)) + "." + parts[2]
	if _, err := verifyIDToken(context.Background(), jwksSrv.Client(), tampered, jwksSrv.URL, "issued-client", jwksSrv.URL+"/jwks.json", "nonce-ec", now); !errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("expected tampered jwt rejected, got %v", err)
	}
	expiredJWT := signES256JWT(t, ecPriv, ecKid, map[string]any{
		"iss": jwksSrv.URL,
		"sub": "sub-ec",
		"aud": "issued-client",
		"iat": now.Add(-2 * time.Hour).Unix(),
		"exp": now.Add(-5 * time.Minute).Unix(),
	})
	if _, err := verifyIDToken(context.Background(), jwksSrv.Client(), expiredJWT, jwksSrv.URL, "issued-client", jwksSrv.URL+"/jwks.json", "", now); !errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("expected expired jwt rejected, got %v", err)
	}
	wrongAudJWT := signES256JWT(t, ecPriv, ecKid, map[string]any{
		"iss": jwksSrv.URL,
		"sub": "sub-ec",
		"aud": "someone-else",
		"iat": now.Unix(),
		"exp": now.Add(time.Hour).Unix(),
	})
	if _, err := verifyIDToken(context.Background(), jwksSrv.Client(), wrongAudJWT, jwksSrv.URL, "issued-client", jwksSrv.URL+"/jwks.json", "", now); !errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("expected wrong aud jwt rejected, got %v", err)
	}
	if _, err := verifyIDToken(context.Background(), jwksSrv.Client(), validJWT, jwksSrv.URL, "issued-client", jwksSrv.URL+"/jwks.json", "wrong-nonce", now); !errors.Is(err, ErrOAuthInvalidToken) {
		t.Fatalf("expected wrong nonce rejected, got %v", err)
	}
}

func TestBuildSettingsDocumentValidationAllStatesAndLocales(t *testing.T) {
	cases := []struct {
		name string
		view SettingsViewState
	}{
		{name: "disconnected"},
		{name: "authorizing", view: SettingsViewState{BusyOp: busyAuthorizing}},
		{name: "syncing-models", view: SettingsViewState{Connected: true, BusyOp: busySyncingModels, State: AuthState{Enabled: true}}},
		{name: "disconnecting", view: SettingsViewState{Connected: true, BusyOp: busyDisconnecting, State: AuthState{Enabled: true}}},
		{
			name: "connected-enabled",
			view: SettingsViewState{
				State: AuthState{
					AccountEmail: "alice@example.com",
					WorkspaceID:  "ws-team",
					Enabled:      true,
					Models:       DefaultModels(),
				},
				Connected: true,
			},
		},
		{
			name: "connected-paused",
			view: SettingsViewState{
				State: AuthState{
					AccountEmail: "alice@example.com",
					Enabled:      false,
				},
				Connected: true,
			},
		},
		{
			name: "auth-error",
			view: SettingsViewState{
				LastErr: "oauth authorization error: access_denied",
				ErrOp:   errAuth,
			},
		},
		{
			name: "sync-error",
			view: SettingsViewState{
				Connected: true,
				State:     AuthState{Enabled: true},
				LastErr:   "models api 503",
				ErrOp:     errSync,
			},
		},
		{
			name: "disconnect-error",
			view: SettingsViewState{
				Connected: true,
				State:     AuthState{Enabled: true},
				LastErr:   "vault read failed",
				ErrOp:     errDisconnect,
			},
		},
	}

	for _, locale := range []string{pluginapi.LocaleZhHans, pluginapi.LocaleEn} {
		for _, tc := range cases {
			t.Run(locale+"/"+tc.name, func(t *testing.T) {
				doc := BuildSettingsDocument(locale, tc.view)
				if err := doc.Validate(); err != nil {
					t.Fatalf("BuildSettingsDocument(%s, %s) failed Validate(): %v", locale, tc.name, err)
				}
				if doc.ID != NativeSettingsSlotID || doc.Slot != uischema.SlotNativeSettings {
					t.Fatalf("unexpected doc metadata: id=%q slot=%q", doc.ID, doc.Slot)
				}
			})
		}
	}
}

func TestManifestOmitsSettingsNavGroup(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	m, err := pluginapi.ParseManifest(raw)
	if err != nil {
		t.Fatalf("parse manifest.json: %v", err)
	}
	if m.Version != PluginVersion {
		t.Fatalf("manifest version %q != PluginVersion %q", m.Version, PluginVersion)
	}
	found := false
	for _, slot := range m.UISlots {
		if slot.Kind != pluginapi.UISlotNativeSettings {
			continue
		}
		found = true
		if slot.ID != NativeSettingsSlotID {
			t.Fatalf("unexpected native_settings slot id: %q", slot.ID)
		}
		if slot.SettingsNavGroup != "" {
			t.Fatalf("native_settings slot must not declare settingsNavGroup (configure inside Plugins page), got %q", slot.SettingsNavGroup)
		}
	}
	if !found {
		t.Fatal("manifest.json missing native_settings slot")
	}
}
