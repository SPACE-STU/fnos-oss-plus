package s3

import (
	"net/http"
	"strings"
	"testing"
)

func TestBucketReplicationS3(t *testing.T) {
	s, _ := newTestServer(t)
	for _, b := range []string{"src", "dst"} {
		if rec := doRequest(t, s, "PUT", "/"+b, ""); rec.Code != http.StatusOK {
			t.Fatalf("create bucket %s = %d %s", b, rec.Code, rec.Body.String())
		}
	}
	cfgXML := `<ReplicationConfiguration><Role>arn:aws:iam::fnos-oss:role/replication</Role><Rule><ID>r1</ID><Priority>1</Priority><Status>Enabled</Status><Filter><Prefix>docs/</Prefix></Filter><Destination><Bucket>arn:aws:s3:::dst</Bucket></Destination><DeleteMarkerReplication><Status>Enabled</Status></DeleteMarkerReplication></Rule></ReplicationConfiguration>`
	if rec := doRequest(t, s, "PUT", "/src?replication=", cfgXML); rec.Code != http.StatusOK {
		t.Fatalf("put replication = %d %s", rec.Code, rec.Body.String())
	}
	rec := doRequest(t, s, "GET", "/src?replication=", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dst") {
		t.Fatalf("get replication = %d %s", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, s, "PUT", "/src/docs/a.txt", "hello-rep"); rec.Code != http.StatusOK {
		t.Fatalf("put = %d %s", rec.Code, rec.Body.String())
	}
	got, err := s.Store.GetObject("dst", "docs/a.txt")
	if err != nil || got.Size != 9 {
		t.Fatalf("replicated object = %+v err=%v", got, err)
	}
	if rec := doRequest(t, s, "GET", "/dst/docs/a.txt", ""); rec.Code != http.StatusOK || rec.Body.String() != "hello-rep" {
		t.Fatalf("get replicated = %d %q", rec.Code, rec.Body.String())
	}
	// Key outside prefix is not replicated.
	if rec := doRequest(t, s, "PUT", "/src/other.txt", "x"); rec.Code != http.StatusOK {
		t.Fatalf("put other = %d", rec.Code)
	}
	if _, err := s.Store.GetObject("dst", "other.txt"); err == nil {
		t.Fatalf("object outside prefix should not replicate")
	}
	// Delete replicates.
	if rec := doRequest(t, s, "DELETE", "/src/docs/a.txt", ""); rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
		t.Fatalf("delete = %d", rec.Code)
	}
	if _, err := s.Store.GetObject("dst", "docs/a.txt"); err == nil {
		t.Fatalf("replicated object should be deleted")
	}
	// Invalid target is rejected.
	bad := strings.Replace(cfgXML, "dst", "src", 1)
	if rec := doRequest(t, s, "PUT", "/src?replication=", bad); rec.Code != http.StatusBadRequest {
		t.Fatalf("self replication = %d %s", rec.Code, rec.Body.String())
	}
}
