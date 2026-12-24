package swift

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"fnososs/internal/store"
)

func TestSwiftGateway(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key, err := st.CreateKey("swift")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{Store: st}
	// auth
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9190/auth/v1.0", nil)
	req.Header.Set("X-Auth-User", key.AccessKey)
	req.Header.Set("X-Auth-Key", key.SecretKey)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("X-Auth-Token") == "" || !strings.Contains(rec.Header().Get("X-Storage-Url"), "/v1/AUTH_") {
		t.Fatalf("auth failed: %d %v", rec.Code, rec.Header())
	}
	tok := rec.Header().Get("X-Auth-Token")
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:9190"+path, strings.NewReader(body))
		req.Header.Set("X-Auth-Token", tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if w := do(http.MethodPut, "/v1/AUTH_x/swb", ""); w.Code != 201 {
		t.Fatalf("put container: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPut, "/v1/AUTH_x/swb/dir/a.txt", "swift hello"); w.Code != 201 {
		t.Fatalf("put object: %d %s", w.Code, w.Body.String())
	}
	w := do(http.MethodGet, "/v1/AUTH_x/swb/dir/a.txt", "")
	if w.Code != 200 || w.Body.String() != "swift hello" {
		t.Fatalf("get object: %d %q", w.Code, w.Body.String())
	}
	if lw := do(http.MethodGet, "/v1/AUTH_x/swb", ""); lw.Code != 200 || !strings.Contains(lw.Body.String(), "dir/a.txt") {
		t.Fatalf("list container: %d %q", lw.Code, lw.Body.String())
	}
	if aw := do(http.MethodGet, "/v1/AUTH_x", ""); aw.Code != 200 || !strings.Contains(aw.Body.String(), "swb") {
		t.Fatalf("list account: %d %q", aw.Code, aw.Body.String())
	}
	if dw := do(http.MethodDelete, "/v1/AUTH_x/swb/dir/a.txt", ""); dw.Code != 204 {
		t.Fatalf("delete object: %d %s", dw.Code, dw.Body.String())
	}
	// anonymous rejected
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9190/v1/AUTH_x/swb", nil)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != 401 {
		t.Fatalf("anonymous status %d", rec2.Code)
	}
	_ = io.Discard
}
