package admin

import (
	"html"
	"net/http"
	"strings"

	"fnososs/internal/config"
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
	downloadURL := strings.TrimSpace(a.Cfg.DownloadURL)
	if downloadURL == "" {
		downloadURL = config.DefaultDownloadURL
	}
	page := strings.ReplaceAll(string(data), "__DOWNLOAD_URL__", html.EscapeString(downloadURL))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(page))
}
