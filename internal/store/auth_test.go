package store

import (
	"errors"
	"os"
	"testing"
	"time"
)

func writeTempFile(t *testing.T, content string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "src-*")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return f.Name()
}

func TestBucketQuotaIsEnforced(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("qtest"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketQuota("qtest", 10); err != nil {
		t.Fatal(err)
	}
	meta := Object{Key: "a.txt", Size: 6, ETag: "e1", ModTime: time.Now(), ContentType: "text/plain"}
	if err := s.SaveObjectFile("qtest", meta, writeTempFile(t, "123456")); err != nil {
		t.Fatalf("first save should fit quota: %v", err)
	}
	meta2 := Object{Key: "b.txt", Size: 6, ETag: "e2", ModTime: time.Now(), ContentType: "text/plain"}
	if err := s.SaveObjectFile("qtest", meta2, writeTempFile(t, "123456")); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded, got %v", err)
	}
	// Same-key overwrite of equal size must stay allowed.
	if err := s.SaveObjectFile("qtest", meta, writeTempFile(t, "654321")); err != nil {
		t.Fatalf("overwrite same size should be allowed: %v", err)
	}
}

func TestSweepLifecycleDeletesExpired(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("ltest"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketLifecycle("ltest", 7); err != nil {
		t.Fatal(err)
	}
	// SaveObjectFile stamps ModTime server-side, so sweep relative to a future
	// "now" to exercise the age comparison deterministically.
	if err := s.SaveObjectFile("ltest", Object{Key: "a.txt", Size: 3, ETag: "e1", ModTime: time.Now()}, writeTempFile(t, "abc")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveObjectFile("ltest", Object{Key: "b.txt", Size: 3, ETag: "e2", ModTime: time.Now()}, writeTempFile(t, "def")); err != nil {
		t.Fatal(err)
	}
	n, err := s.SweepLifecycle(time.Now().Add(8 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("swept = %d, want 2", n)
	}
	objs, err := s.ListObjects("ltest", "", "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs.Objects) != 0 {
		t.Fatalf("expected all objects expired, got %d", len(objs.Objects))
	}
}
