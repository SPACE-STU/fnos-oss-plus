package s3

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func putWithHeaders(t *testing.T, s *Server, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	key, err := s.Store.ListKeys()
	if err != nil || len(key) == 0 {
		t.Fatalf("list keys: %v", err)
	}
	req, err := http.NewRequest(method, "http://127.0.0.1:9100"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = req.URL.Host
	req.ContentLength = int64(len(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	signHeaderRequest(req, key[0], s.Region, sha256Hex([]byte(body)), time.Now())
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestVersioningS3Lifecycle(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := doRequest(t, s, "PUT", "/docs", ""); rec.Code != http.StatusOK {
		t.Fatalf("create bucket status = %d, body = %s", rec.Code, rec.Body.String())
	}
	enabled := `<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>Enabled</Status></VersioningConfiguration>`
	if rec := doRequest(t, s, "PUT", "/docs?versioning=", enabled); rec.Code != http.StatusOK {
		t.Fatalf("enable versioning status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "GET", "/docs?versioning=", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Enabled") {
		t.Fatalf("get versioning status = %d, body = %s", rec.Code, rec.Body.String())
	}
	v1rec := doRequest(t, s, "PUT", "/docs/k.txt", "one")
	if v1rec.Code != http.StatusOK {
		t.Fatalf("put v1 = %d %s", v1rec.Code, v1rec.Body.String())
	}
	v2rec := doRequest(t, s, "PUT", "/docs/k.txt", "two")
	if v2rec.Code != http.StatusOK {
		t.Fatalf("put v2 = %d %s", v2rec.Code, v2rec.Body.String())
	}
	v1, v2 := v1rec.Header().Get("x-amz-version-id"), v2rec.Header().Get("x-amz-version-id")
	if v1 == "" || v2 == "" || v1 == v2 {
		t.Fatalf("version ids v1=%q v2=%q", v1, v2)
	}
	if rec := doRequest(t, s, "GET", "/docs/k.txt", ""); rec.Body.String() != "two" {
		t.Fatalf("current = %q", rec.Body.String())
	}
	rec := doRequest(t, s, "GET", "/docs?versions=", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), v1) || !strings.Contains(rec.Body.String(), v2) {
		t.Fatalf("list versions = %d %s", rec.Code, rec.Body.String())
	}
	dm := doRequest(t, s, "DELETE", "/docs/k.txt", "")
	if (dm.Code != http.StatusNoContent && dm.Code != http.StatusOK) || dm.Header().Get("x-amz-delete-marker") != "true" {
		t.Fatalf("delete = %d %s headers=%v", dm.Code, dm.Body.String(), dm.Header())
	}
	dmID := dm.Header().Get("x-amz-version-id")
	if rec := doRequest(t, s, "GET", "/docs/k.txt", ""); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "NoSuchKey") {
		t.Fatalf("get after delete marker = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "GET", "/docs/k.txt?versionId="+v1, ""); rec.Code != http.StatusOK || rec.Body.String() != "one" {
		t.Fatalf("get old version = %d %q", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "GET", "/docs/k.txt?versionId=missing", ""); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "NoSuchVersion") {
		t.Fatalf("get missing version = %d %s", rec.Code, rec.Body.String())
	}
	// GET on a delete marker by version id returns 405 with marker headers.
	if rec := doRequest(t, s, "GET", "/docs/k.txt?versionId="+dmID, ""); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("x-amz-delete-marker") != "true" {
		t.Fatalf("get delete marker = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "DELETE", "/docs/k.txt?versionId="+dmID, ""); rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("delete marker version = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "GET", "/docs/k.txt", ""); rec.Code != http.StatusOK || rec.Body.String() != "two" {
		t.Fatalf("after removing marker = %d %q", rec.Code, rec.Body.String())
	}
	// Suspended versioning writes a null version that replaces the current object.
	suspended := `<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>Suspended</Status></VersioningConfiguration>`
	if rec := doRequest(t, s, "PUT", "/docs?versioning=", suspended); rec.Code != http.StatusOK {
		t.Fatalf("suspend = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "PUT", "/docs/k.txt", "null-one"); rec.Code != http.StatusOK || rec.Header().Get("x-amz-version-id") != "null" {
		t.Fatalf("null put = %d version=%q", rec.Code, rec.Header().Get("x-amz-version-id"))
	}
	if rec := doRequest(t, s, "GET", "/docs/k.txt", ""); rec.Body.String() != "null-one" {
		t.Fatalf("null current = %q", rec.Body.String())
	}
}

func TestObjectLockS3RetentionAndLegalHold(t *testing.T) {
	s, _ := newTestServer(t)
	rec := putWithHeaders(t, s, "PUT", "/locked", "", map[string]string{"x-amz-bucket-object-lock-enabled": "true"})
	if rec.Code != http.StatusOK {
		t.Fatalf("create lock bucket = %d %s", rec.Code, rec.Body.String())
	}
	until := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	put := putWithHeaders(t, s, "PUT", "/locked/doc.txt", "secret", map[string]string{
		"x-amz-object-lock-mode":              "COMPLIANCE",
		"x-amz-object-lock-retain-until-date": until,
	})
	if put.Code != http.StatusOK {
		t.Fatalf("locked put = %d %s", put.Code, put.Body.String())
	}
	vid := put.Header().Get("x-amz-version-id")
	if vid == "" {
		t.Fatal("bucket with object lock must enable versioning and return version id")
	}
	if rec := doRequest(t, s, "GET", "/locked?object-lock=", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ObjectLockEnabled") {
		t.Fatalf("get object lock = %d %s", rec.Code, rec.Body.String())
	}
	cfg := `<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>COMPLIANCE</Mode><Days>2</Days></DefaultRetention></Rule></ObjectLockConfiguration>`
	if rec := doRequest(t, s, "PUT", "/locked?object-lock=", cfg); rec.Code != http.StatusOK {
		t.Fatalf("put object lock config = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "GET", "/locked?object-lock=", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "COMPLIANCE") || !strings.Contains(rec.Body.String(), "<Days>2</Days>") {
		t.Fatalf("get object lock after put = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "DELETE", "/locked/doc.txt?versionId="+vid+"&bypass=true", ""); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "AccessDenied") {
		t.Fatalf("delete COMPLIANCE with bypass = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "GET", "/locked/doc.txt?retention=&versionId="+vid, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "COMPLIANCE") {
		t.Fatalf("get retention = %d %s", rec.Code, rec.Body.String())
	}
	lh := `<LegalHold><Status>ON</Status></LegalHold>`
	if rec := doRequest(t, s, "PUT", "/locked/doc.txt?legal-hold=&versionId="+vid, lh); rec.Code != http.StatusOK {
		t.Fatalf("put legal hold = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "GET", "/locked/doc.txt?legal-hold=&versionId="+vid, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ON") {
		t.Fatalf("get legal hold = %d %s", rec.Code, rec.Body.String())
	}
	// A bucket without object lock rejects lock headers on PUT.
	if rec := doRequest(t, s, "PUT", "/plain", ""); rec.Code != http.StatusOK {
		t.Fatalf("create plain = %d %s", rec.Code, rec.Body.String())
	}
	bad := putWithHeaders(t, s, "PUT", "/plain/a.txt", "x", map[string]string{"x-amz-object-lock-legal-hold": "ON"})
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "InvalidRequest") {
		t.Fatalf("lock header on plain bucket = %d %s", bad.Code, bad.Body.String())
	}
}

func TestFolderBucketVersioningUnsupported(t *testing.T) {
	s, _ := folderServer(t)
	enabled := `<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Status>Enabled</Status></VersioningConfiguration>`
	if rec := doRequest(t, s, "PUT", "/photos?versioning=", enabled); rec.Code != http.StatusNotImplemented {
		t.Fatalf("folder versioning = %d %s", rec.Code, rec.Body.String())
	}
}
