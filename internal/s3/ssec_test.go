package s3

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func ssecHeaders(key []byte) map[string]string {
	sum := md5.Sum(key)
	return map[string]string{
		"x-amz-server-side-encryption-customer-algorithm": "AES256",
		"x-amz-server-side-encryption-customer-key":       base64.StdEncoding.EncodeToString(key),
		"x-amz-server-side-encryption-customer-key-MD5":   base64.StdEncoding.EncodeToString(sum[:]),
	}
}

func TestSSECCustomerKeyPutGetCopy(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := doRequest(t, s, "PUT", "/secc", ""); rec.Code != http.StatusOK {
		t.Fatalf("create bucket = %d %s", rec.Code, rec.Body.String())
	}
	key := bytes.Repeat([]byte{7}, 32)
	payload := "secret payload 123 in ssec object"
	rec := putWithHeaders(t, s, "PUT", "/secc/a.txt", payload, ssecHeaders(key))
	if rec.Code != http.StatusOK {
		t.Fatalf("put ssec = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("x-amz-server-side-encryption-customer-algorithm") != "AES256" {
		t.Fatalf("missing customer algorithm header: %v", rec.Header())
	}
	// The plaintext must not be present on disk.
	_ = filepath.Walk(s.Store.DataDir(), func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr == nil && strings.Contains(string(b), "secret payload 123") && strings.Contains(p, "objects") {
			t.Fatalf("plaintext found in blob %s", p)
		}
		return nil
	})
	// GET without headers is rejected.
	if rec := doRequest(t, s, "GET", "/secc/a.txt", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("get without key = %d %s", rec.Code, rec.Body.String())
	}
	// Wrong key is denied.
	wrong := bytes.Repeat([]byte{9}, 32)
	if wrec := putWithHeaders(t, s, "GET", "/secc/a.txt", "", ssecHeaders(wrong)); wrec.Code != http.StatusForbidden {
		t.Fatalf("get wrong key = %d %s", wrec.Code, wrec.Body.String())
	}
	// Correct key round-trips.
	okrec := putWithHeaders(t, s, "GET", "/secc/a.txt", "", ssecHeaders(key))
	if okrec.Code != http.StatusOK || okrec.Body.String() != payload {
		t.Fatalf("get ssec = %d %q", okrec.Code, okrec.Body.String())
	}
	if okrec.Header().Get("x-amz-server-side-encryption-customer-key-MD5") == "" {
		t.Fatalf("missing key md5 response header")
	}
	// Copy of an SSE-C object needs a source key and destination key.
	cp := putWithHeaders(t, s, "PUT", "/secc/b.txt", "", map[string]string{
		"x-amz-copy-source": "/secc/a.txt",
	})
	if cp.Code != http.StatusBadRequest {
		t.Fatalf("copy without keys = %d %s", cp.Code, cp.Body.String())
	}
	ch := ssecHeaders(key)
	ch["x-amz-copy-source"] = "/secc/a.txt"
	ch["x-amz-copy-source-server-side-encryption-customer-algorithm"] = "AES256"
	ch["x-amz-copy-source-server-side-encryption-customer-key"] = base64.StdEncoding.EncodeToString(key)
	sum := md5.Sum(key)
	ch["x-amz-copy-source-server-side-encryption-customer-key-MD5"] = base64.StdEncoding.EncodeToString(sum[:])
	if cp := putWithHeaders(t, s, "PUT", "/secc/b.txt", "", ch); cp.Code != http.StatusOK {
		t.Fatalf("copy with keys = %d %s", cp.Code, cp.Body.String())
	}
	// Combining SSE-C and SSE-S3 headers is rejected.
	both := ssecHeaders(key)
	both["x-amz-server-side-encryption"] = "AES256"
	if rec := putWithHeaders(t, s, "PUT", "/secc/c.txt", "x", both); rec.Code != http.StatusBadRequest {
		t.Fatalf("combined SSE headers = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSSECMultipartUpload(t *testing.T) {
	s, _ := newTestServer(t)
	if rec := doRequest(t, s, "PUT", "/ssecm", ""); rec.Code != http.StatusOK {
		t.Fatalf("create bucket = %d %s", rec.Code, rec.Body.String())
	}
	key := bytes.Repeat([]byte{3}, 32)
	hdr := ssecHeaders(key)
	init := putWithHeaders(t, s, "POST", "/ssecm/big.bin?uploads=", "", hdr)
	if init.Code != http.StatusOK {
		t.Fatalf("init = %d %s", init.Code, init.Body.String())
	}
	m := regexp.MustCompile(`<UploadId>([^<]+)</UploadId>`).FindStringSubmatch(init.Body.String())
	if m == nil {
		t.Fatalf("no upload id in %s", init.Body.String())
	}
	uid := m[1]
	payload := strings.Repeat("multipart-ssec-data-", 1000)
	parts := []string{payload[:len(payload)/2], payload[len(payload)/2:]}
	etags := make([]string, 0, 2)
	for i, part := range parts {
		rec := putWithHeaders(t, s, "PUT", fmt.Sprintf("/ssecm/big.bin?partNumber=%d&uploadId=%s", i+1, uid), part, ssecHeaders(key))
		if rec.Code != http.StatusOK {
			t.Fatalf("part %d = %d %s", i+1, rec.Code, rec.Body.String())
		}
		etags = append(etags, rec.Header().Get("ETag"))
	}
	// A part uploaded without the customer key must be rejected.
	if rec := putWithHeaders(t, s, "PUT", fmt.Sprintf("/ssecm/big.bin?partNumber=2&uploadId=%s", uid), parts[1], nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("part without key = %d %s", rec.Code, rec.Body.String())
	}
	var xmlBody strings.Builder
	xmlBody.WriteString("<CompleteMultipartUpload>")
	for i := range parts {
		fmt.Fprintf(&xmlBody, "<Part><PartNumber>%d</PartNumber><ETag>%s</ETag></Part>", i+1, etags[i])
	}
	xmlBody.WriteString("</CompleteMultipartUpload>")
	compW := putWithHeaders(t, s, "POST", fmt.Sprintf("/ssecm/big.bin?uploadId=%s", uid), xmlBody.String(), ssecHeaders(key))
	if compW.Code != http.StatusOK {
		t.Fatalf("complete = %d %s", compW.Code, compW.Body.String())
	}
	got := putWithHeaders(t, s, "GET", "/ssecm/big.bin", "", ssecHeaders(key))
	if got.Code != http.StatusOK || got.Body.String() != payload {
		t.Fatalf("get = %d len=%d want=%d", got.Code, got.Body.Len(), len(payload))
	}
	if rec := doRequest(t, s, "GET", "/ssecm/big.bin", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("get without key = %d %s", rec.Code, rec.Body.String())
	}
	_ = etags
}
