package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"fnososs/internal/config"
)

var errNoCredentials = errors.New("no admin credentials configured")

type oidcDiscovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

type oidcSettings struct {
	Enabled      bool
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       string
	AdminGroups  []string
	AdminEmails  []string
	ButtonLabel  string
}

func (m *Manager) oidcSettings() oidcSettings {
	s, _ := m.st.Settings()
	return oidcSettings{
		Enabled: s.OIDCEnabled, Issuer: strings.TrimRight(strings.TrimSpace(s.OIDCIssuer), "/"),
		ClientID: strings.TrimSpace(s.OIDCClientID), ClientSecret: s.OIDCClientSecret,
		RedirectURL: strings.TrimSpace(s.OIDCRedirectURL), Scopes: strings.TrimSpace(s.OIDCScopes),
		AdminGroups: s.OIDCAdminGroups, AdminEmails: s.OIDCAdminEmails, ButtonLabel: s.OIDCButtonLabel,
	}
}

// OIDCEnabled reports whether OpenID Connect login is configured.
func (m *Manager) OIDCEnabled() bool {
	o := m.oidcSettings()
	return o.Enabled && o.Issuer != "" && o.ClientID != ""
}

// OIDCLabel returns the login button label for the configured provider.
func (m *Manager) OIDCLabel() string {
	o := m.oidcSettings()
	if o.ButtonLabel != "" {
		return o.ButtonLabel
	}
	return "使用 OpenID Connect 登录"
}

func (m *Manager) basePrefix() string {
	p := strings.TrimRight(m.cfg.GatewayPrefix, "/")
	if p == "/" {
		p = ""
	}
	return p
}

func (m *Manager) oidcRedirectURL(r *http.Request) string {
	o := m.oidcSettings()
	if o.RedirectURL != "" {
		return o.RedirectURL
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto == "https" || proto == "http" {
		scheme = proto
	}
	return scheme + "://" + r.Host + m.basePrefix() + "/api/auth/oidc/callback"
}

func fetchJSON(ctx context.Context, method, endpoint string, body url.Values, out any) error {
	client := &http.Client{Timeout: 10 * time.Second}
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(body.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("oidc endpoint %s returned HTTP %d", endpoint, resp.StatusCode)
	}
	return json.Unmarshal(raw, out)
}

func (m *Manager) discover(ctx context.Context, issuer string) (oidcDiscovery, error) {
	var d oidcDiscovery
	if err := fetchJSON(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil, &d); err != nil {
		return d, err
	}
	if d.AuthorizationEndpoint == "" || d.TokenEndpoint == "" || d.JWKSURI == "" {
		return d, errors.New("oidc discovery document is incomplete")
	}
	if d.Issuer == "" || strings.TrimRight(d.Issuer, "/") != issuer {
		return d, errors.New("oidc discovery issuer mismatch")
	}
	return d, nil
}

// OIDCLogin redirects the browser to the configured identity provider.
func (m *Manager) OIDCLogin(w http.ResponseWriter, r *http.Request) error {
	o := m.oidcSettings()
	if !m.OIDCEnabled() {
		return errors.New("OIDC 登录未启用")
	}
	d, err := m.discover(r.Context(), o.Issuer)
	if err != nil {
		return err
	}
	state, err := randomToken(24)
	if err != nil {
		return err
	}
	nonce, err := randomToken(24)
	if err != nil {
		return err
	}
	verifier, err := randomToken(32)
	if err != nil {
		return err
	}
	challenge := pkceChallenge(verifier)
	secure := SecureRequest(r)
	for name, val := range map[string]string{"fnos_oss_oidc_state": state, "fnos_oss_oidc_nonce": nonce, "fnos_oss_oidc_pkce": verifier} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: val, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	}
	scopes := o.Scopes
	if scopes == "" {
		scopes = "openid profile email"
	}
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", o.ClientID)
	q.Set("redirect_uri", m.oidcRedirectURL(r))
	q.Set("scope", scopes)
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	sep := "?"
	if strings.Contains(d.AuthorizationEndpoint, "?") {
		sep = "&"
	}
	http.Redirect(w, r, d.AuthorizationEndpoint+sep+q.Encode(), http.StatusFound)
	return nil
}

// pkceChallenge returns BASE64URL(SHA256(verifier)) without padding, per
// RFC 7636 S256 code challenge method.
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

type oidcTokenResponse struct {
	AccessToken string `json:"access_token"`
	IDToken     string `json:"id_token"`
}

// OIDCCallback completes the authorization code flow, verifies the ID token
// signature and claims, issues a session cookie and redirects to the console.
func (m *Manager) OIDCCallback(w http.ResponseWriter, r *http.Request) (string, error) {
	o := m.oidcSettings()
	if !m.OIDCEnabled() {
		return "", errors.New("OIDC 登录未启用")
	}
	if e := r.URL.Query().Get("error"); e != "" {
		return "", fmt.Errorf("身份提供方返回错误：%s", e)
	}
	stateCookie, err := r.Cookie("fnos_oss_oidc_state")
	if err != nil || stateCookie.Value == "" || stateCookie.Value != r.URL.Query().Get("state") {
		return "", errors.New("OIDC state 校验失败，请重新登录。")
	}
	nonceCookie, _ := r.Cookie("fnos_oss_oidc_nonce")
	if nonceCookie == nil || nonceCookie.Value == "" {
		return "", errors.New("OIDC nonce 缺失，请重新登录。")
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		return "", errors.New("回调缺少授权码。")
	}
	d, err := m.discover(r.Context(), o.Issuer)
	if err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", m.oidcRedirectURL(r))
	form.Set("client_id", o.ClientID)
	form.Set("client_secret", o.ClientSecret)
	if pk, err := r.Cookie("fnos_oss_oidc_pkce"); err == nil && pk.Value != "" {
		form.Set("code_verifier", pk.Value)
	} else {
		return "", errors.New("OIDC PKCE 校验值缺失，请重新登录。")
	}
	var tok oidcTokenResponse
	if err := fetchJSON(r.Context(), http.MethodPost, d.TokenEndpoint, form, &tok); err != nil {
		return "", err
	}
	if tok.IDToken == "" {
		return "", errors.New("身份提供方未返回 id_token。")
	}
	claims, err := m.verifyIDToken(r.Context(), d, o.ClientID, tok.IDToken, nonceCookie.Value)
	if err != nil {
		return "", err
	}
	user := claimString(claims, "preferred_username")
	if user == "" {
		user = claimString(claims, "email")
	}
	if user == "" {
		user = claimString(claims, "name")
	}
	if user == "" {
		user = claimString(claims, "sub")
	}
	if user == "" {
		return "", errors.New("ID token 缺少用户标识。")
	}
	admin := m.oidcIsAdmin(claims, o)
	token, err := m.IssueOIDCSession(user, admin)
	if err != nil {
		return "", err
	}
	for _, name := range []string{"fnos_oss_oidc_state", "fnos_oss_oidc_nonce", "fnos_oss_oidc_pkce"} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: SecureRequest(r), SameSite: http.SameSiteLaxMode})
	}
	m.SetSessionCookie(w, r, token)
	return m.basePrefix() + config.NormalizeAdminPath(m.cfg.AdminPath) + "/", nil
}

func (m *Manager) oidcIsAdmin(claims map[string]any, o oidcSettings) bool {
	email := strings.ToLower(claimString(claims, "email"))
	user := strings.ToLower(claimString(claims, "preferred_username"))
	groups := claimStrings(claims, "groups")
	if len(o.AdminEmails) == 0 && len(o.AdminGroups) == 0 {
		return true
	}
	for _, e := range o.AdminEmails {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" && (e == email || e == user) {
			return true
		}
	}
	for _, g := range o.AdminGroups {
		for _, cg := range groups {
			if g != "" && g == cg {
				return true
			}
		}
	}
	return false
}

func claimString(claims map[string]any, name string) string {
	switch v := claims[name].(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%.0f", v)
	}
	return ""
}

func claimStrings(claims map[string]any, name string) []string {
	switch v := claims[name].(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, el := range v {
			if s, ok := el.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		if v == "" {
			return nil
		}
		return strings.Fields(v)
	}
	return nil
}

type jwksDoc struct {
	Keys []struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Use string `json:"use"`
		Alg string `json:"alg"`
		N   string `json:"n"`
		E   string `json:"e"`
		Crv string `json:"crv"`
		X   string `json:"x"`
		Y   string `json:"y"`
	} `json:"keys"`
}

func (m *Manager) verifyIDToken(ctx context.Context, d oidcDiscovery, clientID, token, nonce string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("id_token 格式无效。")
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("id_token 头部无效。")
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		return nil, errors.New("id_token 头部无效。")
	}
	var hash crypto.Hash
	switch header.Alg {
	case "RS256":
		hash = crypto.SHA256
	case "RS384":
		hash = crypto.SHA384
	case "RS512":
		hash = crypto.SHA512
	default:
		return nil, fmt.Errorf("不支持的 id_token 签名算法：%s", header.Alg)
	}
	var jwks jwksDoc
	if err := fetchJSON(ctx, http.MethodGet, d.JWKSURI, nil, &jwks); err != nil {
		return nil, fmt.Errorf("获取 JWKS 失败：%w", err)
	}
	var pub *rsa.PublicKey
	for _, k := range jwks.Keys {
		if k.Kty != "RSA" {
			continue
		}
		if header.Kid != "" && k.Kid != header.Kid {
			continue
		}
		nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil {
			continue
		}
		pub = &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: int(new(big.Int).SetBytes(eb).Int64())}
		break
	}
	if pub == nil {
		return nil, errors.New("未找到匹配的 JWKS 公钥。")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("id_token 签名编码无效。")
	}
	var digest []byte
	signed := []byte(parts[0] + "." + parts[1])
	switch hash {
	case crypto.SHA256:
		h := sha256.Sum256(signed)
		digest = h[:]
	case crypto.SHA384:
		h := sha512.Sum384(signed)
		digest = h[:]
	case crypto.SHA512:
		h := sha512.Sum512(signed)
		digest = h[:]
	}
	if err := rsa.VerifyPKCS1v15(pub, hash, digest, sig); err != nil {
		return nil, errors.New("id_token 签名校验失败。")
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("id_token 载荷无效。")
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadRaw, &claims); err != nil {
		return nil, errors.New("id_token 载荷无效。")
	}
	if iss := strings.TrimRight(claimString(claims, "iss"), "/"); iss != d.Issuer {
		return nil, errors.New("id_token 签发方不匹配。")
	}
	if !claimAudienceContains(claims["aud"], clientID) {
		return nil, errors.New("id_token 受众不匹配。")
	}
	exp, ok := claims["exp"].(float64)
	if !ok || time.Now().Unix() >= int64(exp) {
		return nil, errors.New("id_token 已过期。")
	}
	if nonce != "" && claimString(claims, "nonce") != nonce {
		return nil, errors.New("id_token nonce 不匹配。")
	}
	return claims, nil
}

func claimAudienceContains(aud any, clientID string) bool {
	switch v := aud.(type) {
	case string:
		return v == clientID
	case []any:
		for _, el := range v {
			if s, ok := el.(string); ok && s == clientID {
				return true
			}
		}
	}
	return false
}
