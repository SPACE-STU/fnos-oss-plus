package admin

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"fnososs/internal/webui"
)

// serveSite serves the public marketing landing page. The management console
// lives under the configured admin path instead of the public root.
func (a *Admin) serveSite(w http.ResponseWriter, r *http.Request) {
	data, err := webui.Assets.ReadFile("site/index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

// serveDownload serves public fpk packages placed in <dataDir>/downloads.
// Only plain .fpk file names are accepted; directory listing and traversal are
// rejected.
func (a *Admin) serveDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/download/")
	if name == "" || strings.HasPrefix(name, ".") || name != path.Base(name) || strings.ContainsAny(name, "\\/") || !strings.HasSuffix(strings.ToLower(name), ".fpk") {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(a.Store.DataDir(), "downloads", name)
	fi, err := os.Stat(full)
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFile(w, r, full)
}
