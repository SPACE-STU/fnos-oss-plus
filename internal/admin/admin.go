package admin

import (
	"encoding/json"
	"errors"
	"fnososs/internal/audit"
	"fnososs/internal/auth"
	"fnososs/internal/config"
	"fnososs/internal/store"
	"fnososs/internal/version"
	"fnososs/internal/webui"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Admin struct {
	Store    *store.Store
	Cfg      config.Config
	Started  time.Time
	Activity *Activity
	ProxyLog *ProxyLog
	// RootsFallback reports that the fnOS folder authorisation could not be read
	// at startup and the previous grant set is in use. The console shows a hint
	// so an upgrade that reset the api-scope does not look like lost buckets.
	RootsFallback bool
	Auth          *auth.Manager
	Audit         *audit.Log
	assets        fs.FS
}

func New(st *store.Store, cfg config.Config, started time.Time, act *Activity, proxyLog *ProxyLog) *Admin {
	sub, err := fs.Sub(webui.Assets, "assets")
	if err != nil {
		panic(err)
	}
	if proxyLog == nil {
		proxyLog = NewProxyLog(100)
	}
	authMgr, err := auth.New(st, cfg)
	if err != nil {
		panic(err)
	}
	return &Admin{Store: st, Cfg: cfg, Started: started, Activity: act, ProxyLog: proxyLog, Auth: authMgr, Audit: audit.New(st.DataDir(), nil), assets: sub}
}

func (a *Admin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	orig := r.URL.Path
	p := a.adminPath(orig)
	if strings.HasPrefix(p, "/api/") {
		a.serveAPI(w, r, p)
		if a.Audit != nil && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions &&
			!strings.HasPrefix(p, "/api/auth/") {
			if id, ok := a.Auth.Identity(r); ok && id.Admin {
				a.Audit.Append(audit.Entry{
					Time: time.Now().UTC(), Surface: "admin", Action: "admin:" + r.Method + " " + p,
					Actor: id.Username,
				})
			}
		}
		return
	}
	if strings.HasPrefix(orig, "/download/") {
		a.serveDownload(w, r)
		return
	}
	if p == "/" || p == "" {
		// The fnOS desktop still opens the console directly at the gateway
		// prefix; public HTTP(S) visitors get the marketing page at / and the
		// console under the configured admin path (default /console).
		if a.underGatewayPrefix(orig) || a.isConsolePath(orig) {
			a.serveFile(w, r, "index.html")
		} else {
			a.serveSite(w, r)
		}
		return
	}
	if strings.HasPrefix(p, "/assets/") || p == "/assets" {
		a.serveFile(w, r, strings.TrimPrefix(p, "/"))
		return
	}
	if a.isConsolePath(orig) || a.underGatewayPrefix(orig) {
		a.serveFile(w, r, strings.TrimPrefix(p, "/"))
		return
	}
	if orig == "/index.html" {
		a.serveSite(w, r)
		return
	}
	http.NotFound(w, r)
}

func (a *Admin) gatewayPrefix() string {
	p := strings.TrimRight(strings.TrimSpace(a.Cfg.GatewayPrefix), "/")
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func (a *Admin) consolePath() string {
	return config.NormalizeAdminPath(a.Cfg.AdminPath)
}

func (a *Admin) underGatewayPrefix(orig string) bool {
	prefix := a.gatewayPrefix()
	if prefix == "" {
		return false
	}
	return orig == prefix || strings.HasPrefix(orig, prefix+"/")
}

func (a *Admin) stripGatewayPrefix(orig string) string {
	prefix := a.gatewayPrefix()
	if prefix == "" {
		return orig
	}
	if orig == prefix {
		return "/"
	}
	if strings.HasPrefix(orig, prefix+"/") {
		return strings.TrimPrefix(orig, prefix)
	}
	return orig
}

func (a *Admin) isConsolePath(orig string) bool {
	p := a.stripGatewayPrefix(orig)
	ap := a.consolePath()
	return p == ap || strings.HasPrefix(p, ap+"/")
}

func (a *Admin) adminPath(p string) string {
	p = a.stripGatewayPrefix(p)
	ap := a.consolePath()
	if p == ap || strings.HasPrefix(p, ap+"/") {
		p = strings.TrimPrefix(p, ap)
		if p == "" {
			p = "/"
		}
	}
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

// consoleBase returns the <base href> for the admin console at a request path.
func (a *Admin) consoleBase(orig string) string {
	if a.isConsolePath(orig) {
		if a.underGatewayPrefix(orig) {
			return a.gatewayPrefix() + a.consolePath() + "/"
		}
		return a.consolePath() + "/"
	}
	if a.underGatewayPrefix(orig) {
		return a.gatewayPrefix() + "/"
	}
	return a.consolePath() + "/"
}

func (a *Admin) serveFile(w http.ResponseWriter, r *http.Request, name string) {
	name = path.Clean("/" + name)
	if name == "/" {
		name = "/index.html"
	}
	f, err := a.assets.Open(assetName(name))
	if err != nil {
		// SPA fallback for hash-less deep links.
		f, err = a.assets.Open("index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 8<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusInternalServerError)
		return
	}
	switch filepath.Ext(name) {
	case ".css":
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case ".js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	case ".html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	case ".md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	default:
		if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
	}
	if strings.HasSuffix(name, ".html") {
		// The console has no build step; index.html pins asset versions by hand.
		// Rewriting them to the binary version makes upgrades bust the browser's
		// one-hour cache automatically, without requiring a manual edit.
		text := string(data)
		text = bumpAssetVersion(text, "assets/app.js", version.Version)
		text = bumpAssetVersion(text, "assets/app.css", version.Version)
		text = rewriteBaseHref(text, a.consoleBase(r.URL.Path))
		data = []byte(text)
	}
	if strings.HasSuffix(name, ".html") || strings.HasSuffix(name, ".md") {
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=3600")
	}
	_, _ = w.Write(data)
}

// gatewayUser reads the identity headers that fnOS injects at the unified
// gateway. Direct socket access without these headers is rejected.
func (a *Admin) gatewayUser(r *http.Request) (username string, uid string, admin bool, ok bool) {
	id, ok := a.Auth.Identity(r)
	if !ok {
		return "", "", false, false
	}
	return id.Username, id.UID, id.Admin, true
}

func (a *Admin) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	id, ok := a.Auth.Identity(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":        "需要登录管理端。",
			"code":         "auth_required",
			"loginEnabled": a.Auth.LocalEnabled(),
		})
		return false
	}
	if !id.Admin {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "需要飞牛管理员账号才能进入轻量对象存储管理端。",
			"code":  "admin_required",
		})
		return false
	}
	if !a.Auth.CheckCSRF(r, id) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "请求缺少必要的安全头。",
			"code":  "csrf_failed",
		})
		return false
	}
	return true
}

func (a *Admin) serveAPI(w http.ResponseWriter, r *http.Request, p string) {
	if p == "/api/session" && r.Method == http.MethodGet {
		a.handleSession(w, r)
		return
	}
	if p == "/api/auth/login" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		a.handleLogin(w, r)
		return
	}
	if p == "/api/auth/logout" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		a.handleLogout(w, r)
		return
	}
	if p == "/api/auth/oidc/login" {
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		a.handleOIDCLogin(w, r)
		return
	}
	if p == "/api/auth/oidc/callback" {
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		a.handleOIDCCallback(w, r)
		return
	}
	if p == "/api/auth/password" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		a.handleChangePassword(w, r)
		return
	}
	if !a.requireAdmin(w, r) {
		return
	}

	switch {
	case p == "/api/overview" && r.Method == http.MethodGet:
		a.handleOverview(w, r)
	case p == "/api/iam/policies":
		a.handleIAMPolicies(w, r)
	case p == "/api/iam/users":
		a.handleIAMUsers(w, r)
	case p == "/api/iam/roles":
		a.handleIAMRoles(w, r)
	case p == "/api/iam/groups":
		a.handleIAMGroups(w, r)
	case p == "/api/sts/assume" && r.Method == http.MethodPost:
		a.handleAssumeRole(w, r)
	case p == "/api/kms/keys":
		a.handleKMSKeys(w, r)
	case p == "/api/tenants" && r.Method == http.MethodGet:
		a.handleTenants(w, r)
	case p == "/api/erasure" && r.Method == http.MethodGet:
		a.handleErasureStatus(w, r)
	case p == "/api/erasure/heal" && r.Method == http.MethodPost:
		a.handleErasureHeal(w, r)
	case p == "/api/replication/jobs" && r.Method == http.MethodGet:
		a.handleListReplicationJobs(w, r)
	case p == "/api/replication/retry" && r.Method == http.MethodPost:
		a.handleRetryReplicationJobs(w, r)
	case p == "/api/audit" && r.Method == http.MethodGet:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		bucket := r.URL.Query().Get("bucket")
		writeJSON(w, http.StatusOK, map[string]any{"items": a.Audit.Query(limit, bucket)})
	case p == "/api/activity" && r.Method == http.MethodGet:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		writeJSON(w, http.StatusOK, map[string]any{"items": a.Activity.List(limit)})
	case p == "/api/proxy-events" && r.Method == http.MethodGet:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		writeJSON(w, http.StatusOK, map[string]any{"items": a.ProxyLog.List(limit)})
	case p == "/api/buckets":
		switch r.Method {
		case http.MethodGet:
			a.handleListBuckets(w, r)
		case http.MethodPost:
			a.handleCreateBucket(w, r)
		default:
			methodNotAllowed(w)
		}
	case p == "/api/keys":
		switch r.Method {
		case http.MethodGet:
			a.handleListKeys(w, r)
		case http.MethodPost:
			a.handleCreateKey(w, r)
		default:
			methodNotAllowed(w)
		}
	case p == "/api/backup" && r.Method == http.MethodGet:
		a.handleBackup(w, r)
	case p == "/api/logs" && r.Method == http.MethodGet:
		a.handleDownloadLogs(w, r)
	case p == "/api/restore":
		switch r.Method {
		case http.MethodGet:
			a.handleRestoreStatus(w, r)
		case http.MethodPost:
			a.handleRestoreUpload(w, r)
		case http.MethodDelete:
			a.handleRestoreDiscard(w, r)
		default:
			methodNotAllowed(w)
		}
	case p == "/api/restart" && r.Method == http.MethodPost:
		a.handleRestart(w, r)
	case p == "/api/shared-folders" && r.Method == http.MethodGet:
		a.handleSharedFolders(w, r)
	case p == "/api/fs/list" && r.Method == http.MethodGet:
		a.handleFSList(w, r)
	case p == "/api/fs/mkdir" && r.Method == http.MethodPost:
		a.handleFSMkdir(w, r)
	case p == "/api/certificates" && r.Method == http.MethodGet:
		a.handleCertificates(w, r)
	case p == "/api/settings":
		switch r.Method {
		case http.MethodGet:
			a.handleGetSettings(w, r)
		case http.MethodPatch, http.MethodPut:
			a.handlePatchSettings(w, r)
		default:
			methodNotAllowed(w)
		}
	case p == "/api/presign" && r.Method == http.MethodPost:
		a.handlePresign(w, r)
	default:
		parts := splitAPI(p)
		if len(parts) == 2 && parts[0] == "iam" {
			http.NotFound(w, r)
			return
		}
		if len(parts) == 3 && parts[0] == "iam" {
			switch parts[1] {
			case "policies":
				a.handleIAMPoliciesItem(w, r, parts[2])
			case "users":
				a.handleIAMUsersItem(w, r, parts[2])
			case "roles":
				a.handleIAMRolesItem(w, r, parts[2])
			case "groups":
				a.handleIAMGroupsItem(w, r, parts[2])
			default:
				http.NotFound(w, r)
			}
			return
		}
		if len(parts) == 3 && parts[0] == "kms" && parts[1] == "keys" {
			a.handleKMSKeysItem(w, r, parts[2])
			return
		}
		// /api/keys/{access}
		if len(parts) == 2 && parts[0] == "keys" {
			switch r.Method {
			case http.MethodDelete:
				a.handleDeleteKey(w, r, parts[1])
			case http.MethodPatch:
				a.handlePatchKey(w, r, parts[1])
			default:
				methodNotAllowed(w)
			}
			return
		}
		// /api/buckets/{name}/...
		if len(parts) >= 3 && parts[0] == "buckets" {
			name := parts[1]
			switch {
			case len(parts) == 3 && parts[2] == "objects" && r.Method == http.MethodGet:
				a.handleListObjects(w, r, name)
			case len(parts) == 3 && parts[2] == "versions" && r.Method == http.MethodGet:
				a.handleListVersions(w, r, name)
			case len(parts) == 3 && parts[2] == "retention" && r.Method == http.MethodPost:
				a.handlePutRetention(w, r, name)
			case len(parts) == 3 && parts[2] == "legal-hold" && r.Method == http.MethodPost:
				a.handlePutLegalHold(w, r, name)
			case len(parts) == 3 && parts[2] == "replication":
				switch r.Method {
				case http.MethodGet:
					a.handleGetReplication(w, r, name)
				case http.MethodPut, http.MethodPost:
					a.handlePutReplication(w, r, name)
				default:
					methodNotAllowed(w)
				}
			case len(parts) == 3 && parts[2] == "object":
				switch r.Method {
				case http.MethodGet:
					a.handleGetObject(w, r, name)
				case http.MethodDelete:
					a.handleDeleteObject(w, r, name)
				default:
					methodNotAllowed(w)
				}
			case len(parts) == 3 && parts[2] == "archive" && r.Method == http.MethodGet:
				a.handleArchiveBucket(w, r, name)
			case len(parts) == 3 && parts[2] == "upload" && r.Method == http.MethodPost:
				a.handleUpload(w, r, name)
			case len(parts) == 3 && parts[2] == "policy" && r.Method == http.MethodPatch:
				a.handlePatchPolicy(w, r, name)
			case len(parts) == 3 && parts[2] == "presign" && r.Method == http.MethodPost:
				a.handleObjectPresign(w, r, name)
			default:
				http.NotFound(w, r)
			}
			return
		}
		if len(parts) == 2 && parts[0] == "buckets" {
			switch r.Method {
			case http.MethodDelete:
				a.handleDeleteBucket(w, r, parts[1])
				return
			case http.MethodPatch:
				a.handlePatchBucket(w, r, parts[1])
				return
			}
		}
		http.NotFound(w, r)
	}
}

func splitAPI(p string) []string {
	p = strings.TrimPrefix(p, "/api/")
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// rewriteBaseHref sets <base href> so the console loads its assets and API
// relative to the path under which it is actually served (the fnOS gateway
// prefix or the public admin path such as /console).
func rewriteBaseHref(html, base string) string {
	start := strings.Index(html, "<base href=\"")
	if start < 0 {
		return html
	}
	valStart := start + len("<base href=\"")
	end := strings.Index(html[valStart:], "\"")
	if end < 0 {
		return html
	}
	return html[:valStart] + base + html[valStart+end:]
}

func bumpAssetVersion(html, asset, v string) string {
	marker := asset + "?v="
	i := strings.Index(html, marker)
	if i < 0 {
		return html
	}
	start := i + len(marker)
	end := start
	for end < len(html) {
		c := html[end]
		if c == '"' || c == '\'' || c == '>' || c == ' ' || c == '&' {
			break
		}
		end++
	}
	old := html[start:end]
	if old != "" {
		// index.html carries a hand-maintained counter for edits made within
		// the same app version; keep it so a UI fix is visible without waiting
		// for the next release number.
		old = "." + old
	}
	return html[:start] + v + old + html[end:]
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrRootPathUnauthorized):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "存储桶目录未授权或已失效，请在飞牛「应用设置 → 可访问文件」中重新授权。"})
	case errors.Is(err, store.ErrInvalidKey):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "对象键或前缀不合法：不能包含 `.` 或 `..` 路径段。"})
	case errors.Is(err, store.ErrObjectLocked):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "对象受保留策略或法务保留保护，当前操作被拒绝。"})
	case errors.Is(err, store.ErrInvalidRetention):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "对象保留配置无效。"})
	case errors.Is(err, store.ErrInvalidObjectLock), errors.Is(err, store.ErrInvalidVersioning), errors.Is(err, store.ErrVersioningUnsupported):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, store.ErrObjectNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "对象不存在。"})
	case errors.Is(err, store.ErrInvalidReplication), errors.Is(err, store.ErrInvalidLifecycleRule):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, store.ErrInvalidCustomerKey), errors.Is(err, store.ErrSSEUnsupported):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该对象使用 SSE-C 客户端密钥（或不受支持的加密方式），请通过 S3 接口携带对应密钥访问。"})
	case errors.Is(err, store.ErrIAMExists), errors.Is(err, store.ErrKMSKeyExists):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case errors.Is(err, store.ErrIAMNotFound), errors.Is(err, store.ErrKMSKeyNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
	case errors.Is(err, store.ErrIAMInvalid), errors.Is(err, store.ErrKMSKeyDisabled):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, store.ErrIAMDenied):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
}

func writeMethodNotAllowed(w http.ResponseWriter) {
	writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "请求方法不支持。"})
}

var methodNotAllowed = writeMethodNotAllowed

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求内容不是有效的 JSON。"})
		return false
	}
	return true
}

func removeFile(name string) error {
	return os.Remove(name)
}

// assetName maps a request path such as /assets/app.js to a name inside the
// embedded assets directory.
func assetName(cleanPath string) string {
	name := strings.TrimPrefix(cleanPath, "/")
	name = strings.TrimPrefix(name, "assets/")
	return name
}
