package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if !strings.Contains(body, "/download/fnos-oss_1.0.44_x86.fpk") || !strings.Contains(body, "/download/fnos-oss_1.0.44_arm.fpk") {
		t.Fatal("landing page missing fpk download links")
	}
	if strings.Contains(body, "/console") || strings.Contains(body, "__ADMIN_URL__") || strings.Contains(body, "管理后台") || strings.Contains(body, "租户") {
		t.Fatal("landing page must not expose the admin path or tenant marketing copy")
	}
	if strings.Contains(body, "<base href=") {
		t.Fatal("landing page should not be the admin SPA index")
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
}

func TestPublicFPKDownload(t *testing.T) {
	a := archiveAdmin(t)
	dir := filepath.Join(a.Store.DataDir(), "downloads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := []byte("sanitized-fpk-bytes")
	if err := os.WriteFile(filepath.Join(dir, "fnos-oss_1.0.44_x86.fpk"), want, 0o644); err != nil {
		t.Fatal(err)
	}

	rec := adminTestGet(t, a, "/download/fnos-oss_1.0.44_x86.fpk")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("download fpk = %d body=%q", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "fnos-oss_1.0.44_x86.fpk") {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}

	for _, target := range []string{"/download/", "/download/evil.txt", "/download/../secret.fpk", "/download/.hidden.fpk", "/download/missing.fpk"} {
		rec = adminTestGet(t, a, target)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", target, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/download/fnos-oss_1.0.44_x86.fpk", nil)
	rec = httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST download = %d, want 405", rec.Code)
	}
}
