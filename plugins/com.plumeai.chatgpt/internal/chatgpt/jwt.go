// jwt.go 实现 OIDC Discovery 同源校验、JWKS RS256/ES256 强制验签与 id_token 声明（含 nonce/iat/aud/azp）验证，
// 并严格区分 JWKS 临时可用性故障（含缺 kid / 畸形 JWK）与真正的签名/声明非法。
package chatgpt

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type oidcDiscovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RevocationEndpoint    string `json:"revocation_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

type idTokenClaims struct {
	Subject     string
	Name        string
	Email       string
	WorkspaceID string
}

type jwksDocument struct {
	Keys []jwkKey `json:"keys"`
}

type jwkKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func fetchOIDCDiscovery(ctx context.Context, client *http.Client, issuer string) (oidcDiscovery, error) {
	base := strings.TrimRight(strings.TrimSpace(issuer), "/")
	if err := validateOIDCEndpoint(base, base); err != nil {
		return oidcDiscovery{}, fmt.Errorf("%w: invalid issuer %q: %v", ErrOAuthInvalidToken, base, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/.well-known/openid-configuration", nil)
	if err != nil {
		return oidcDiscovery{}, err
	}
	req.Header.Set("accept", "application/json")
	req.Header.Set("user-agent", "Plume")
	resp, err := client.Do(req)
	if err != nil {
		return oidcDiscovery{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return oidcDiscovery{}, &oauthHTTPStatusError{status: resp.StatusCode, label: "oidc discovery"}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return oidcDiscovery{}, err
	}
	var doc oidcDiscovery
	if err := json.Unmarshal(raw, &doc); err != nil {
		return oidcDiscovery{}, err
	}
	// OIDC Discovery §4.3：discovery 返回的 issuer 必须与请求配置的 issuer 严格一致，防止 Issuer Mix-Up。
	if strings.TrimRight(strings.TrimSpace(doc.Issuer), "/") != base {
		return oidcDiscovery{}, fmt.Errorf("%w: discovery issuer mismatch %q", ErrOAuthInvalidToken, doc.Issuer)
	}
	if err := validateOIDCEndpoint(doc.AuthorizationEndpoint, base); err != nil {
		return oidcDiscovery{}, fmt.Errorf("%w: invalid authorization_endpoint: %v", ErrOAuthInvalidToken, err)
	}
	if err := validateOIDCEndpoint(doc.TokenEndpoint, base); err != nil {
		return oidcDiscovery{}, fmt.Errorf("%w: invalid token_endpoint: %v", ErrOAuthInvalidToken, err)
	}
	if err := validateOIDCEndpoint(doc.JWKSURI, base); err != nil {
		return oidcDiscovery{}, fmt.Errorf("%w: invalid jwks_uri: %v", ErrOAuthInvalidToken, err)
	}
	if strings.TrimSpace(doc.RevocationEndpoint) != "" {
		if err := validateOIDCEndpoint(doc.RevocationEndpoint, base); err != nil {
			return oidcDiscovery{}, fmt.Errorf("%w: invalid revocation_endpoint: %v", ErrOAuthInvalidToken, err)
		}
	}
	return doc, nil
}

// validateOIDCEndpoint 校验 OIDC 端点必须无 userinfo、协议受限且与配置 issuer 严格同源；
// 仅当配置的 issuer 本身为本地环回测试地址时才允许环回 http://。
func validateOIDCEndpoint(rawURL, issuerURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return fmt.Errorf("empty endpoint")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("malformed url")
	}
	iss, ierr := url.Parse(strings.TrimSpace(issuerURL))
	if ierr != nil || iss.Host == "" || iss.User != nil {
		return fmt.Errorf("malformed issuer url")
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !isLoopbackHTTPURL(issuerURL) || !isLoopbackHost(u.Hostname()) {
			return fmt.Errorf("disallowed scheme %q", u.Scheme)
		}
	default:
		return fmt.Errorf("disallowed scheme %q", u.Scheme)
	}
	if canonicalOrigin(u) != canonicalOrigin(iss) {
		return fmt.Errorf("endpoint origin %q does not match issuer origin %q", canonicalOrigin(u), canonicalOrigin(iss))
	}
	return nil
}

func canonicalOrigin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port
	}
	return scheme + "://" + host
}

func isLoopbackHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname())
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func verifyIDToken(
	ctx context.Context,
	client *http.Client,
	rawJWT string,
	expectedIssuer string,
	expectedClientID string,
	jwksURI string,
	expectedNonce string,
	verifyAt time.Time,
) (idTokenClaims, error) {
	wantIss := strings.TrimRight(strings.TrimSpace(expectedIssuer), "/")
	if wantIss == "" || strings.TrimSpace(jwksURI) == "" {
		return idTokenClaims{}, fmt.Errorf("%w: issuer and jwks_uri are required", ErrOAuthInvalidToken)
	}
	if !isValidIssuedClientID(expectedClientID) {
		return idTokenClaims{}, fmt.Errorf("%w: invalid expected client_id", ErrOAuthInvalidToken)
	}
	if err := validateOIDCEndpoint(jwksURI, wantIss); err != nil {
		return idTokenClaims{}, fmt.Errorf("%w: invalid jwks_uri: %v", ErrOAuthInvalidToken, err)
	}
	parts := strings.Split(strings.TrimSpace(rawJWT), ".")
	if len(parts) != 3 {
		return idTokenClaims{}, fmt.Errorf("%w: malformed jwt", ErrOAuthInvalidToken)
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return idTokenClaims{}, fmt.Errorf("%w: invalid jwt header", ErrOAuthInvalidToken)
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return idTokenClaims{}, fmt.Errorf("%w: parse jwt header", ErrOAuthInvalidToken)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) == 0 {
		return idTokenClaims{}, fmt.Errorf("%w: invalid jwt signature encoding", ErrOAuthInvalidToken)
	}
	if err := verifyJWTSignatureWithJWKS(ctx, client, jwksURI, hdr.Alg, hdr.Kid, parts[0]+"."+parts[1], sig); err != nil {
		return idTokenClaims{}, err
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return idTokenClaims{}, fmt.Errorf("%w: invalid jwt payload", ErrOAuthInvalidToken)
	}
	var rawClaims map[string]any
	if err := json.Unmarshal(payloadBytes, &rawClaims); err != nil {
		return idTokenClaims{}, fmt.Errorf("%w: parse jwt payload", ErrOAuthInvalidToken)
	}

	iss := strings.TrimRight(claimString(rawClaims, "iss"), "/")
	sub := claimString(rawClaims, "sub")
	name := claimString(rawClaims, "name")
	email := claimString(rawClaims, "email")
	exp := claimInt64(rawClaims, "exp")
	iat := claimInt64(rawClaims, "iat")
	nbf := claimInt64(rawClaims, "nbf")

	if sub == "" {
		return idTokenClaims{}, fmt.Errorf("%w: missing sub claim", ErrOAuthInvalidToken)
	}
	if iss != wantIss {
		return idTokenClaims{}, fmt.Errorf("%w: issuer mismatch %q", ErrOAuthInvalidToken, iss)
	}
	// OIDC Core §3.1.3.7：exp 与 iat 必填，允许 60 秒时钟漂移。
	if exp <= 0 || verifyAt.Unix() > exp+60 {
		return idTokenClaims{}, fmt.Errorf("%w: id_token missing or expired exp", ErrOAuthInvalidToken)
	}
	if iat <= 0 || verifyAt.Unix()+60 < iat {
		return idTokenClaims{}, fmt.Errorf("%w: id_token missing or future iat", ErrOAuthInvalidToken)
	}
	if nbf > 0 && verifyAt.Unix()+60 < nbf {
		return idTokenClaims{}, fmt.Errorf("%w: id_token not yet valid", ErrOAuthInvalidToken)
	}
	if expectedNonce != "" {
		gotNonce := claimString(rawClaims, "nonce")
		if subtle.ConstantTimeCompare([]byte(gotNonce), []byte(expectedNonce)) != 1 {
			return idTokenClaims{}, fmt.Errorf("%w: nonce claim mismatch", ErrOAuthInvalidToken)
		}
	}
	if err := verifyAudienceClaims(rawClaims, expectedClientID); err != nil {
		return idTokenClaims{}, err
	}

	return idTokenClaims{
		Subject:     sub,
		Name:        name,
		Email:       email,
		WorkspaceID: extractWorkspaceClaim(rawClaims),
	}, nil
}

func verifyAudienceClaims(claims map[string]any, expectedClientID string) error {
	want := strings.TrimSpace(expectedClientID)
	if !isValidIssuedClientID(want) {
		return fmt.Errorf("%w: missing expected audience", ErrOAuthInvalidToken)
	}
	switch aud := claims["aud"].(type) {
	case string:
		if strings.TrimSpace(aud) != want {
			return fmt.Errorf("%w: aud claim mismatch", ErrOAuthInvalidToken)
		}
		if azp := claimString(claims, "azp"); azp != "" && azp != want {
			return fmt.Errorf("%w: azp claim mismatch", ErrOAuthInvalidToken)
		}
		return nil
	case []any:
		matched := false
		for _, item := range aud {
			if s, ok := item.(string); ok && strings.TrimSpace(s) == want {
				matched = true
			}
		}
		if !matched {
			return fmt.Errorf("%w: aud claim mismatch", ErrOAuthInvalidToken)
		}
		azp := claimString(claims, "azp")
		if (len(aud) > 1 && azp != want) || (azp != "" && azp != want) {
			return fmt.Errorf("%w: azp claim mismatch", ErrOAuthInvalidToken)
		}
		return nil
	}
	return fmt.Errorf("%w: missing or invalid aud claim", ErrOAuthInvalidToken)
}

func verifyJWTSignatureWithJWKS(ctx context.Context, client *http.Client, jwksURI, alg, kid, signingInput string, sig []byte) error {
	if alg != "RS256" && alg != "ES256" {
		return fmt.Errorf("%w: unsupported jwt alg %q", ErrOAuthInvalidToken, alg)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURI, nil)
	if err != nil {
		return err
	}
	req.Header.Set("accept", "application/json")
	req.Header.Set("user-agent", "Plume")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: fetch jwks: %v", ErrIdentityVerifyUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: jwks HTTP %d", ErrIdentityVerifyUnavailable, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return fmt.Errorf("%w: read jwks: %v", ErrIdentityVerifyUnavailable, err)
	}
	var doc jwksDocument
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Keys) == 0 {
		return fmt.Errorf("%w: parse jwks: %v", ErrIdentityVerifyUnavailable, err)
	}

	digest := sha256.Sum256([]byte(signingInput))
	parsedUsableKey := false
	for _, key := range doc.Keys {
		if key.Use != "" && key.Use != "sig" {
			continue
		}
		if key.Alg != "" && key.Alg != alg {
			continue
		}
		if kid != "" && key.Kid != kid {
			continue
		}
		pub, perr := parseJWKPublicKey(key, alg)
		if perr != nil {
			continue
		}
		parsedUsableKey = true
		if err := verifyDigestWithPublicKey(pub, alg, digest[:], sig); err == nil {
			return nil
		}
	}
	// 因为服务端公钥轮换或返回缺字段 JWK 期间可能暂时缺少可解析的匹配公钥，
	// 所以未解析到可用公钥时必须归为可重试的可用性故障，保留 PendingRefresh 等待下次恢复。
	if !parsedUsableKey {
		return fmt.Errorf("%w: no usable signing key in jwks", ErrIdentityVerifyUnavailable)
	}
	return fmt.Errorf("%w: signature verification failed", ErrOAuthInvalidToken)
}

func parseJWKPublicKey(key jwkKey, alg string) (crypto.PublicKey, error) {
	switch alg {
	case "RS256":
		if key.Kty != "RSA" || strings.TrimSpace(key.N) == "" || strings.TrimSpace(key.E) == "" {
			return nil, fmt.Errorf("incomplete rsa jwk")
		}
		nBytes, err := base64.RawURLEncoding.DecodeString(key.N)
		if err != nil || len(nBytes) == 0 {
			return nil, fmt.Errorf("invalid rsa modulus")
		}
		n := new(big.Int).SetBytes(nBytes)
		if n.BitLen() < 2048 {
			return nil, fmt.Errorf("rsa key too small")
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(key.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 4 {
			return nil, fmt.Errorf("invalid rsa exponent")
		}
		var eVal uint64
		for _, b := range eBytes {
			eVal = (eVal << 8) | uint64(b)
		}
		if eVal < 3 || eVal%2 == 0 || eVal > (1<<31)-1 {
			return nil, fmt.Errorf("invalid rsa exponent value")
		}
		return &rsa.PublicKey{N: n, E: int(eVal)}, nil
	case "ES256":
		if key.Kty != "EC" || key.Crv != "P-256" || strings.TrimSpace(key.X) == "" || strings.TrimSpace(key.Y) == "" {
			return nil, fmt.Errorf("incomplete ec jwk")
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(key.X)
		if err != nil || len(xBytes) != 32 {
			return nil, fmt.Errorf("invalid ec x coordinate")
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(key.Y)
		if err != nil || len(yBytes) != 32 {
			return nil, fmt.Errorf("invalid ec y coordinate")
		}
		x := new(big.Int).SetBytes(xBytes)
		y := new(big.Int).SetBytes(yBytes)
		if !elliptic.P256().IsOnCurve(x, y) {
			return nil, fmt.Errorf("ec point not on P-256")
		}
		return &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, nil
	default:
		return nil, fmt.Errorf("unsupported alg %q", alg)
	}
}

func verifyDigestWithPublicKey(pub crypto.PublicKey, alg string, digest, sig []byte) error {
	switch alg {
	case "RS256":
		rsaPub, ok := pub.(*rsa.PublicKey)
		if !ok {
			return ErrOAuthInvalidToken
		}
		return rsa.VerifyPKCS1v15(rsaPub, crypto.SHA256, digest, sig)
	case "ES256":
		ecPub, ok := pub.(*ecdsa.PublicKey)
		if !ok || len(sig) != 64 {
			return ErrOAuthInvalidToken
		}
		r := new(big.Int).SetBytes(sig[:32])
		s := new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(ecPub, digest, r, s) {
			return ErrOAuthInvalidToken
		}
		return nil
	default:
		return ErrOAuthInvalidToken
	}
}

func claimString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

func claimInt64(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	default:
		return 0
	}
}

func extractWorkspaceClaim(claims map[string]any) string {
	if ws := claimString(claims, "workspace_id"); ws != "" {
		return ws
	}
	if auth, ok := claims["https://api.openai.com/auth"].(map[string]any); ok {
		if ws := claimString(auth, "chatgpt_account_id"); ws != "" {
			return ws
		}
		if ws := claimString(auth, "organization_id"); ws != "" {
			return ws
		}
	}
	return ""
}
