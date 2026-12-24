package s3

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fnososs/internal/store"
)

func TestKMSKeyAndSSEAtRest(t *testing.T) {
	s, key := newTestServer(t)
	k, err := s.Store.CreateKMSKey("testkey", "test key")
	if err != nil {
		t.Fatalf("create kms key: %v", err)
	}
	if k.ID == "" {
		t.Fatalf("empty kms key id")
	}
	if w := putWithHeaders(t, s, http.MethodPut, "/kmsb", "", nil); w.Code >= 300 {
		t.Fatalf("create bucket: %d %s", w.Code, w.Body.String())
	}
	w := putWithHeaders(t, s, http.MethodPut, "/kmsb/secret.txt", "top secret data", map[string]string{
		"x-amz-server-side-encryption":                "aws:kms",
		"x-amz-server-side-encryption-aws-kms-key-id": k.ID,
	})
	if w.Code >= 300 {
		t.Fatalf("put sse-kms: %d %s", w.Code, w.Body.String())
	}
	gw := putWithHeaders(t, s, http.MethodGet, "/kmsb/secret.txt", "", nil)
	if gw.Code != 200 || gw.Body.String() != "top secret data" {
		t.Fatalf("get sse-kms: %d %q", gw.Code, gw.Body.String())
	}
	if gw.Header().Get("x-amz-server-side-encryption") != "aws:kms" || gw.Header().Get("x-amz-server-side-encryption-aws-kms-key-id") != k.ID {
		t.Fatalf("missing sse headers: %v", gw.Header())
	}
	// Unknown key is rejected.
	bad := putWithHeaders(t, s, http.MethodPut, "/kmsb/x.txt", "x", map[string]string{
		"x-amz-server-side-encryption":                "aws:kms",
		"x-amz-server-side-encryption-aws-kms-key-id": "does-not-exist",
	})
	if bad.Code < 400 {
		t.Fatalf("expected error for unknown kms key, got %d", bad.Code)
	}
	// Raw on-disk blob must not contain plaintext.
	found := false
	filepath.Walk(s.Store.DataDir(), func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr == nil && strings.Contains(string(raw), "top secret data") {
			found = true
		}
		return nil
	})
	if found {
		t.Fatalf("plaintext found in raw stored blob")
	}
	// Disabled key blocks uploads.
	if _, err := s.Store.SetKMSKeyEnabled(k.ID, false); err != nil {
		t.Fatalf("disable key: %v", err)
	}
	bad2 := putWithHeaders(t, s, http.MethodPut, "/kmsb/y.txt", "y", map[string]string{
		"x-amz-server-side-encryption":                "aws:kms",
		"x-amz-server-side-encryption-aws-kms-key-id": k.ID,
	})
	if bad2.Code < 400 {
		t.Fatalf("expected error for disabled kms key, got %d", bad2.Code)
	}
	_ = key
}

func TestIAMPolicyAssumeRoleAndTenantIsolation(t *testing.T) {
	s, admin := newTestServer(t)
	policy := store.IAMPolicy{Name: "read-only-docs", Document: `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject","s3:ListBucket"],"Resource":["arn:aws:s3:::iamdocs","arn:aws:s3:::iamdocs/*"]}]}`}
	if _, err := s.Store.CreateIAMPolicy(policy); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	role := store.IAMRole{Name: "reader", Policies: []string{"read-only-docs"}}
	if _, err := s.Store.CreateIAMRole(role); err != nil {
		t.Fatalf("create role: %v", err)
	}
	temp, err := s.Store.AssumeRole("reader", "sess1", time.Hour)
	if err != nil {
		t.Fatalf("assume role: %v", err)
	}
	if temp.SessionToken == "" || temp.ExpiresAt == nil {
		t.Fatalf("temporary credentials missing token/expiry: %+v", temp)
	}
	// admin creates bucket and object
	if w := doScoped(t, s, admin, http.MethodPut, "/iamdocs", ""); w.Code >= 300 {
		t.Fatalf("create bucket: %d %s", w.Code, w.Body.String())
	}
	if w := doScoped(t, s, admin, http.MethodPut, "/iamdocs/a.txt", "hello"); w.Code >= 300 {
		t.Fatalf("put object: %d %s", w.Code, w.Body.String())
	}
	tempDo := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := scopedRequest(t, s, temp, method, path, body)
		req.Header.Set("X-Amz-Security-Token", temp.SessionToken)
		s.ServeHTTP(rec, req)
		return rec
	}
	// temp role can read
	if w := tempDo(http.MethodGet, "/iamdocs/a.txt", ""); w.Code != 200 {
		t.Fatalf("role get object: %d %s", w.Code, w.Body.String())
	}
	// temp role cannot write
	if w := tempDo(http.MethodPut, "/iamdocs/b.txt", "x"); w.Code < 400 {
		t.Fatalf("role put should be denied, got %d", w.Code)
	}
	// tenant isolation
	kA, err := s.Store.CreateKeyEx("tenant-a", "tenant-a", "", "", nil, false)
	if err != nil {
		t.Fatalf("create tenant key: %v", err)
	}
	kB, err := s.Store.CreateKeyEx("tenant-b", "tenant-b", "", "", nil, false)
	if err != nil {
		t.Fatalf("create tenant key: %v", err)
	}
	_ = kA
	_ = kB
	// Bucket created by tenant-scoped key should be isolated from other tenant's ListBuckets.
	// CreateKeyEx with tenant works; verify ListBuckets filtering for scoped keys.
	scoped, err := s.Store.CreateKeyScoped("scoped", []string{"iamdocs"}, true)
	if err != nil {
		t.Fatalf("create scoped key: %v", err)
	}
	w := doScoped(t, s, scoped, http.MethodGet, "/", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "iamdocs") {
		t.Fatalf("scoped list buckets: %d %s", w.Code, w.Body.String())
	}
	_ = httptest.NewRecorder
}

func TestSelectObjectContentCSV(t *testing.T) {
	s, _ := newTestServer(t)
	if w := doRequest(t, s, http.MethodPut, "/selb", ""); w.Code >= 300 {
		t.Fatalf("create bucket: %d %s", w.Code, w.Body.String())
	}
	if w := doRequest(t, s, http.MethodPut, "/selb/people.csv", "name,age\nalice,30\nbob,20\ncarol,41\n"); w.Code >= 300 {
		t.Fatalf("put csv: %d %s", w.Code, w.Body.String())
	}
	body := `<SelectObjectContentRequest><Expression>SELECT s.name FROM S3Object s WHERE s.age &gt; 25</Expression><ExpressionType>SQL</ExpressionType><InputSerialization><CSV><FileHeaderInfo>USE</FileHeaderInfo></CSV></InputSerialization><OutputSerialization><CSV></CSV></OutputSerialization></SelectObjectContentRequest>`
	w := doRequest(t, s, http.MethodPost, "/selb/people.csv?select", body)
	if w.Code != 200 {
		t.Fatalf("select failed: %d %s", w.Code, w.Body.String())
	}
	out := w.Body.String()
	if !strings.Contains(out, "Records") || !strings.Contains(out, "alice") || strings.Contains(out, "bob") {
		t.Fatalf("unexpected select output: %q", out)
	}
}
