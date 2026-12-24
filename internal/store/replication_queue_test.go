package store

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestReplicationQueueRetriesUntilSuccess(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if n < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("qsrc"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketReplication("qsrc", &ReplicationConfig{Enabled: true, TargetBucket: "qdst", Endpoint: srv.URL, AccessKey: "ak", SecretKey: "sk", Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	tmp, err := s.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	tmp.Write([]byte("hello"))
	tmp.Close()
	if err := s.SaveObjectFile("qsrc", Object{Key: "a.txt", Size: 5, ETag: "x", ModTime: time.Now().UTC(), ContentType: "text/plain"}, tmp.Name()); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplicateObject("qsrc", "a.txt"); err == nil {
		t.Fatal("expected initial failure")
	}
	jobs, err := s.ListReplicationJobs()
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs=%v err=%v", jobs, err)
	}
	if jobs[0].Attempts != 1 || jobs[0].Method != http.MethodPut {
		t.Fatalf("unexpected job: %+v", jobs[0])
	}
	raw, _ := json.Marshal(jobs[0])
	t.Logf("job=%s", raw)
	now := time.Now().Add(10 * time.Minute)
	ok, failed, err := s.ProcessReplicationQueue(now, 10)
	if err != nil || ok != 0 || failed != 1 {
		t.Fatalf("second attempt ok=%d failed=%d err=%v", ok, failed, err)
	}
	ok, failed, err = s.ProcessReplicationQueue(now.Add(10*time.Minute), 10)
	if err != nil || ok != 1 || failed != 0 {
		t.Fatalf("final attempt ok=%d failed=%d err=%v", ok, failed, err)
	}
	jobs, _ = s.ListReplicationJobs()
	if len(jobs) != 0 {
		t.Fatalf("expected empty queue, got %v", jobs)
	}
}
