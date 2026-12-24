package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func adminTestGet(t *testing.T, a *Admin, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	return rec
}

func TestPublicLandingAndAdminPath(t *testing.T) {
	a := archiveAdmin(t)

	rec := adminTestGet(t, a, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "fnOS OSS") || !strings.Contains(body, "轻量对象存储") {
		t.Fatalf("landing page missing product copy: %s", body[:min(200, len(body))])
	}
	if !strings.Contains(body, "https://github.com/SPACE-STU/fnos-oss-plus/releases/latest") {
		t.Fatal("landing page missing default download link")
	}
	if strings.Contains(body, "__DOWNLOAD_URL__") {
		t.Fatal("landing page contains unresolved download placeholder")
	}
	if strings.Contains(body, "/download/fnos-oss_") {
		t.Fatal("landing page must not expose direct fpk download links")
	}
	if strings.Contains(body, "/console") || strings.Contains(body, "__ADMIN_URL__") || strings.Contains(body, "管理后台") || strings.Contains(body, "租户") {
		t.Fatal("landing page must not expose the admin path or tenant marketing copy")
	}
	if strings.Contains(body, "<base href=") {
		t.Fatal("landing page should not be the admin SPA index")
	}

	a.Cfg.DownloadURL = "https://example.com/share"
	rec = adminTestGet(t, a, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https://example.com/share") {
		t.Fatalf("custom download URL not rendered: %d", rec.Code)
	}

	rec = adminTestGet(t, a, "/console/")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /console/ = %d", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "<base href=\"/console/\">") {
		t.Fatal("admin index missing /console/ base href")
	}
	if !strings.Contains(body, "assets/app.js") {
		t.Fatal("admin index missing app script")
	}

	rec = adminTestGet(t, a, "/console")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<base href=\"/console/\">") {
		t.Fatalf("GET /console = %d", rec.Code)
	}

	rec = adminTestGet(t, a, "/console/assets/app.js")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("GET /console/assets/app.js = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}

	rec = adminTestGet(t, a, "/console/api/session")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "authMode") {
		t.Fatalf("GET /console/api/session = %d %s", rec.Code, rec.Body.String())
	}

	rec = adminTestGet(t, a, "/app/fnos-oss/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<base href=\"/app/fnos-oss/\">") {
		t.Fatalf("GET /app/fnos-oss/ = %d", rec.Code)
	}
	rec = adminTestGet(t, a, "/app/fnos-oss/console/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<base href=\"/app/fnos-oss/console/\">") {
		t.Fatalf("GET /app/fnos-oss/console/ = %d", rec.Code)
	}

	a.Cfg.AdminPath = "/ops"
	rec = adminTestGet(t, a, "/ops/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<base href=\"/ops/\">") {
		t.Fatalf("GET /ops/ = %d", rec.Code)
	}
	rec = adminTestGet(t, a, "/context/")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown public path should 404, got %d", rec.Code)
	}
	rec = adminTestGet(t, a, "/download/fnos-oss_1.0.44_x86.fpk")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("direct download should be disabled, got %d", rec.Code)
	}
}
