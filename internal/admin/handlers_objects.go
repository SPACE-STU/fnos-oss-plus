package admin

import (
	"archive/zip"
	"crypto/md5"
	"fmt"
	"fnososs/internal/store"
	"io"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (a *Admin) handleListObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	q := r.URL.Query()
	prefix := q.Get("prefix")
	delimiter := q.Get("delimiter")
	after := q.Get("after")
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	res, err := a.Store.ListObjects(bucket, prefix, delimiter, after, limit)
	if err != nil {
		if err == store.ErrBucketNotFound {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
			return
		}
		writeErr(w, err)
		return
	}
	next := ""
	if res.IsTruncated && len(res.Objects) > 0 {
		next = res.Objects[len(res.Objects)-1].Key
	}
	items := make([]map[string]any, 0, len(res.Objects))
	for _, o := range res.Objects {
		items = append(items, map[string]any{
			"key": o.Key, "size": o.Size, "etag": o.ETag,
			"modified": o.ModTime, "contentType": o.ContentType,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "prefixes": res.CommonPrefixes,
		"prefix": prefix, "truncated": res.IsTruncated, "next": next,
	})
}

func (a *Admin) handleGetObject(w http.ResponseWriter, r *http.Request, bucket string) {
	key := r.URL.Query().Get("key")
	versionID := r.URL.Query().Get("versionId")
	f, o, err := a.Store.OpenObjectVersion(bucket, key, versionID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "对象不存在。"})
		return
	}
	defer f.Close()
	if r.URL.Query().Get("meta") == "1" {
		writeJSON(w, http.StatusOK, map[string]any{"object": o})
		return
	}
	ct := normalizeContentType(o.ContentType)
	w.Header().Set("Content-Type", o.ContentType)
	w.Header().Set("ETag", `"`+o.ETag+`"`)
	// The admin console shares an origin with this API, so only types that the
	// browser renders without executing markup are shown inline. Anything else
	// (HTML, XML, unknown binaries) is forced to download even when the URL is
	// opened directly.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Keep previews from going stale after an object is overwritten, while the
	// ETag still turns repeated Range requests into cheap 304s.
	w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")

	disposition := "attachment"
	if r.URL.Query().Get("download") != "1" && previewableType(ct) {
		disposition = "inline"
	}
	// FormatMediaType escapes non-ASCII names as filename*=utf-8''…, which
	// keeps Chinese object names from turning into mojibake.
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": path.Base(o.Key)}))
	if ct == "image/svg+xml" {
		// An SVG opened as a document can run script; sandboxing the document
		// removes that path while leaving <img> rendering unaffected.
		w.Header().Set("Content-Security-Policy", "sandbox")
	}
	http.ServeContent(w, r, o.Key, o.ModTime, f)
}

// previewableTypes lists the content types the admin console can safely show
// inline: images, video and PDF. Keep this in sync with previewKind() in app.js.
var previewableTypes = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/gif":       true,
	"image/webp":      true,
	"image/avif":      true,
	"image/bmp":       true,
	"image/svg+xml":   true,
	"video/mp4":       true,
	"video/webm":      true,
	"video/ogg":       true,
	"application/pdf": true,
}

func normalizeContentType(v string) string {
	return strings.ToLower(strings.TrimSpace(strings.SplitN(v, ";", 2)[0]))
}

func previewableType(ct string) bool {
	return previewableTypes[normalizeContentType(ct)]
}

// handleArchiveBucket streams a bucket (or one prefix inside it) as a zip.
// The console only loads 500 rows at a time, so this is the only way to hand a
// user a complete copy without asking them to install an S3 client.
func (a *Admin) handleArchiveBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	if _, err := a.Store.GetBucket(bucket); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
		return
	}
	prefix := r.URL.Query().Get("prefix")
	fileName := bucket + ".zip"
	if trimmed := strings.Trim(prefix, "/"); trimmed != "" {
		fileName = path.Base(trimmed) + ".zip"
	}
	// A zip is streamed, so its length is unknown up front and the browser
	// cannot show a progress bar. Keep it out of caches either way.
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	zw := zip.NewWriter(w)
	defer zw.Close()

	after := ""
	for {
		res, err := a.Store.ListObjects(bucket, prefix, "", after, 500)
		if err != nil {
			// Headers are already sent, so the only honest signal left is to
			// stop writing: the archive ends truncated instead of looking big.
			return
		}
		for _, o := range res.Objects {
			if err := writeZipEntry(zw, a.Store, bucket, o); err != nil {
				// An object can vanish between the listing and the read. Skip
				// it rather than failing the whole download.
				continue
			}
		}
		if !res.IsTruncated || len(res.Objects) == 0 {
			return
		}
		after = res.Objects[len(res.Objects)-1].Key
	}
}

func writeZipEntry(zw *zip.Writer, st *store.Store, bucket string, o store.Object) error {
	f, meta, err := st.OpenObject(bucket, o.Key)
	if err != nil {
		return err
	}
	defer f.Close()
	h := &zip.FileHeader{Name: o.Key, Method: zip.Deflate, Modified: meta.ModTime}
	h.SetMode(0o644)
	dst, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, f)
	return err
}

func (a *Admin) handleDeleteObject(w http.ResponseWriter, r *http.Request, bucket string) {
	q := r.URL.Query()
	key := q.Get("key")
	versionID := q.Get("versionId")
	bypass := q.Get("bypass") == "true"
	if versionID != "" {
		o, err := a.Store.DeleteVersion(bucket, key, versionID, bypass)
		if err != nil {
			writeVersionError(w, err, versionID)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deletedVersionId": o.VersionID})
		return
	}
	res, err := a.Store.DeleteObjectForS3(bucket, key, "", false)
	if err != nil {
		writeVersionError(w, err, "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "deleteMarker": res.DeleteMarker, "versionId": res.VersionID,
		"deleteMarkerVersionId": res.DeleteMarkerVersionID,
	})
}

func (a *Admin) handleUpload(w http.ResponseWriter, r *http.Request, bucket string) {
	if _, err := a.Store.GetBucket(bucket); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
		return
	}
	// The S3 endpoint enforces the configured per-object limit, so the console
	// must too: otherwise a second path can fill the disk past that setting.
	maxSize := int64(0)
	if settings, err := a.Store.Settings(); err == nil {
		maxSize = settings.MaxUploadSize
	}
	bodyLimit := int64(64 << 30)
	if maxSize > 0 {
		bodyLimit = maxSize + (1 << 20)
	}
	// Allow generous admin uploads but never buffer the whole object in memory.
	r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
	reader, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请使用 multipart/form-data 上传。"})
		return
	}
	prefix := r.URL.Query().Get("prefix")
	key := ""
	var filePart io.Reader
	contentType := "application/octet-stream"
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取上传内容失败。"})
			return
		}
		name := part.FormName()
		if name == "key" {
			raw, _ := io.ReadAll(io.LimitReader(part, 4096))
			key = string(raw)
			continue
		}
		if name == "file" {
			filePart = part
			if part.FileName() != "" {
				key = part.FileName()
			}
			if ct := part.Header.Get("Content-Type"); ct != "" {
				contentType = ct
			}
			break
		}
	}
	if filePart == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 file 字段。"})
		return
	}
	key = strings.TrimPrefix(path.Clean("/"+key), "/")
	if key == "" || key == "." || strings.HasSuffix(key, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "对象名称无效。"})
		return
	}
	key = prefix + key
	if !store.ValidObjectKey(key) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "对象名称无效。"})
		return
	}
	// Browsers on Windows often label HEIC/HEIF as application/octet-stream.
	// Infer a useful type from the extension so clients and previews can see it.
	if contentType == "" || contentType == "application/octet-stream" {
		if ct := contentTypeByExtension(key); ct != "" {
			contentType = ct
		}
	}
	tmp, err := a.Store.TempFile()
	if err != nil {
		writeErr(w, err)
		return
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		_ = removeFile(tmpName)
	}()
	h := md5.New()
	var src io.Reader = filePart
	if maxSize > 0 {
		// Read one extra byte so an oversized file is rejected instead of being
		// silently truncated at the limit.
		src = io.LimitReader(filePart, maxSize+1)
	}
	n, err := io.Copy(io.MultiWriter(tmp, h), src)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "上传中断：" + err.Error()})
		return
	}
	if maxSize > 0 && n > maxSize {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
			"error": "单个对象最多 " + formatUploadLimit(maxSize) + "，可在「通用设置 → 跨域与上传限制」中调整。",
		})
		return
	}
	if err := tmp.Close(); err != nil {
		writeErr(w, err)
		return
	}
	meta := store.Object{
		Key: key, Size: n, ETag: fmt.Sprintf("%x", h.Sum(nil)),
		ModTime: time.Now().UTC(), ContentType: contentType, StorageClass: "STANDARD",
	}
	if err := a.Store.SaveObjectFile(bucket, meta, tmpName); err != nil {
		writeErr(w, err)
		return
	}
	saved := meta
	if cur, gerr := a.Store.GetObject(bucket, key); gerr == nil {
		saved = cur
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": saved})
}

// formatUploadLimit renders the configured limit the same way the settings
// page does (whole megabytes) while still handling API-set values.
func formatUploadLimit(n int64) string {
	const mib = int64(1 << 20)
	switch {
	case n >= mib && n%mib == 0:
		return fmt.Sprintf("%d MB", n/mib)
	case n >= mib:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mib))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d 字节", n)
	}
}

// contentTypeByExtension fills in the gaps where browsers send
// application/octet-stream for formats the OS does not register.
func contentTypeByExtension(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".heic":
		return "image/heic"
	case ".heif":
		return "image/heif"
	}
	return mime.TypeByExtension(filepath.Ext(name))
}
