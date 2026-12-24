// Package auth implements console authentication for fnOS OSS. In the native
// fnOS package the console is opened through the unified gateway that injects
// X-Trim-* identity headers over a Unix socket (no extra port, no login form).
// In Docker and standalone deployments the console listens on a TCP port and
// authenticates an administrator with a local password and an HMAC-signed
// session cookie. Gateway headers are only trusted from the Unix socket or
// explicitly configured proxies, never from arbitrary network clients.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fnososs/internal/config"
	"fnososs/internal/store"
)

const (
	CookieName   = "fnos_oss_session"
	CSRFHeader   = "X-OSS-CSRF"
	sessionTTL   = 12 * time.Hour
	minPassword  = 8
	maxLoginFail = 10
	loginWindow  = 10 * time.Minute
	lockoutTime  = 5 * time.Minute
)

var (
	ErrRateLimited     = errors.New("too many login attempts")
	ErrPasswordMin     = errors.New("password must be at least 8 characters")
	ErrUsernameInvalid = errors.New("username must be 1-64 characters without whitespace")
)

// Identity is the authenticated caller of the admin API.
type Identity struct {
	Username string
	UID      string
	Admin    bool
	Via      string // gateway | local | dev
}

// Manager resolves identities and manages local sessions.
type Manager struct {
	cfg     config.Config
	st      *store.Store
	secret  []byte
	trusted []*net.IPNet

	mu    sync.Mutex
	fails map[string]*loginFail
}

type loginFail struct {
	count int
	first time.Time
	until time.Time
}

// New loads (or creates) the session secret and prepares trusted proxy ranges.
func New(st *store.Store, cfg config.Config) (*Manager, error) {
	m := &Manager{cfg: cfg, st: st}
	secret, err := st.SessionSecret(func() ([]byte, error) {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		return b, nil
	})
	if err != nil {
		return nil, err
	}
	m.secret = secret
	for _, raw := range cfg.TrustedProxies {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "/") {
			if strings.Contains(raw, ":") {
				raw += "/128"
			} else {
				raw += "/32"
			}
		}
		if _, ipnet, err := net.ParseCIDR(raw); err == nil {
			m.trusted = append(m.trusted, ipnet)
		} else {
			slog.Warn("ignoring invalid trusted proxy entry", "value", raw, "error", err)
		}
	}
	return m, nil
}

// Bootstrap creates the local administrator credential on first start. When no
// OSS_ADMIN_PASSWORD was supplied a random password is generated and written to
// a 0600 file inside the data directory; the path (never the password) is logged.
func (m *Manager) Bootstrap() (initialPasswordFile string, err error) {
	if _, ok, err := m.st.AuthCredential(); err != nil {
		return "", err
	} else if ok {
		return "", nil
	}
	user := m.cfg.AdminUser
	if user == "" {
		user = "admin"
	}
	pw := m.cfg.AdminPassword
	generated := false
	if pw == "" {
		pw, err = randomToken(18)
		if err != nil {
			return "", err
		}
		generated = true
	}
	hash, err := HashPassword(pw)
	if err != nil {
		return "", err
	}
	if err := m.st.SaveAuthCredential(store.AuthCredential{
		Username: user, PasswordHash: hash, UpdatedAt: time.Now().UTC(),
	}); err != nil {
		return "", err
	}
	if !generated {
		return "", nil
	}
	path := filepath.Join(m.st.DataDir(), "initial-admin-password")
	content := fmt.Sprintf("username=%s\npassword=%s\n", user, pw)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// LocalEnabled reports whether password login is available in this mode.
func (m *Manager) LocalEnabled() bool {
	return m.cfg.AuthMode == "auto" || m.cfg.AuthMode == "local" || m.cfg.AuthMode == ""
}

// GatewayEnabled reports whether fnOS gateway headers may be trusted.
func (m *Manager) GatewayEnabled() bool {
	switch m.cfg.AuthMode {
	case "gateway", "proxy", "auto", "":
		return true
	}
	return false
}

// Mode returns the effective authentication mode for display/API purposes.
func (m *Manager) Mode() string {
	local, gw := m.LocalEnabled(), m.GatewayEnabled()
	switch {
	case local && gw:
		return "hybrid"
	case local:
		return "local"
	default:
		return "gateway"
	}
}

func remoteIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

func (m *Manager) fromUnixSocket(r *http.Request) bool {
	_, ok := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr)
	return ok
}

func (m *Manager) fromTrustedProxy(r *http.Request) bool {
	ip := remoteIP(r)
	if ip == nil {
		return false
	}
	for _, n := range m.trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func (m *Manager) gatewayAllowed(r *http.Request) bool {
	if m.fromUnixSocket(r) {
		return true
	}
	if m.fromTrustedProxy(r) {
		return true
	}
	if m.cfg.DevMode && remoteIP(r) != nil && remoteIP(r).IsLoopback() {
		return true
	}
	return false
}

// gatewayIdentity extracts identity headers injected by fnOS, but only when the
// request arrives over the gateway socket or from a configured trusted proxy.
func (m *Manager) gatewayIdentity(r *http.Request) (Identity, bool) {
	if !m.GatewayEnabled() || !m.gatewayAllowed(r) {
		return Identity{}, false
	}
	user := strings.TrimSpace(r.Header.Get("X-Trim-Username"))
	uid := strings.TrimSpace(r.Header.Get("X-Trim-Userid"))
	if user == "" && uid == "" {
		return Identity{}, false
	}
	return Identity{
		Username: user,
		UID:      uid,
		Admin:    strings.EqualFold(r.Header.Get("X-Trim-Isadmin"), "true"),
		Via:      "gateway",
	}, true
}

// Identity resolves the caller from gateway headers, the local session cookie,
// or explicit loopback development mode.
func (m *Manager) Identity(r *http.Request) (Identity, bool) {
	if id, ok := m.gatewayIdentity(r); ok {
		return id, true
	}
	if m.LocalEnabled() || m.OIDCEnabled() {
		if id, ok := m.sessionIdentity(r); ok {
			return id, true
		}
	}
	if m.cfg.DevMode {
		if ip := remoteIP(r); ip != nil && ip.IsLoopback() {
			return Identity{Username: "dev", UID: "0", Admin: true, Via: "dev"}, true
		}
	}
	return Identity{}, false
}

// ---------------------------------------------------------------- sessions

type sessionPayload struct {
	User    string `json:"u"`
	UID     string `json:"uid,omitempty"`
	Version int64  `json:"v"`
	Issued  int64  `json:"iat"`
	Expires int64  `json:"exp"`
	Via     string `json:"via,omitempty"`
	Admin   bool   `json:"adm,omitempty"`
}

func (m *Manager) sign(payload string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (m *Manager) issueSession(user, uid string, version int64) (string, error) {
	now := time.Now()
	raw, err := json.Marshal(sessionPayload{
		User: user, UID: uid, Version: version, Issued: now.Unix(), Expires: now.Add(sessionTTL).Unix(),
	})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + m.sign(payload), nil
}

func (m *Manager) parseSession(token string) (string, string, string, bool, bool) {
	payload, sig, ok := strings.Cut(token, ".")
	if !ok {
		return "", "", "", false, false
	}
	want := m.sign(payload)
	if subtle.ConstantTimeCompare([]byte(sig), []byte(want)) != 1 {
		return "", "", "", false, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", "", "", false, false
	}
	var p sessionPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", "", "", false, false
	}
	if time.Now().Unix() >= p.Expires || p.User == "" {
		return "", "", "", false, false
	}
	cred, exists, err := m.st.AuthCredential()
	if err != nil || !exists || p.Version != cred.UpdatedAt.Unix() {
		return "", "", "", false, false
	}
	via := p.Via
	if via == "" {
		via = "local"
	}
	admin := true
	if via == "oidc" {
		admin = p.Admin
	} else if !strings.EqualFold(p.User, cred.Username) {
		return "", "", "", false, false
	}
	return p.User, p.UID, via, admin, true
}

// IssueOIDCSession creates a signed cookie session for a user authenticated
// through the configured OpenID Connect provider.
func (m *Manager) IssueOIDCSession(user string, admin bool) (string, error) {
	cred, exists, err := m.st.AuthCredential()
	if err != nil || !exists {
		return "", errNoCredentials
	}
	now := time.Now()
	raw, err := json.Marshal(sessionPayload{
		User: user, Version: cred.UpdatedAt.Unix(), Issued: now.Unix(),
		Expires: now.Add(sessionTTL).Unix(), Via: "oidc", Admin: admin,
	})
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + m.sign(payload), nil
}

func (m *Manager) sessionIdentity(r *http.Request) (Identity, bool) {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return Identity{}, false
	}
	user, uid, via, admin, ok := m.parseSession(c.Value)
	if !ok {
		return Identity{}, false
	}
	return Identity{Username: user, UID: uid, Admin: admin, Via: via}, true
}

// SecureRequest reports whether cookies should carry the Secure attribute.
func SecureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// SetSessionCookie writes the signed session cookie on the response.
func (m *Manager) SetSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: token, Path: "/", HttpOnly: true,
		Secure: SecureRequest(r), SameSite: http.SameSiteLaxMode,
		MaxAge: int(sessionTTL.Seconds()),
	})
}

func (m *Manager) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: "", Path: "/", HttpOnly: true,
		Secure: SecureRequest(r), SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

// CheckCSRF enforces the custom header and same-origin rule for cookie-borne
// (local) sessions on state-changing requests. Gateway callers authenticate via
// headers injected by fnOS and are not cookie-based.
func (m *Manager) CheckCSRF(r *http.Request, id Identity) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if id.Via != "local" && id.Via != "oidc" {
		return true
	}
	if r.Header.Get(CSRFHeader) != "1" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- login

func (m *Manager) rateKey(r *http.Request) string {
	if ip := remoteIP(r); ip != nil {
		return ip.String()
	}
	return "unknown"
}

// Login validates credentials with rate limiting and returns a session token.
func (m *Manager) Login(r *http.Request, username, password string) (string, Identity, error) {
	key := m.rateKey(r)
	now := time.Now()
	m.mu.Lock()
	if m.fails == nil {
		m.fails = map[string]*loginFail{}
	}
	f := m.fails[key]
	if f != nil {
		if now.Before(f.until) {
			m.mu.Unlock()
			return "", Identity{}, ErrRateLimited
		}
		if now.Sub(f.first) > loginWindow {
			delete(m.fails, key)
			f = nil
		}
	}
	m.mu.Unlock()

	cred, ok, err := m.st.AuthCredential()
	if err != nil {
		return "", Identity{}, err
	}
	valid := ok && strings.EqualFold(strings.TrimSpace(username), cred.Username) && VerifyPassword(cred.PasswordHash, password)
	if !valid {
		m.mu.Lock()
		f = m.fails[key]
		if f == nil {
			f = &loginFail{first: now}
			m.fails[key] = f
		}
		f.count++
		if f.count >= maxLoginFail {
			f.until = now.Add(lockoutTime)
			f.count = 0
			f.first = now
		}
		m.mu.Unlock()
		return "", Identity{}, ErrInvalidCredentials
	}
	m.mu.Lock()
	delete(m.fails, key)
	m.mu.Unlock()
	token, err := m.issueSession(cred.Username, "", cred.UpdatedAt.Unix())
	if err != nil {
		return "", Identity{}, err
	}
	return token, Identity{Username: cred.Username, Admin: true, Via: "local"}, nil
}

// ChangePassword replaces the local password after checking the current one.
func (m *Manager) ChangePassword(current, next string) (string, error) {
	return m.ChangeCredentials(current, "", next)
}

// ChangeCredentials replaces the local administrator username and/or password
// after checking the current password. An empty username keeps the old name.
func (m *Manager) ChangeCredentials(current, username, next string) (string, error) {
	if len(next) < minPassword {
		return "", ErrPasswordMin
	}
	username = strings.TrimSpace(username)
	if username != "" {
		if len(username) < 1 || len(username) > 64 || strings.ContainsAny(username, " \t\r\n") {
			return "", ErrUsernameInvalid
		}
	}
	cred, ok, err := m.st.AuthCredential()
	if err != nil {
		return "", err
	}
	if !ok || !VerifyPassword(cred.PasswordHash, current) {
		return "", ErrInvalidCredentials
	}
	hash, err := HashPassword(next)
	if err != nil {
		return "", err
	}
	if username != "" {
		cred.Username = username
	}
	cred.PasswordHash = hash
	cred.UpdatedAt = time.Now().UTC()
	if err := m.st.SaveAuthCredential(cred); err != nil {
		return "", err
	}
	// The one-time password file must never keep working (or leak) after an
	// administrator has chosen a new password.
	if err := os.Remove(filepath.Join(m.st.DataDir(), "initial-admin-password")); err != nil && !os.IsNotExist(err) {
		slog.Warn("could not remove initial admin password file", "error", err)
	}
	return m.issueSession(cred.Username, "", cred.UpdatedAt.Unix())
}
