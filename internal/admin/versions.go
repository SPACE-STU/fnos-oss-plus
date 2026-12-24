package admin

import (
	"errors"
	"fnososs/internal/store"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (a *Admin) handleListVersions(w http.ResponseWriter, r *http.Request, bucket string) {
	b, err := a.Store.GetBucket(bucket)
	if err != nil {
		if errors.Is(err, store.ErrBucketNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
			return
		}
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	prefix := q.Get("prefix")
	max := 1000
	if v := q.Get("max"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < max {
			max = n
		}
	}
	res, err := a.Store.ListObjectVersions(bucket, prefix, "", "", "", max)
	if err != nil {
		writeErr(w, err)
		return
	}
	type row struct {
		o      store.Object
		marker bool
	}
	rows := make([]row, 0, len(res.Versions)+len(res.DeleteMarkers))
	for _, o := range res.Versions {
		rows = append(rows, row{o: o})
	}
	for _, o := range res.DeleteMarkers {
		rows = append(rows, row{o: o, marker: true})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].o.Key != rows[j].o.Key {
			return rows[i].o.Key < rows[j].o.Key
		}
		if !rows[i].o.ModTime.Equal(rows[j].o.ModTime) {
			return rows[i].o.ModTime.After(rows[j].o.ModTime)
		}
		return rows[i].o.VersionID > rows[j].o.VersionID
	})
	items := make([]map[string]any, 0, len(rows))
	for _, rw := range rows {
		o := rw.o
		items = append(items, map[string]any{
			"key": o.Key, "versionId": o.VersionID, "size": o.Size, "etag": o.ETag,
			"modified": o.ModTime, "contentType": o.ContentType,
			"deleteMarker": rw.marker, "isLatest": a.Store.IsLatestVersion(bucket, o.Key, o.VersionID),
			"retentionMode": o.RetentionMode, "retainUntil": o.RetainUntil, "legalHold": o.LegalHold,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bucket": bucket, "versioning": b.Versioning,
		"objectLockEnabled": b.ObjectLockEnabled, "objectLockMode": b.ObjectLockMode,
		"objectLockDays": b.ObjectLockDays,
		"items":          items, "truncated": res.IsTruncated,
		"nextKeyMarker": res.NextKeyMarker, "nextVersionIdMarker": res.NextVersionIDMarker,
	})
}

func writeVersionError(w http.ResponseWriter, err error, versionID string) {
	switch {
	case errors.Is(err, store.ErrObjectLocked):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "对象受保留策略或法务保留保护，当前操作被拒绝。"})
	case errors.Is(err, store.ErrInvalidRetention):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "保留期限必须是将来的时间，模式为 GOVERNANCE 或 COMPLIANCE。"})
	case errors.Is(err, store.ErrInvalidObjectLock), errors.Is(err, store.ErrVersioningUnsupported):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, store.ErrObjectNotFound):
		if versionID != "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "对象版本不存在。"})
		} else {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "对象不存在。"})
		}
	case errors.Is(err, store.ErrBucketNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
	default:
		writeErr(w, err)
	}
}

func (a *Admin) handlePutRetention(w http.ResponseWriter, r *http.Request, bucket string) {
	var body struct {
		Key         string `json:"key"`
		VersionID   string `json:"versionId"`
		Mode        string `json:"mode"`
		RetainUntil string `json:"retainUntil"`
		Bypass      bool   `json:"bypass"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	var until time.Time
	if strings.TrimSpace(body.RetainUntil) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(body.RetainUntil))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "保留截止时间格式无效，应为 RFC3339。"})
			return
		}
		until = t.UTC()
	}
	o, err := a.Store.SetObjectRetention(bucket, body.Key, body.VersionID, body.Mode, until, body.Bypass)
	if err != nil {
		writeVersionError(w, err, body.VersionID)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "object": o})
}

func (a *Admin) handlePutLegalHold(w http.ResponseWriter, r *http.Request, bucket string) {
	var body struct {
		Key       string `json:"key"`
		VersionID string `json:"versionId"`
		On        *bool  `json:"on"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.On == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 on 字段。"})
		return
	}
	o, err := a.Store.SetObjectLegalHold(bucket, body.Key, body.VersionID, *body.On)
	if err != nil {
		writeVersionError(w, err, body.VersionID)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "object": o})
}
