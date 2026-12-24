package webdav

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"fnososs/internal/store"
)

func newTestDAV(t *testing.T) (*Handler, store.APIKey, store.APIKey) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	rw, err := st.CreateKeyScoped("rw", []string{"dav"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ro, err := st.CreateKeyScoped("ro", []string{"dav"}, true)
	if err != nil {
		t.Fatal(err)
	}
	return &Handler{Store: st}, rw, ro
}

func doDAV(t *testing.T, h *Handler, key store.APIKey, method, target, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, target, rd)
	if key.AccessKey != "" {
		req.SetBasicAuth(key.AccessKey, key.SecretKey)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestWebDAVBasicOperations(t *testing.T) {
	h, rw, ro := newTestDAV(t)
	if rec := doDAV(t, h, store.APIKey{}, "PROPFIND", "/", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", rec.Code)
	}
	if rec := doDAV(t, h, rw, "MKCOL", "/dav", "", nil); rec.Code != http.StatusCreated {
		t.Fatalf("MKCOL bucket status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := h.Store.GetBucket("dav"); err != nil {
		t.Fatalf("bucket not created: %v", err)
	}
	if rec := doDAV(t, h, rw, "PUT", "/dav/dir/hello.txt", "hello webdav", nil); rec.Code != http.StatusCreated && rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body=%s", rec.Code, rec.Body.String())
	}
	obj, err := h.Store.GetObject("dav", "dir/hello.txt")
	if err != nil || obj.Size != 12 {
		t.Fatalf("object after PUT: %+v err=%v", obj, err)
	}
	if obj.ContentType != "text/plain; charset=utf-8" {
		t.Errorf("content type = %q", obj.ContentType)
	}
	rec := doDAV(t, h, rw, "GET", "/dav/dir/hello.txt", "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello webdav" {
		t.Fatalf("GET status=%d body=%q", rec.Code, rec.Body.String())
	}
	prop := doDAV(t, h, rw, "PROPFIND", "/dav/dir/", "", map[string]string{"Depth": "1"})
	if prop.Code != http.StatusMultiStatus || !strings.Contains(prop.Body.String(), "hello.txt") {
		t.Fatalf("PROPFIND status=%d body=%s", prop.Code, prop.Body.String())
	}
	// Rename a single file.
	if rec := doDAV(t, h, rw, "MOVE", "/dav/dir/hello.txt", "", map[string]string{"Destination": "http://example.com/dav/dir/renamed.txt"}); rec.Code != http.StatusCreated && rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("MOVE status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := h.Store.GetObject("dav", "dir/hello.txt"); err == nil {
		t.Errorf("old object still present after MOVE")
	}
	if got, err := h.Store.GetObject("dav", "dir/renamed.txt"); err != nil || got.Size != 12 {
		t.Fatalf("renamed object: %+v err=%v", got, err)
	}
	// Read-only key can read but not write or delete.
	if rec := doDAV(t, h, ro, "GET", "/dav/dir/renamed.txt", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("ro GET status=%d", rec.Code)
	}
	if rec := doDAV(t, h, ro, "PUT", "/dav/x.txt", "x", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("ro PUT status=%d, want 403", rec.Code)
	}
	if rec := doDAV(t, h, ro, "DELETE", "/dav/dir/renamed.txt", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("ro DELETE status=%d, want 403", rec.Code)
	}
	// Write into a bucket outside the key scope is rejected.
	if rec := doDAV(t, h, rw, "PUT", "/other/x.txt", "x", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("out-of-scope PUT status=%d, want 403", rec.Code)
	}
	if rec := doDAV(t, h, rw, "DELETE", "/dav/dir/renamed.txt", "", nil); rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("DELETE status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := h.Store.GetObject("dav", "dir/renamed.txt"); err == nil {
		t.Errorf("object still present after DELETE")
	}
}
