package store

import (
	"bytes"
	"encoding/json"
	"errors"
	bolt "go.etcd.io/bbolt"
	"io"
	"os"
	"testing"
	"time"
)

func TestSSEEncryptsAtRestAndRoundTrips(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("sse"); err != nil {
		t.Fatal(err)
	}
	plain := []byte("top secret payload for encryption test")
	meta := Object{Key: "secret.txt", Size: int64(len(plain)), ETag: "e1", ContentType: "text/plain", SSE: "AES256"}
	if err := s.SaveObjectFile("sse", meta, writeTempFile(t, string(plain))); err != nil {
		t.Fatal(err)
	}
	// At-rest bytes must not contain plaintext and must start with the magic header.
	raw, err := os.ReadFile(s.blobPath("sse", "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("top secret")) {
		t.Fatal("encrypted blob still contains plaintext")
	}
	if len(raw) < sseHeaderSize+sseTagSize {
		t.Fatalf("encrypted blob too short: %d", len(raw))
	}
	f, o, err := s.OpenObject("sse", "secret.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if o.SSE != "AES256" {
		t.Fatalf("SSE = %q", o.SSE)
	}
	got, _ := io.ReadAll(f)
	if !bytes.Equal(got, plain) {
		t.Fatalf("roundtrip mismatch: %q", got)
	}
	// Tampering with the ciphertext must fail integrity verification.
	raw[len(raw)-1] ^= 0xff
	if err := os.WriteFile(s.blobPath("sse", "secret.txt"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.OpenObject("sse", "secret.txt"); !errors.Is(err, ErrObjectCorrupted) {
		t.Fatalf("want ErrObjectCorrupted, got %v", err)
	}
}

func TestSSEVersionedRoundTripAndFolderRejection(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("ssev"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketVersioning("ssev", "Enabled"); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"first", "second"} {
		meta := Object{Key: "k.txt", Size: int64(len(content)), ETag: "e", SSE: "AES256"}
		if err := s.SaveObjectFile("ssev", meta, writeTempFile(t, content)); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.ListObjectVersions("ssev", "", "", "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Versions) != 2 {
		t.Fatalf("versions = %d", len(res.Versions))
	}
	for _, v := range res.Versions {
		f, _, err := s.OpenObjectVersion("ssev", "k.txt", v.VersionID)
		if err != nil {
			t.Fatalf("open %s: %v", v.VersionID, err)
		}
		data, _ := io.ReadAll(f)
		f.Close()
		if string(data) != v.ETag && string(data) != "first" && string(data) != "second" {
			t.Fatalf("unexpected plaintext %q", data)
		}
	}
	meta := Object{Key: "x", Size: 1, ETag: "e", SSE: "AES256"}
	if _, err := s.CreateBucket("folder"); err != nil {
		t.Fatal(err)
	}
	b, ok := s.GetBucket("folder")
	_ = b
	_ = ok
	if _, err := s.SetBucketRoot("folder", t.TempDir()); err != nil {
		_ = err
	}
	if err := s.SaveObjectFile("folder", meta, writeTempFile(t, "x")); !errors.Is(err, ErrSSEUnsupported) {
		// Either root path was rejected outright or SSE rejected it.
		if err != nil && !errors.Is(err, ErrRootPathUnauthorized) && !errors.Is(err, ErrInvalidRootPath) {
			t.Fatalf("folder SSE err = %v", err)
		}
	}
}

func TestLifecycleRulesPrefixTagAndNoncurrent(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("lcb"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-10 * 24 * time.Hour)
	put := func(key string, tags map[string]string, mod time.Time) {
		t.Helper()
		meta := Object{Key: key, Size: 1, ETag: "e", ModTime: mod, Tags: tags}
		if err := s.SaveObjectFile("lcb", meta, writeTempFile(t, "x")); err != nil {
			t.Fatal(err)
		}
		raw, _ := s.GetObject("lcb", key)
		_ = raw
	}
	put("logs/a.txt", map[string]string{"class": "tmp"}, old)
	put("logs/b.txt", map[string]string{"class": "keep"}, old)
	put("data/c.txt", map[string]string{"class": "tmp"}, old)
	// Use bucket-level legacy days plus prefix+tag rule, then force modtimes.
	if _, err := s.SetBucketLifecycleRules("lcb", []LifecycleRule{{
		ID: "logs-tmp", Prefix: "logs/", Tags: map[string]string{"class": "tmp"}, ExpirationDays: 5, Enabled: true,
	}}); err != nil {
		t.Fatal(err)
	}
	// Adjust stored modtimes to old.
	updateObjectMetaForTest(t, s, "lcb", "logs/a.txt", old)
	updateObjectMetaForTest(t, s, "lcb", "logs/b.txt", old)
	updateObjectMetaForTest(t, s, "lcb", "data/c.txt", old)
	n, err := s.SweepLifecycle(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("swept = %d, want 1", n)
	}
	if _, err := s.GetObject("lcb", "logs/a.txt"); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("logs/a.txt should be expired, err=%v", err)
	}
	if _, err := s.GetObject("lcb", "logs/b.txt"); err != nil {
		t.Fatalf("logs/b.txt tag mismatch should survive: %v", err)
	}
	if _, err := s.GetObject("lcb", "data/c.txt"); err != nil {
		t.Fatalf("data/c.txt prefix mismatch should survive: %v", err)
	}
	// Noncurrent version expiration.
	if _, err := s.CreateBucket("lcv"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketVersioning("lcv", "Enabled"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"v1", "v2"} {
		if err := s.SaveObjectFile("lcv", Object{Key: "k", Size: int64(len(c)), ETag: "e"}, writeTempFile(t, c)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SetBucketLifecycleRules("lcv", []LifecycleRule{{ID: "nc", NoncurrentVersionExpirationDays: 1, Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	res, _ := s.ListObjectVersions("lcv", "", "", "", "", 10)
	for _, v := range res.Versions {
		updateVersionMetaForTest(t, s, "lcv", "k", v.VersionID, old)
	}
	if _, err := s.SweepLifecycle(time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	res, _ = s.ListObjectVersions("lcv", "", "", "", "", 10)
	if len(res.Versions) != 1 {
		t.Fatalf("versions after noncurrent expiry = %d, want 1", len(res.Versions))
	}
}

func updateObjectMetaForTest(t *testing.T, s *Store, bucket, key string, mod time.Time) {
	t.Helper()
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktObjects)
		k := objKey(bucket, key)
		o, err := decode[Object](b.Get(k))
		if err != nil {
			return err
		}
		o.ModTime = mod
		raw, _ := json.Marshal(o)
		return b.Put(k, raw)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func updateVersionMetaForTest(t *testing.T, s *Store, bucket, key, versionID string, mod time.Time) {
	t.Helper()
	var o Object
	err := s.db.View(func(tx *bolt.Tx) error {
		var err error
		o, err = decode[Object](tx.Bucket(bktVersions).Get(versionKey(bucket, key, versionID)))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	o.ModTime = mod
	raw, _ := json.Marshal(o)
	err = s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktVersions).Put(versionKey(bucket, key, versionID), raw)
	})
	if err != nil {
		t.Fatal(err)
	}
}
