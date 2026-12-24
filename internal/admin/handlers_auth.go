package admin

import (
	"errors"
	"net/http"
	"strings"

	"fnososs/internal/auth"
	"fnososs/internal/version"
)

func (a *Admin) handleSession(w http.ResponseWriter, r *http.Request) {
	id, ok := a.Auth.Identity(r)
	_, hasCred, _ := a.Store.AuthCredential()
	resp := map[string]any{
		"user":          map[string]any{"name": id.Username, "uid": id.UID},
		"isAdmin":       ok && id.Admin,
		"gateway":       ok && id.Via == "gateway",
		"authenticated": ok,
		"via":           id.Via,
		"authMode":      a.Auth.Mode(),
		"loginEnabled":  a.Auth.LocalEnabled(),
		"oidcEnabled":   a.Auth.OIDCEnabled(),
		"oidcLabel":     a.Auth.OIDCLabel(),
		"needsSetup":    a.Auth.LocalEnabled() && !hasCred,
		"version":       version.Version,
		"devMode":       a.Cfg.DevMode,
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Admin) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	if err := a.Auth.OIDCLogin(w, r); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "OIDC 登录发起失败：" + err.Error()})
	}
}

func (a *Admin) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	target, err := a.Auth.OIDCCallback(w, r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "OIDC 登录失败：" + err.Error()})
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (a *Admin) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !a.Auth.LocalEnabled() {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前认证模式不启用本地密码登录。", "code": "local_login_disabled"})
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Username) == "" || body.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请输入用户名和密码。"})
		return
	}
	token, id, err := a.Auth.Login(r, body.Username, body.Password)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrRateLimited):
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "登录失败次数过多，请稍后再试。"})
		case errors.Is(err, auth.ErrInvalidCredentials):
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "用户名或密码不正确。"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "登录失败。"})
		}
		return
	}
	a.Auth.SetSessionCookie(w, r, token)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "user": map[string]any{"name": id.Username, "uid": id.UID},
		"isAdmin": true, "via": id.Via,
	})
}

func (a *Admin) handleLogout(w http.ResponseWriter, r *http.Request) {
	a.Auth.ClearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *Admin) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	id, ok := a.Auth.Identity(r)
	if !ok || !id.Admin {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "需要登录后修改密码。"})
		return
	}
	if !a.Auth.CheckCSRF(r, id) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "请求缺少必要的安全头。", "code": "csrf_failed"})
		return
	}
	var body struct {
		Current  string `json:"current"`
		Next     string `json:"next"`
		Username string `json:"username"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	token, err := a.Auth.ChangeCredentials(body.Current, body.Username, body.Next)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrInvalidCredentials):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "当前密码不正确。"})
		case errors.Is(err, auth.ErrPasswordMin):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "新密码至少需要 8 个字符。"})
		case errors.Is(err, auth.ErrUsernameInvalid):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "用户名需为 1-64 个字符且不包含空白字符。"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "修改凭据失败。"})
		}
		return
	}
	a.Auth.SetSessionCookie(w, r, token)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
