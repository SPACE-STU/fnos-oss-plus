package store

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestRemoteReplicationPushAndDelete(t *testing.T) {
	var mu sync.Mutex
	var got []string
	var authSeen bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.Path+" "+string(body))
		if strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=remoteak/") {
			authSeen = true
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.CreateBucket("src"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetBucketReplication("src", &ReplicationConfig{
		Enabled: true, TargetBucket: "dst", Prefix: "docs/",
		Endpoint: srv.URL, Region: "us-east-1", AccessKey: "remoteak", SecretKey: "remotesk",
	}); err != nil {
		t.Fatalf("set replication: %v", err)
	}
	tmp, err := st.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	tmp.WriteString("remote hello")
	tmp.Close()
	defer osRemove(tmp.Name())
	if err := st.SaveObjectFile("src", Object{Key: "docs/a.txt", Size: 12, ContentType: "text/plain"}, tmp.Name()); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplicateObject("src", "docs/a.txt"); err != nil {
		t.Fatalf("replicate object: %v", err)
	}
	if err := st.ReplicateObject("src", "other/b.txt"); err != nil {
		t.Fatalf("prefix skip: %v", err)
	}
	// Disable prefix skip for delete by using config with empty prefix? Delete only triggers when dmr true.
	b, _ := st.GetBucket("src")
	cfg := *b.Replication
	cfg.DeleteMarkerReplication = true
	cfg.Prefix = ""
	if _, err := st.SetBucketReplication("src", &cfg); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplicateDelete("src", "docs/a.txt"); err != nil {
		t.Fatalf("replicate delete: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || !strings.HasPrefix(got[0], "PUT /dst/docs/a.txt remote hello") || got[1] != "DELETE /dst/docs/a.txt " {
		t.Fatalf("unexpected remote calls: %#v", got)
	}
	if !authSeen {
		t.Fatalf("missing SigV4 authorization header")
	}
}

func osRemove(p string) { _ = os.Remove(p) }
