package admin

import (
	"errors"
	"fmt"
	"fnososs/internal/fnos"
	"fnososs/internal/s3"
	"fnososs/internal/store"
	"net"
	"net/http"
	"strings"
	"time"
)

func (a *Admin) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := a.Store.Settings()
	if err != nil {
		writeErr(w, err)
		return
	}
	// While the built-in proxy is on, the public address is derived from the
	// chosen certificate and port. Return the derived value even if an older
	// settings record still has a manual address.
	if settings.ProxyEnabled {
		settings.PublicEndpoint = proxyPublicEndpoint(settings.ProxyCertDomain, settings.ProxyPort)
	}
	secretConfigured := settings.EventWebhookSecret != ""
	settings.EventWebhookSecret = ""
	oidcSecretConfigured := settings.OIDCClientSecret != ""
	settings.OIDCClientSecret = ""
	erasureTokenConfigured := settings.ErasureToken != ""
	settings.ErasureToken = ""
	externalKMSTokenConfigured := settings.ExternalKMSToken != ""
	settings.ExternalKMSToken = ""
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":                     settings,
		"eventWebhookSecretConfigured": secretConfigured,
		"oidcClientSecretConfigured":   oidcSecretConfigured,
		"erasureTokenConfigured":       erasureTokenConfigured,
		"externalKmsTokenConfigured":   externalKMSTokenConfigured,
		"network": map[string]any{
			"port": a.Cfg.Port, "region": a.Cfg.Region,
			"gatewayPrefix": a.Cfg.GatewayPrefix, "endpoint": a.endpoint(r),
			"lanAddresses": lanIPv4s(), "dataDir": a.Cfg.DataDir,
		},
	})
}

func (a *Admin) handleCertificates(w http.ResponseWriter, r *http.Request) {
	store := fnos.DefaultStore()
	certs, err := store.List()
	resp := map[string]any{
		"source": store.ConfPath,
		"certs":  certs,
	}
	if err != nil {
		resp["certs"] = []fnos.Info{}
		resp["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *Admin) handlePatchSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CORSOrigins         *[]string `json:"corsOrigins"`
		MaxUploadSize       *int64    `json:"maxUploadSize"`
		PublicEndpoint      *string   `json:"publicEndpoint"`
		ProxyEnabled        *bool     `json:"proxyEnabled"`
		ProxyPort           *int      `json:"proxyPort"`
		ProxyCertDomain     *string   `json:"proxyCertDomain"`
		EventWebhookURLs    *[]string `json:"eventWebhookUrls"`
		EventWebhookSecret  *string   `json:"eventWebhookSecret"`
		OIDCEnabled         *bool     `json:"oidcEnabled"`
		OIDCIssuer          *string   `json:"oidcIssuer"`
		OIDCClientID        *string   `json:"oidcClientId"`
		OIDCClientSecret    *string   `json:"oidcClientSecret"`
		OIDCRedirectURL     *string   `json:"oidcRedirectUrl"`
		OIDCScopes          *string   `json:"oidcScopes"`
		OIDCAdminGroups     *[]string `json:"oidcAdminGroups"`
		OIDCAdminEmails     *[]string `json:"oidcAdminEmails"`
		OIDCButtonLabel     *string   `json:"oidcButtonLabel"`
		ErasureParity       *int      `json:"erasureParity"`
		ErasureMode         *string   `json:"erasureMode"`
		ErasureDataShards   *int      `json:"erasureDataShards"`
		ErasureParityShards *int      `json:"erasureParityShards"`
		ErasureNodes        *[]string `json:"erasureNodes"`
		ErasureToken        *string   `json:"erasureToken"`
		ExternalKMSEndpoint *string   `json:"externalKmsEndpoint"`
		ExternalKMSToken    *string   `json:"externalKmsToken"`
		ExternalKMSKeyID    *string   `json:"externalKmsKeyId"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	settings, err := a.Store.Settings()
	if err != nil {
		writeErr(w, err)
		return
	}
	if body.CORSOrigins != nil {
		var cleaned []string
		for _, o := range *body.CORSOrigins {
			o = strings.TrimSpace(o)
			if o != "" {
				cleaned = append(cleaned, o)
			}
		}
		if len(cleaned) == 0 {
			cleaned = []string{}
		}
		settings.CORSOrigins = cleaned
	}
	if body.MaxUploadSize != nil {
		settings.MaxUploadSize = *body.MaxUploadSize
	}
	if body.PublicEndpoint != nil {
		settings.PublicEndpoint = strings.TrimRight(strings.TrimSpace(*body.PublicEndpoint), "/")
	}
	if body.ProxyEnabled != nil {
		settings.ProxyEnabled = *body.ProxyEnabled
	}
	if body.ProxyPort != nil {
		settings.ProxyPort = *body.ProxyPort
	}
	if body.ProxyCertDomain != nil {
		settings.ProxyCertDomain = strings.TrimSpace(*body.ProxyCertDomain)
	}
	if body.EventWebhookURLs != nil {
		cleaned := []string{}
		for _, u := range *body.EventWebhookURLs {
			u = strings.TrimSpace(u)
			if u == "" {
				continue
			}
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Webhook 地址必须以 http:// 或 https:// 开头。"})
				return
			}
			cleaned = append(cleaned, u)
		}
		settings.EventWebhookURLs = cleaned
	}
	if body.EventWebhookSecret != nil {
		settings.EventWebhookSecret = strings.TrimSpace(*body.EventWebhookSecret)
	}
	if body.ErasureParity != nil {
		if *body.ErasureParity != 0 && *body.ErasureParity != 1 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "纠删码参数仅支持 0（关闭）或 1（2+1 XOR）。"})
			return
		}
		settings.ErasureParity = *body.ErasureParity
		if *body.ErasureParity == 0 {
			settings.ErasureMode = ""
		}
	}
	if body.ErasureMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*body.ErasureMode))
		if mode != "" && mode != "xor" && mode != "rs" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "纠删码模式仅支持 xor 或 rs。"})
			return
		}
		if mode == "xor" {
			mode = ""
		}
		settings.ErasureMode = mode
	}
	if body.ErasureDataShards != nil {
		settings.ErasureDataShards = *body.ErasureDataShards
	}
	if body.ErasureParityShards != nil {
		settings.ErasureParityShards = *body.ErasureParityShards
	}
	if settings.ErasureMode == "rs" {
		if settings.ErasureDataShards == 0 {
			settings.ErasureDataShards = 4
		}
		if settings.ErasureParityShards == 0 {
			settings.ErasureParityShards = 2
		}
		if settings.ErasureDataShards < 2 || settings.ErasureParityShards < 1 || settings.ErasureDataShards+settings.ErasureParityShards > 32 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Reed-Solomon 需要数据分片>=2、校验分片>=1 且总分片<=32。"})
			return
		}
		settings.ErasureParity = 1
	}
	if body.ErasureNodes != nil {
		cleaned := []string{}
		for _, n := range cleanList(*body.ErasureNodes) {
			n = strings.TrimRight(n, "/")
			if !strings.HasPrefix(n, "http://") && !strings.HasPrefix(n, "https://") {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "纠删节点地址必须以 http:// 或 https:// 开头。"})
				return
			}
			cleaned = append(cleaned, n)
		}
		if len(cleaned) == 0 {
			cleaned = nil
		}
		settings.ErasureNodes = cleaned
	}
	if body.ErasureToken != nil && strings.TrimSpace(*body.ErasureToken) != "" {
		settings.ErasureToken = strings.TrimSpace(*body.ErasureToken)
	}
	if body.ExternalKMSEndpoint != nil {
		e := strings.TrimRight(strings.TrimSpace(*body.ExternalKMSEndpoint), "/")
		if e != "" && !strings.HasPrefix(e, "http://") && !strings.HasPrefix(e, "https://") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "外部 KMS 地址必须以 http:// 或 https:// 开头。"})
			return
		}
		settings.ExternalKMSEndpoint = e
		if e == "" {
			settings.ExternalKMSToken = ""
		}
	}
	if body.ExternalKMSToken != nil && strings.TrimSpace(*body.ExternalKMSToken) != "" {
		settings.ExternalKMSToken = strings.TrimSpace(*body.ExternalKMSToken)
	}
	if body.ExternalKMSKeyID != nil {
		settings.ExternalKMSKeyID = strings.TrimSpace(*body.ExternalKMSKeyID)
	}
	if body.OIDCEnabled != nil {
		settings.OIDCEnabled = *body.OIDCEnabled
	}
	if body.OIDCIssuer != nil {
		issuer := strings.TrimRight(strings.TrimSpace(*body.OIDCIssuer), "/")
		if issuer != "" && !strings.HasPrefix(issuer, "http://") && !strings.HasPrefix(issuer, "https://") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "OIDC Issuer 必须以 http:// 或 https:// 开头。"})
			return
		}
		settings.OIDCIssuer = issuer
	}
	if body.OIDCClientID != nil {
		settings.OIDCClientID = strings.TrimSpace(*body.OIDCClientID)
	}
	if body.OIDCClientSecret != nil && strings.TrimSpace(*body.OIDCClientSecret) != "" {
		settings.OIDCClientSecret = strings.TrimSpace(*body.OIDCClientSecret)
	}
	if body.OIDCRedirectURL != nil {
		ru := strings.TrimSpace(*body.OIDCRedirectURL)
		if ru != "" && !strings.HasPrefix(ru, "http://") && !strings.HasPrefix(ru, "https://") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "OIDC 回调地址必须以 http:// 或 https:// 开头。"})
			return
		}
		settings.OIDCRedirectURL = ru
	}
	if body.OIDCScopes != nil {
		settings.OIDCScopes = strings.TrimSpace(*body.OIDCScopes)
	}
	if body.OIDCAdminGroups != nil {
		settings.OIDCAdminGroups = cleanList(*body.OIDCAdminGroups)
	}
	if body.OIDCAdminEmails != nil {
		settings.OIDCAdminEmails = cleanList(*body.OIDCAdminEmails)
	}
	if body.OIDCButtonLabel != nil {
		settings.OIDCButtonLabel = strings.TrimSpace(*body.OIDCButtonLabel)
	}
	if settings.OIDCEnabled && (settings.OIDCIssuer == "" || settings.OIDCClientID == "") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "启用 OIDC 需要填写 Issuer 与 Client ID。"})
		return
	}
	if settings.ProxyPort == 0 {
		settings.ProxyPort = 9443
	}
	// Settings saved from other cards must not fail because a previously
	// configured certificate later expired or was removed. Only validate the
	// proxy when the proxy form actually submitted fields.
	if body.ProxyEnabled != nil || body.ProxyPort != nil || body.ProxyCertDomain != nil {
		if err := validateProxySettings(settings, a.Cfg.Port, fnos.DefaultStore()); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	// The built-in proxy owns the public address: share links and presigned
	// URLs must use the certificate host and HTTPS port, not whatever the user
	// typed earlier on the settings page.
	if settings.ProxyEnabled {
		settings.PublicEndpoint = proxyPublicEndpoint(settings.ProxyCertDomain, settings.ProxyPort)
	}
	if err := a.Store.SaveSettings(settings); err != nil {
		writeErr(w, err)
		return
	}
	settings.OIDCClientSecret = ""
	settings.ErasureToken = ""
	settings.ExternalKMSToken = ""
	writeJSON(w, http.StatusOK, map[string]any{"settings": settings})
}

func cleanList(in []string) []string {
	out := []string{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// proxyPublicEndpoint builds the address the built-in HTTPS listener exposes.
// Wildcard certificates are registered as *.example.com; links have to point at
// a concrete host, so the bare domain is the least surprising default.
func proxyPublicEndpoint(domain string, port int) string {
	host := strings.TrimPrefix(strings.TrimSpace(domain), "*.")
	if host == "" {
		return ""
	}
	if port == 0 {
		port = 9443
	}
	if port == 443 {
		return "https://" + host
	}
	return fmt.Sprintf("https://%s:%d", host, port)
}

// validateProxySettings rejects configurations that would make the built-in
// listener fail only after the next restart, when the admin console is already
// gone.
func validateProxySettings(settings store.Settings, s3Port int, certs *fnos.Store) error {
	port := settings.ProxyPort
	if port < 1 || port > 65535 {
		return errors.New("HTTPS 端口无效，请填写 1-65535 之间的端口")
	}
	if port == s3Port {
		return errors.New("内置反向代理端口不能与 S3 端口相同")
	}
	if !settings.ProxyEnabled {
		return nil
	}
	domain := strings.TrimSpace(settings.ProxyCertDomain)
	if domain == "" {
		return errors.New("启用内置反向代理时请选择飞牛证书")
	}
	if _, err := certs.Certificate(domain); err != nil {
		return errors.New("无法使用所选证书：" + err.Error())
	}
	return nil
}

func (a *Admin) handlePresign(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Bucket   string `json:"bucket"`
		Key      string `json:"key"`
		Method   string `json:"method"`
		Expires  int    `json:"expires"`
		Endpoint string `json:"endpoint"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	a.presign(w, r, body.Bucket, body.Key, body.Method, body.Expires, body.Endpoint)
}

func (a *Admin) handleObjectPresign(w http.ResponseWriter, r *http.Request, bucket string) {
	var body struct {
		Key      string `json:"key"`
		Method   string `json:"method"`
		Expires  int    `json:"expires"`
		Endpoint string `json:"endpoint"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	a.presign(w, r, bucket, body.Key, body.Method, body.Expires, body.Endpoint)
}

func (a *Admin) presign(w http.ResponseWriter, r *http.Request, bucket, key, method string, expires int, endpoint string) {
	if _, err := a.Store.GetBucket(bucket); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
		return
	}
	if !store.ValidObjectKey(key) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "对象名称无效。"})
		return
	}
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPut {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "只支持 GET 或 PUT 分享链接。"})
		return
	}
	if expires <= 0 || expires > 604800 {
		expires = 3600
	}
	keys, _ := a.Store.ListKeys()
	var chosen *store.APIKey
	for i := range keys {
		k := &keys[i]
		if !k.Enabled || !k.AllowsBucket(bucket) {
			continue
		}
		if k.ReadOnly && method != http.MethodGet {
			continue
		}
		chosen = k
		break
	}
	if chosen == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "没有同时满足该存储桶与请求方法的启用密钥，请调整密钥范围。"})
		return
	}
	base := endpoint
	if base == "" {
		settings, _ := a.Store.Settings()
		base = settings.PublicEndpoint
	}
	if base == "" {
		base = a.endpoint(r)
	}
	link, err := s3.Presign(method, base, bucket, key, a.Cfg.Region, chosen.AccessKey, chosen.SecretKey, time.Duration(expires)*time.Second)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "生成分享链接失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": link, "method": method, "expires": expires})
}

// endpoint returns the address clients should use for the S3 API. A configured
// public endpoint wins; otherwise the console shows the NAS LAN address on the
// S3 port, because the browser host is the gateway domain which does not serve
// the S3 listener. The S3 API is plain HTTP unless a reverse proxy fronts it.
func (a *Admin) endpoint(r *http.Request) string {
	settings, _ := a.Store.Settings()
	if settings.PublicEndpoint != "" {
		return settings.PublicEndpoint
	}
	if ip := lanIPv4(); ip != "" {
		return fmt.Sprintf("http://%s:%d", ip, a.Cfg.Port)
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		host = "127.0.0.1"
	}
	return fmt.Sprintf("http://%s:%d", host, a.Cfg.Port)
}
