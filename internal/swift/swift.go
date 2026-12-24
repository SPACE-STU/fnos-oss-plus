package swift

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"fnososs/internal/store"
)

// Handler exposes a minimal OpenStack Swift compatible object API backed by the
// same store as S3. Authentication uses the Swift v1.0 scheme: GET /auth/v1.0
// with X-Auth-User (access key) and X-Auth-Key (secret key) returns an
// X-Auth-Token and storage URL. Subsequent requests send X-Auth-Token.
type Handler struct {
	Store *store.Store
}

func (h *Handler) tokenFor(k store.APIKey) string {
	return "fnososs:" + k.AccessKey + ":" + k.SecretKey
}

func (h *Handler) authenticate(r *http.Request) (store.APIKey, bool) {
	tok := strings.TrimSpace(r.Header.Get("X-Auth-Token"))
	if tok == "" {
		return store.APIKey{}, false
	}
	parts := strings.SplitN(tok, ":", 3)
	if len(parts) != 3 || parts[0] != "fnososs" {
		return store.APIKey{}, false
	}
	k, err := h.Store.GetKey(parts[1])
	if err != nil || !k.Enabled {
		return store.APIKey{}, false
	}
	if subtle.ConstantTimeCompare([]byte(k.SecretKey), []byte(parts[2])) != 1 {
		return store.APIKey{}, false
	}
	if k.ExpiresAt != nil && time.Now().After(*k.ExpiresAt) {
		return store.APIKey{}, false
	}
	return k, true
}

func swiftBucket(account string) string {
	if len(account) > 6 && strings.HasPrefix(account, "AUTH_") {
		return account[5:]
	}
	return account
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/auth/v1.0" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		h.auth(w, r)
		return
	}
	k, ok := h.authenticate(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", "Swift")
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	account, rest := splitSwiftPath(r.URL.Path)
	if account == "" {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	// The account segment is conventionally AUTH_<access-key>; ignore mismatch
	// after authentication since the token identifies the actual key.
	container, obj := splitFirst(rest)
	readOnly := k.ReadOnly
	write := r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete
	if readOnly && write {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if container == "" {
		h.account(w, r, k)
		return
	}
	if !k.AllowsBucket(container) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if obj == "" {
		h.container(w, r, container)
		return
	}
	if !store.ValidObjectKey(obj) {
		http.Error(w, "Bad Request", http.StatusBadRequest)
		return
	}
	h.object(w, r, container, obj)
}

func splitSwiftPath(p string) (string, string) {
	p = strings.TrimPrefix(p, "/")
	if !strings.HasPrefix(p, "v1/") {
		return "", ""
	}
	p = strings.TrimPrefix(p, "v1/")
	account, rest := splitFirst(p)
	if account == "" {
		return "", ""
	}
	if strings.HasPrefix(rest, "AUTH_") {
		account, rest = splitFirst(rest)
	}
	return account, rest
}

func splitFirst(p string) (string, string) {
	p = strings.TrimPrefix(p, "/")
	if i := strings.IndexByte(p, '/'); i >= 0 {
		head, _ := url.PathUnescape(p[:i])
		tail, err := url.PathUnescape(p[i+1:])
		if err != nil {
			tail = p[i+1:]
		}
		return head, tail
	}
	head, _ := url.PathUnescape(p)
	return head, ""
}

func (h *Handler) auth(w http.ResponseWriter, r *http.Request) {
	user := r.Header.Get("X-Auth-User")
	key := r.Header.Get("X-Auth-Key")
	if user == "" || key == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	k, err := h.Store.GetKey(user)
	if err != nil || !k.Enabled || subtle.ConstantTimeCompare([]byte(k.SecretKey), []byte(key)) != 1 {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	base := scheme + "://" + r.Host + "/v1/AUTH_" + user
	w.Header().Set("X-Storage-Url", base)
	w.Header().Set("X-Auth-Token", h.tokenFor(k))
	w.Header().Set("X-Storage-Token", h.tokenFor(k))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) account(w http.ResponseWriter, r *http.Request, k store.APIKey) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	buckets, err := h.Store.ListBuckets()
	if err != nil {
		http.Error(w, "Internal Error", http.StatusInternalServerError)
		return
	}
	var out strings.Builder
	count := 0
	for _, b := range buckets {
		if b.Tenant != "" && k.Tenant != "" && b.Tenant != k.Tenant {
			continue
		}
		if !k.AllowsBucket(b.Name) {
			continue
		}
		out.WriteString(b.Name + "\n")
		count++
	}
	w.Header().Set("X-Account-Container-Count", strconv.Itoa(count))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		w.Write([]byte(out.String()))
	}
}

func (h *Handler) container(w http.ResponseWriter, r *http.Request, container string) {
	switch r.Method {
	case http.MethodPut:
		if _, err := h.Store.GetBucket(container); err == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if _, err := h.Store.CreateBucket(container); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		if err := h.Store.DeleteBucket(container); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet, http.MethodHead:
		res, err := h.Store.ListObjects(container, "", "", "", 1000)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		var out strings.Builder
		for _, o := range res.Objects {
			out.WriteString(o.Key + "\n")
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Container-Object-Count", strconv.Itoa(len(res.Objects)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			w.Write([]byte(out.String()))
		}
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) object(w http.ResponseWriter, r *http.Request, bucket, key string) {
	switch r.Method {
	case http.MethodPut:
		tmp, err := h.Store.TempFile()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		meta := store.Object{Key: key, ContentType: r.Header.Get("Content-Type")}
		if meta.ContentType == "" {
			meta.ContentType = "application/octet-stream"
		}
		buf := make([]byte, 64*1024)
		var size int64
		for {
			n, rerr := r.Body.Read(buf)
			if n > 0 {
				if _, werr := tmp.Write(buf[:n]); werr != nil {
					tmp.Close()
					http.Error(w, werr.Error(), http.StatusInternalServerError)
					return
				}
				size += int64(n)
			}
			if rerr != nil {
				break
			}
		}
		tmp.Close()
		meta.Size = size
		if err := h.Store.SaveObjectFile(bucket, meta, tmp.Name()); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("ETag", meta.ETag)
		w.WriteHeader(http.StatusCreated)
	case http.MethodGet, http.MethodHead:
		f, o, err := h.Store.OpenObject(bucket, key)
		if err != nil {
			http.Error(w, "Not Found", http.StatusNotFound)
			return
		}
		defer f.Close()
		if o.ContentType != "" {
			w.Header().Set("Content-Type", o.ContentType)
		}
		w.Header().Set("ETag", o.ETag)
		w.Header().Set("Content-Length", strconv.FormatInt(o.Size, 10))
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.ServeContent(w, r, key, o.ModTime, f)
	case http.MethodDelete:
		if _, err := h.Store.DeleteObjectForS3(bucket, key, "", false); err != nil {
			http.Error(w, "Not Found", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}
