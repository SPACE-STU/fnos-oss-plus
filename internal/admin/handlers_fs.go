package admin

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"fnososs/internal/store"
)

func (a *Admin) handleFSList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	a.refreshAllowedRoots(r.Context())
	roots := a.Store.AllowedRoots()
	p := strings.TrimSpace(r.URL.Query().Get("path"))
	if p == "" {
		writeJSON(w, http.StatusOK, map[string]any{"path": "", "parent": "", "roots": roots, "dirs": []store.DirEntry{}})
		return
	}
	real, dirs, err := a.Store.ListAuthorizedDirs(p)
	if err != nil {
		a.writeFSDirError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":   real,
		"parent": store.ParentWithinRoots(real, roots),
		"roots":  roots,
		"dirs":   dirs,
	})
}

func (a *Admin) handleFSMkdir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Parent string `json:"parent"`
		Name   string `json:"name"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	a.refreshAllowedRoots(r.Context())
	target, err := a.Store.CreateAuthorizedDir(body.Parent, body.Name)
	if err != nil {
		a.writeFSDirError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": target})
}

func (a *Admin) writeFSDirError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrRootPathUnauthorized):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "该目录不存在或未授权给应用。请先确认文件夹存在，并在飞牛「应用设置 → 可访问文件」中授权该目录。"})
	case errors.Is(err, store.ErrInvalidDirName):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "文件夹名称需为单个目录名，不能包含斜杠或 ..。"})
	case errors.Is(err, store.ErrDirExists):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "同名文件夹已存在，请直接选择它或换一个名称。"})
	case errors.Is(err, os.ErrNotExist):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "上级目录不存在，请刷新后重试。"})
	case errors.Is(err, store.ErrInvalidRootPath):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error() + "。请确认应用具有该目录的写入权限（应用中心 → 应用设置 → 可访问文件）。"})
	default:
		writeErr(w, err)
	}
}
