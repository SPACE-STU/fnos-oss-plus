package admin

import (
	"errors"
	"fnososs/internal/store"
	"net/http"
	"strings"
)

// handlePatchBucket re-points a bucket at another folder. Files never move:
// after restoring a data volume on a new NAS the folder usually has a different
// path, and this is how the bucket is reconnected to it.
func (a *Admin) handlePatchBucket(w http.ResponseWriter, r *http.Request, name string) {
	var body struct {
		RootPath          *string                `json:"rootPath"`
		QuotaBytes        *int64                 `json:"quotaBytes"`
		LifecycleDays     *int                   `json:"lifecycleDays"`
		Versioning        *string                `json:"versioning"`
		ObjectLockEnabled *bool                  `json:"objectLockEnabled"`
		ObjectLockMode    *string                `json:"objectLockMode"`
		ObjectLockDays    *int                   `json:"objectLockDays"`
		LifecycleRules    *[]store.LifecycleRule `json:"lifecycleRules"`
		Tenant            *string                `json:"tenant"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.RootPath == nil && body.QuotaBytes == nil && body.LifecycleDays == nil &&
		body.Versioning == nil && body.ObjectLockEnabled == nil && body.ObjectLockMode == nil && body.ObjectLockDays == nil &&
		body.LifecycleRules == nil && body.Tenant == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少要修改的字段：rootPath、quotaBytes、lifecycleDays、versioning 或对象锁配置。"})
		return
	}
	b, err := a.Store.GetBucket(name)
	if err != nil {
		if errors.Is(err, store.ErrBucketNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
			return
		}
		writeErr(w, err)
		return
	}
	if body.RootPath != nil {
		a.refreshAllowedRoots(r.Context())
		b, err = a.Store.SetBucketRoot(name, *body.RootPath)
		switch {
		case err == nil:
		case errors.Is(err, store.ErrBucketNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
			return
		case errors.Is(err, store.ErrRootPathUnauthorized):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "该目录不存在或未授权给应用。请确认文件夹已存在，并在飞牛「应用设置 → 可访问文件」中添加该文件夹，等待授权生效后再试。"})
			return
		case errors.Is(err, store.ErrRootPathInUse):
			writeJSON(w, http.StatusConflict, map[string]any{"error": "该目录已绑定到其他存储桶，请选择另一个目录。"})
			return
		case errors.Is(err, store.ErrInvalidRootPath):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "目录不可用：" + err.Error() + "。请确认目录存在，并在“应用中心 → 应用设置 → 可访问文件”中授权给本应用。"})
			return
		default:
			writeErr(w, err)
			return
		}
	}
	if body.QuotaBytes != nil {
		b, err = a.Store.SetBucketQuota(name, *body.QuotaBytes)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrInvalidQuota):
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "配额必须是非负整数（字节）。"})
			default:
				writeErr(w, err)
			}
			return
		}
	}
	if body.LifecycleDays != nil {
		b, err = a.Store.SetBucketLifecycle(name, *body.LifecycleDays)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrInvalidLifecycle):
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "生命周期天数应在 0 到 36500 之间。"})
			default:
				writeErr(w, err)
			}
			return
		}
	}
	if body.LifecycleRules != nil {
		b, err = a.Store.SetBucketLifecycleRules(name, *body.LifecycleRules)
		if err != nil {
			if errors.Is(err, store.ErrInvalidLifecycleRule) {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "生命周期规则无效：" + err.Error()})
				return
			}
			writeErr(w, err)
			return
		}
	}
	if body.Tenant != nil {
		tenant := strings.TrimSpace(*body.Tenant)
		if tenant == "" {
			tenant = "default"
		}
		if !store.ValidTenantName(tenant) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "租户名称只能包含字母、数字、点、下划线和连字符。"})
			return
		}
		b, err = a.Store.SetBucketTenant(name, tenant)
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	if body.Versioning != nil {
		b, err = a.Store.SetBucketVersioning(name, *body.Versioning)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrInvalidVersioning):
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "版本控制状态只能是 Enabled 或 Suspended。"})
			case errors.Is(err, store.ErrVersioningUnsupported):
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "文件夹绑定的存储桶不支持版本控制与对象锁，请使用内部存储桶。"})
			case errors.Is(err, store.ErrInvalidObjectLock):
				writeJSON(w, http.StatusConflict, map[string]any{"error": "已启用对象锁的存储桶不能暂停版本控制。"})
			default:
				writeErr(w, err)
			}
			return
		}
	}
	if body.ObjectLockEnabled != nil || body.ObjectLockMode != nil || body.ObjectLockDays != nil {
		enabled := true
		if body.ObjectLockEnabled != nil {
			enabled = *body.ObjectLockEnabled
		}
		mode := b.ObjectLockMode
		if body.ObjectLockMode != nil {
			mode = *body.ObjectLockMode
		}
		days := b.ObjectLockDays
		if body.ObjectLockDays != nil {
			days = *body.ObjectLockDays
		}
		if !enabled && body.ObjectLockEnabled != nil && body.ObjectLockMode == nil && body.ObjectLockDays == nil {
			mode, days = "", 0
		}
		b, err = a.Store.SetBucketObjectLock(name, enabled, mode, days)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrInvalidObjectLock):
				writeJSON(w, http.StatusConflict, map[string]any{"error": "对象锁开启后不可关闭；保留策略需指定 GOVERNANCE/COMPLIANCE 以及 1–36500 天。"})
			case errors.Is(err, store.ErrVersioningUnsupported):
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "文件夹绑定的存储桶不支持版本控制与对象锁，请使用内部存储桶。"})
			default:
				writeErr(w, err)
			}
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bucket": b})
}

func (a *Admin) handleDeleteBucket(w http.ResponseWriter, r *http.Request, name string) {
	err := a.Store.DeleteBucket(name)
	switch err {
	case nil:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case store.ErrBucketNotFound:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
	case store.ErrBucketNotEmpty:
		writeJSON(w, http.StatusConflict, map[string]any{"error": "存储桶非空，请先删除其中的对象。"})
	default:
		writeErr(w, err)
	}
}

func (a *Admin) handlePatchPolicy(w http.ResponseWriter, r *http.Request, name string) {
	var body struct {
		Policy string `json:"policy"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Policy != "private" && body.Policy != "public-read" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "策略只能是 private 或 public-read。"})
		return
	}
	if err := a.Store.SetBucketPolicy(name, body.Policy); err != nil {
		if err == store.ErrBucketNotFound {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "存储桶不存在。"})
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "policy": body.Policy})
}
