package store

import (
	"io"
	"os"
	"testing"
	"time"
)

func TestBucketReplicationMultipleTargets(t *testing.T) {
	st := newTestStore(t)
	for _, b := range []string{"src", "dst1", "dst2", "skip"} {
		if _, err := st.CreateBucket(b); err != nil {
			t.Fatal(err)
		}
	}
	targets := []ReplicationConfig{
		{Enabled: true, TargetBucket: "dst1", Prefix: "docs/"},
		{Enabled: true, TargetBucket: "dst2", DeleteMarkerReplication: true},
		{Enabled: true, TargetBucket: "skip", Prefix: "other/"},
	}
	if _, err := st.SetBucketReplicationTargets("src", targets); err != nil {
		t.Fatal(err)
	}
	payload := []byte("replicated to two targets")
	tmp, _ := st.TempFile()
	tmp.Write(payload)
	tmp.Close()
	if err := st.SaveObjectFile("src", Object{Key: "docs/a.txt", Size: int64(len(payload)), ETag: "e", ModTime: time.Now().UTC()}, tmp.Name()); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplicateObject("src", "docs/a.txt"); err != nil {
		t.Fatalf("replicate: %v", err)
	}
	for _, tb := range []string{"dst1", "dst2"} {
		f, _, err := st.OpenObject(tb, "docs/a.txt")
		if err != nil {
			t.Fatalf("target %s missing object: %v", tb, err)
		}
		got, _ := io.ReadAll(f)
		f.Close()
		if string(got) != string(payload) {
			t.Fatalf("target %s payload mismatch", tb)
		}
	}
	if _, _, err := st.OpenObject("skip", "docs/a.txt"); err == nil {
		t.Fatal("skip target unexpectedly received object")
	}
	if err := st.ReplicateDelete("src", "docs/a.txt"); err != nil {
		t.Fatalf("delete replicate: %v", err)
	}
	if _, _, err := st.OpenObject("dst2", "docs/a.txt"); err == nil {
		t.Fatal("dst2 delete not propagated")
	}
	if _, _, err := st.OpenObject("dst1", "docs/a.txt"); err != nil {
		t.Fatalf("dst1 delete should not propagate: %v", err)
	}
	b, _ := st.GetBucket("src")
	if b.Replication == nil || b.Replication.TargetBucket != "dst1" || len(b.ReplicationTargets) != 2 {
		t.Fatalf("unexpected stored targets: %+v %+v", b.Replication, b.ReplicationTargets)
	}
	// Clearing replication removes all targets.
	if _, err := st.SetBucketReplicationTargets("src", nil); err != nil {
		t.Fatal(err)
	}
	b, _ = st.GetBucket("src")
	if b.Replication != nil || len(b.ReplicationTargets) != 0 {
		t.Fatal("replication not cleared")
	}
	_ = os.ErrNotExist
}
