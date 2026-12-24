package admin

import (
	"context"
	"errors"
	"fnososs/internal/store"
	"fnososs/internal/trimapi"
	"fnososs/internal/version"
	"net/http"
	"strings"
	"time"
)

func (a *Admin) handleOverview(w http.ResponseWriter, r *http.Request) {
	stats, err := a.Store.Stats()
	if err != nil {
		writeErr(w, err)
		return
	}
	settings, _ := a.Store.Settings()
	buckets, _ := a.Store.ListBuckets()
	keys, _ := a.Store.ListKeys()
	enabled := 0
	for _, k := range keys {
		if k.Enabled {
			enabled++
		}
	}
	username, uid, _, _ := a.gatewayUser(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        version.Version,
		"startedAt":      a.Started,
		"uptimeSeconds":  int64(time.Since(a.Started).Seconds()),
		"region":         a.Cfg.Region,
		"port":           a.Cfg.Port,
		"dataDir":        a.Cfg.DataDir,
		"gatewayPrefix":  a.Cfg.GatewayPrefix,
		"rootsFallback":  a.RootsFallback,
		"endpoint":       a.endpoint(r),
		"publicEndpoint": settings.PublicEndpoint,
		"lanAddresses":   lanIPv4s(),
		"stats": map[string]any{
			"buckets":      stats.Buckets,
			"objects":      stats.Objects,
			"size":         stats.Size,
			"uploads":      stats.Uploads,
			"storageFree":  stats.StorageFree,
			"storageTotal": stats.StorageTotal,
		},
		"keys":             map[string]any{"total": len(keys), "enabled": enabled},
		"bucketsPreview":   previewBuckets(buckets),
		"requestsLastHour": a.Activity.CountLast(time.Hour),
		"user":             map[string]any{"name": username, "uid": uid},
	})
}

func previewBuckets(bs []store.Bucket) []map[string]any {
	out := make([]map[string]any, 0, len(bs))
	for i, b := range bs {
		if i >= 5 {
			break
		}
		out = append(out, map[string]any{"name": b.Name, "created": b.Created, "policy": b.Policy})
	}
	return out
}

func (a *Admin) handleListBuckets(w http.ResponseWriter, r *http.Request) {
	buckets, err := a.Store.ListBuckets()
	if err != nil {
		writeErr(w, err)
		return
	}
	items := make([]map[string]any, 0, len(buckets))
	for _, b := range buckets {
		count, size := a.Store.BucketUsage(b.Name)
		items = append(items, map[string]any{
			"name": b.Name, "created": b.Created, "policy": b.Policy,
			"size": size, "objects": count, "rootPath": b.RootPath,
			"quotaBytes": b.QuotaBytes, "lifecycleDays": b.LifecycleDays,
			"versioning": b.Versioning, "objectLockEnabled": b.ObjectLockEnabled,
			"objectLockMode": b.ObjectLockMode, "objectLockDays": b.ObjectLockDays,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *Admin) handleCreateBucket(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name       string `json:"name"`
		RootPath   string `json:"rootPath"`
		AutoCreate *bool  `json:"autoCreate"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	a.refreshAllowedRoots(r.Context())
	name := strings.TrimSpace(body.Name)
	rootPath := strings.TrimSpace(body.RootPath)
	var b store.Bucket
	var err error
	if rootPath != "" {
		if body.AutoCreate != nil && !*body.AutoCreate {
			b, err = a.Store.CreateBucketAt(name, rootPath)
		} else {
			b, err = a.Store.CreateBucketUnder(name, rootPath)
		}
	} else {
		b, err = a.Store.CreateBucketAt(name, "")
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInvalidBucketName):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "桶名称需为 3-63 位小写字母、数字、点或连字符，且以字母或数字开头结尾。"})
		case errors.Is(err, store.ErrRootPathUnauthorized):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "该目录不存在或未授权给应用。请确认文件夹已存在，并在飞牛「应用设置 → 可访问文件」中添加该文件夹，等待授权生效后再试。"})
		case errors.Is(err, store.ErrRootPathInUse):
			writeJSON(w, http.StatusConflict, map[string]any{"error": "该目录已绑定到其他存储桶，请选择另一个目录。"})
		case errors.Is(err, store.ErrInvalidRootPath):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "无法在该目录下创建存储桶目录：" + err.Error() + "。请确认上级目录已授权且应用具有写入权限（应用中心 → 应用设置 → 可访问文件）。"})
		case strings.Contains(err.Error(), "exists"):
			writeJSON(w, http.StatusConflict, map[string]any{"error": "同名存储桶已存在。"})
		default:
			writeErr(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"bucket": b})
}

// refreshAllowedRoots reloads the folders granted in fnOS. It is called before
// creating or re-pointing a bucket so a newly authorised folder works without
// restarting the app. Only /vol* paths are kept, even if the host returns more.
func (a *Admin) refreshAllowedRoots(ctx context.Context) {
	roots := store.AccessibleRootsFromEnv()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if paths, err := trimapi.SharedFolders(ctx, trimapi.AppName()); err == nil {
		roots = append(roots, paths...)
		_ = store.SaveAllowedRootsCache(a.Store.DataDir(), store.FilterVolumeRoots(roots))
	} else {
		// A failed lookup must never shrink the sandbox: an empty result here
		// would break every bucket bound to an already authorised folder.
		roots = append(roots, a.Store.AllowedRoots()...)
		roots = append(roots, store.LoadAllowedRootsCache(a.Store.DataDir())...)
	}
	a.Store.SetAllowedRoots(store.FilterVolumeRoots(roots))
}

// handleSharedFolders reports which folders the host has authorised for the app.
// It is diagnostic only: a missing token or socket must not break the console,
// so failures are returned as data with available=false.
func (a *Admin) handleSharedFolders(w http.ResponseWriter, r *http.Request) {
	paths, err := trimapi.SharedFolders(r.Context(), trimapi.AppName())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": false,
			"paths":     []string{},
			"error":     err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available": true,
		"paths":     paths,
	})
}
