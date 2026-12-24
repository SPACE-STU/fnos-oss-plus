package s3

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fnososs/internal/audit"
	"fnososs/internal/store"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"
)

type AccessLog struct {
	Time      time.Time     `json:"time"`
	Method    string        `json:"method"`
	Path      string        `json:"path"`
	Status    int           `json:"status"`
	Bytes     int64         `json:"bytes"`
	Duration  time.Duration `json:"duration"`
	AccessKey string        `json:"accessKey,omitempty"`
	Error     string        `json:"error,omitempty"`
}

type Server struct {
	Store     *store.Store
	Region    string
	Logger    *slog.Logger
	OnRequest func(AccessLog)
	Audit     *audit.Log
}

type responseRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *responseRecorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseRecorder) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *responseRecorder) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func requestID(r *http.Request) string {
	if v := r.Header.Get("x-amz-request-id"); v != "" {
		return v
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rec := &responseRecorder{ResponseWriter: w}
	reqID := newRequestID()
	rec.Header().Set("x-amz-request-id", reqID)
	rec.Header().Set("Server", "fnos-oss")

	var ai *authInfo
	// skipLog keeps probes out of the activity list: health checks, CORS
	// preflights and anonymous requests that name a bucket which does not
	// exist (browsers asking for /sw.js or /favicon.ico) are noise, not
	// storage activity.
	skipLog := false
	defer func() {
		if p := recover(); p != nil {
			s.Logger.Error("panic while handling request", "path", r.URL.Path, "panic", p)
			if rec.status == 0 {
				writeError(rec, r, errInternal)
			}
		}
		if s.OnRequest != nil && !skipLog {
			entry := AccessLog{
				Time: start, Method: r.Method, Path: r.URL.Path,
				Status: rec.status, Bytes: rec.bytes, Duration: time.Since(start),
			}
			if ai != nil {
				entry.AccessKey = ai.AccessKey
			}
			s.OnRequest(entry)
		}
	}()

	if r.URL.Path == "/__health" {
		skipLog = true
		rec.Header().Set("Content-Type", "application/json")
		_, _ = rec.Write([]byte(`{"ok":true}`))
		return
	}

	s.applyCORS(rec, r)
	if r.Method == http.MethodOptions {
		skipLog = true
		rec.WriteHeader(http.StatusOK)
		return
	}

	bucket, key := splitPath(r.URL.Path)

	var err error
	ai, err = s.authenticate(r)
	if err != nil {
		s.Logger.Warn("s3 authentication failed", "path", r.URL.Path, "error", err)
		writeError(rec, r, err)
		return
	}

	if err := s.authorize(r, bucket, key, ai); err != nil {
		if ai == nil && err == errNoSuchBucket {
			// Anonymous callers learn nothing about which buckets exist, and
			// browser probes such as /sw.js never reach the activity list.
			skipLog = true
			writeError(rec, r, errAccessDenied)
			return
		}
		writeError(rec, r, err)
		return
	}

	if ai != nil {
		s.Store.TouchKey(ai.AccessKey)
	}

	if err := s.route(rec, r, bucket, key, ai); err != nil {
		writeError(rec, r, wrapErr(err))
		return
	}
	s.replicateAfterWrite(r, bucket, key, rec.status)
	if s.Audit != nil && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && !strings.HasPrefix(r.URL.Path, "/__") {
		entry := audit.Entry{
			Time: time.Now().UTC(), Surface: "s3", Action: s3AuditAction(r, key),
			Bucket: bucket, Key: key, Status: rec.status,
		}
		if ai != nil {
			entry.Actor = ai.AccessKey
		}
		s.Audit.Append(entry)
		s.emitWebhooks(entry)
	}
}

// replicateAfterWrite mirrors successful object writes and deletes into the
// bucket's configured replication target. Failures are logged and do not
// change the status already returned to the client.
func (s *Server) replicateAfterWrite(r *http.Request, bucket, key string, status int) {
	if bucket == "" || key == "" || !statusOK(status) {
		return
	}
	q := r.URL.Query()
	switch r.Method {
	case http.MethodPut:
		if q.Has("replication") || q.Has("lifecycle") || q.Has("tagging") || q.Has("acl") || q.Has("retention") || q.Has("legal-hold") {
			return
		}
		if err := s.Store.ReplicateObject(bucket, key); err != nil {
			s.Logger.Warn("replication failed", "bucket", bucket, "key", key, "error", err)
		}
	case http.MethodPost:
		if q.Get("uploadId") == "" {
			return
		}
		if err := s.Store.ReplicateObject(bucket, key); err != nil {
			s.Logger.Warn("replication failed", "bucket", bucket, "key", key, "error", err)
		}
	case http.MethodDelete:
		if q.Get("versionId") != "" {
			return
		}
		if err := s.Store.ReplicateDelete(bucket, key); err != nil {
			s.Logger.Warn("replication delete failed", "bucket", bucket, "key", key, "error", err)
		}
	}
}

func s3AuditAction(r *http.Request, key string) string {
	q := r.URL.Query()
	switch r.Method {
	case http.MethodPut:
		if key == "" {
			return "s3:CreateBucket"
		}
		if r.Header.Get("x-amz-copy-source") != "" {
			return "s3:CopyObject"
		}
		if q.Has("retention") || q.Has("legal-hold") || q.Has("acl") || q.Has("tagging") {
			return "s3:UpdateObject"
		}
		return "s3:PutObject"
	case http.MethodPost:
		if q.Has("delete") {
			return "s3:DeleteObjects"
		}
		if q.Has("uploadId") {
			return "s3:CompleteMultipartUpload"
		}
		if q.Has("uploads") {
			return "s3:CreateMultipartUpload"
		}
		return "s3:Post"
	case http.MethodDelete:
		if key == "" {
			return "s3:DeleteBucket"
		}
		return "s3:DeleteObject"
	}
	return "s3:" + r.Method
}

func splitPath(p string) (bucket, key string) {
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return "", ""
	}
	bucket, key, _ = strings.Cut(p, "/")
	return bucket, key
}

func (s *Server) authorize(r *http.Request, bucket, key string, ai *authInfo) error {
	if ai != nil {
		if bucket == "" && key == "" && stsAction(r) != "" {
			return nil
		}
		if bucket != "" && !ai.allowsBucket(bucket) {
			return errAccessDenied.withMessage("This access key is not allowed to access this bucket.")
		}
		if bucket != "" && ai.Tenant != "" && ai.Tenant != "default" {
			if b, err := s.Store.GetBucket(bucket); err == nil {
				bt := b.Tenant
				if bt == "" {
					bt = "default"
				}
				if bt != ai.Tenant {
					return errAccessDenied.withMessage("This access key belongs to another tenant.")
				}
			}
		}
		if ai.Policy != "" {
			action, resource := s3ActionResource(r, bucket, key)
			ok, perr := store.PolicyAllowsWithContext(ai.Policy, action, resource, s3PolicyContext(r))
			if perr != nil || !ok {
				return errAccessDenied.withMessage("Access denied by IAM policy.")
			}
		}
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		if ai.ReadOnly && !read {
			return errAccessDenied.withMessage("This access key is read-only.")
		}
		// Scoped keys may work inside their buckets but must not create, delete or
		// reconfigure buckets. DeleteObjects is a POST without an object key, so it
		// is the one non-read bucket-level call that stays allowed.
		if len(ai.Buckets) > 0 && bucket != "" && key == "" && !read {
			if !(r.Method == http.MethodPost && r.URL.Query().Has("delete")) {
				return errAccessDenied.withMessage("Scoped access keys cannot manage buckets.")
			}
		}
		return nil
	}
	if bucket == "" {
		return errAccessDenied
	}
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		return errNoSuchBucket
	}
	if b.Policy == "public-read" && (r.Method == http.MethodGet || r.Method == http.MethodHead) && key != "" {
		// Anonymous callers may read the object itself, but not the bucket's
		// multipart or ACL sub-resources.
		q := r.URL.Query()
		if !q.Has("uploadId") && !q.Has("acl") {
			return nil
		}
	}
	return errAccessDenied.withMessage("Anonymous access is only allowed for objects in public-read buckets.")
}

func (s *Server) applyCORS(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return
	}
	settings, err := s.Store.Settings()
	if err != nil {
		return
	}
	allowed := false
	for _, o := range settings.CORSOrigins {
		if o == "*" || o == origin {
			allowed = true
			break
		}
	}
	if !allowed {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, POST, HEAD, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	w.Header().Set("Access-Control-Expose-Headers", "ETag, x-amz-request-id, x-amz-version-id, Content-Range, Accept-Ranges")
	w.Header().Set("Access-Control-Max-Age", "3600")
}

func (s *Server) route(w http.ResponseWriter, r *http.Request, bucket, key string, ai *authInfo) error {
	q := r.URL.Query()
	switch r.Method {
	case http.MethodGet:
		if bucket == "" {
			if action := stsAction(r); action != "" {
				return s.handleSTS(w, r, action)
			}
			return s.handleListBuckets(w, r, ai)
		}
		if key == "" {
			switch {
			case q.Has("location"):
				return s.handleGetLocation(w, r)
			case q.Has("versioning"):
				return s.handleGetVersioning(w, r, bucket)
			case q.Has("versions"):
				return s.handleListObjectVersions(w, r, bucket, q)
			case q.Has("object-lock"):
				return s.handleGetObjectLock(w, r, bucket)
			case q.Has("uploads"):
				return s.handleListUploads(w, r, bucket, q)
			case q.Has("acl"):
				return s.handleGetACL(w, r)
			case q.Has("policy"):
				return newError("NoSuchBucketPolicy", "The bucket policy does not exist.", http.StatusNotFound)
			case q.Has("cors"):
				return s.handleGetCORS(w, r)
			case q.Has("lifecycle"):
				return s.handleGetLifecycle(w, r, bucket)
			case q.Has("replication"):
				return s.handleGetReplication(w, r, bucket)
			default:
				return s.handleListObjects(w, r, bucket, q)
			}
		}
		if q.Get("uploadId") != "" {
			return s.handleListParts(w, r, bucket, key, q)
		}
		if q.Has("acl") {
			return s.handleGetACL(w, r)
		}
		if q.Has("retention") {
			return s.handleGetObjectRetention(w, r, bucket, key)
		}
		if q.Has("legal-hold") {
			return s.handleGetObjectLegalHold(w, r, bucket, key)
		}
		return s.handleGetObject(w, r, bucket, key, false)
	case http.MethodHead:
		if key == "" {
			if _, err := s.Store.GetBucket(bucket); err != nil {
				return errNoSuchBucket
			}
			w.WriteHeader(http.StatusOK)
			return nil
		}
		return s.handleGetObject(w, r, bucket, key, true)
	case http.MethodPut:
		if key == "" {
			if q.Has("lifecycle") {
				return s.handlePutLifecycle(w, r, bucket)
			}
			if q.Has("replication") {
				return s.handlePutReplication(w, r, bucket)
			}
			if q.Has("object-lock") {
				return s.handlePutObjectLock(w, r, bucket)
			}
			if q.Has("versioning") {
				return s.handlePutVersioning(w, r, bucket)
			}
			if q.Has("acl") {
				w.WriteHeader(http.StatusOK)
				return nil
			}
			return s.handleCreateBucket(w, r, bucket, ai)
		}
		if q.Has("retention") {
			return s.handlePutObjectRetention(w, r, bucket, key)
		}
		if q.Has("legal-hold") {
			return s.handlePutObjectLegalHold(w, r, bucket, key)
		}
		if q.Get("partNumber") != "" && q.Get("uploadId") != "" {
			return s.handleUploadPart(w, r, bucket, key, q, ai)
		}
		if r.Header.Get("x-amz-copy-source") != "" {
			return s.handleCopyObject(w, r, bucket, key, ai)
		}
		return s.handlePutObject(w, r, bucket, key, ai)
	case http.MethodPost:
		if bucket == "" && key == "" {
			if action := stsAction(r); action != "" {
				return s.handleSTS(w, r, action)
			}
		}
		if key != "" && q.Has("select") {
			return s.handleSelectObjectContent(w, r, bucket, key)
		}
		if key == "" && q.Has("delete") {
			return s.handleDeleteObjects(w, r, bucket)
		}
		if key != "" && q.Has("uploads") {
			return s.handleCreateUpload(w, r, bucket, key)
		}
		if key != "" && q.Get("uploadId") != "" {
			return s.handleCompleteUpload(w, r, bucket, key, q)
		}
		return errMethodNotAllowed
	case http.MethodDelete:
		if key == "" {
			if q.Has("lifecycle") {
				return s.handleDeleteLifecycle(w, r, bucket)
			}
			return s.handleDeleteBucket(w, r, bucket)
		}
		if q.Get("uploadId") != "" {
			return s.handleAbortUpload(w, r, bucket, key, q)
		}
		return s.handleDeleteObject(w, r, bucket, key)
	default:
		return errMethodNotAllowed
	}
}

// ---------------------------------------------------------------- bucket ops

func writeXML(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(xml.Header))
	return xml.NewEncoder(w).Encode(v)
}

func quoteETag(s string) string {
	s = strings.Trim(s, `"`)
	if s == "" {
		return ""
	}
	return `"` + s + `"`
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func hmacEqualBytes(a, b []byte) bool {
	return subtle.ConstantTimeCompare(a, b) == 1
}

func isChunkedEncoding(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "aws-chunked") ||
		strings.HasPrefix(r.Header.Get("x-amz-content-sha256"), "STREAMING-")
}

func removeIfExists(name string) error {
	err := os.Remove(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
