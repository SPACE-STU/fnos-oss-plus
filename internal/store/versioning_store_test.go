package store

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestVersioningOverwriteDeleteMarkerAndRestore(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("vtest"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketVersioning("vtest", "Enabled"); err != nil {
		t.Fatal(err)
	}
	save := func(content string) Object {
		t.Helper()
		meta := Object{Key: "k.txt", Size: int64(len(content)), ETag: "e-" + content, ContentType: "text/plain"}
		if err := s.SaveObjectFile("vtest", meta, writeTempFile(t, content)); err != nil {
			t.Fatalf("save %q: %v", content, err)
		}
		o, err := s.GetObject("vtest", "k.txt")
		if err != nil {
			t.Fatalf("get after save: %v", err)
		}
		return o
	}
	v1 := save("one")
	v2 := save("two")
	if v1.VersionID == "" || v2.VersionID == "" || v1.VersionID == v2.VersionID {
		t.Fatalf("versions should be distinct and non-empty: %q %q", v1.VersionID, v2.VersionID)
	}
	res, err := s.ListObjectVersions("vtest", "", "", "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Versions) != 2 {
		t.Fatalf("versions = %d, want 2", len(res.Versions))
	}
	if res.Versions[0].VersionID != v2.VersionID {
		t.Fatalf("newest version first, got %q", res.Versions[0].VersionID)
	}
	if !s.IsLatestVersion("vtest", "k.txt", v2.VersionID) || s.IsLatestVersion("vtest", "k.txt", v1.VersionID) {
		t.Fatal("IsLatestVersion wrong")
	}
	lst, err := s.ListObjects("vtest", "", "", "", 100)
	if err != nil || len(lst.Objects) != 1 || lst.Objects[0].VersionID != v2.VersionID {
		t.Fatalf("list objects = %+v, err %v", lst, err)
	}
	// Delete without version creates a delete marker.
	dm, err := s.DeleteObjectForS3("vtest", "k.txt", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !dm.DeleteMarker || dm.DeleteMarkerVersionID == "" {
		t.Fatalf("expected delete marker result, got %+v", dm)
	}
	if _, err := s.GetObject("vtest", "k.txt"); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("head after delete marker = %v, want ErrObjectNotFound", err)
	}
	if lst, _ := s.ListObjects("vtest", "", "", "", 100); len(lst.Objects) != 0 {
		t.Fatalf("delete marker should hide objects, got %d", len(lst.Objects))
	}
	// GET with explicit versionId still resolves old data.
	f, o, err := s.OpenObjectVersion("vtest", "k.txt", v1.VersionID)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	n, _ := f.Read(buf)
	f.Close()
	if string(buf[:n]) != "one" || o.VersionID != v1.VersionID {
		t.Fatalf("old version read = %q, %+v", buf[:n], o)
	}
	// Removing the delete marker restores the latest version.
	if _, err := s.DeleteVersion("vtest", "k.txt", dm.DeleteMarkerVersionID, false); err != nil {
		t.Fatal(err)
	}
	if cur, err := s.GetObject("vtest", "k.txt"); err != nil || cur.VersionID != v2.VersionID {
		t.Fatalf("after removing delete marker: %+v, %v", cur, err)
	}
	// Permanently removing the current version falls back to v1.
	if _, err := s.DeleteVersion("vtest", "k.txt", v2.VersionID, false); err != nil {
		t.Fatal(err)
	}
	if cur, err := s.GetObject("vtest", "k.txt"); err != nil || cur.VersionID != v1.VersionID {
		t.Fatalf("after removing latest: %+v, %v", cur, err)
	}
	if _, err := s.DeleteVersion("vtest", "k.txt", "does-not-exist", false); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("missing version delete = %v", err)
	}
}

func TestObjectLockRetentionAndLegalHold(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("locktest"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketObjectLock("locktest", true, "COMPLIANCE", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketObjectLock("locktest", false, "", 0); !errors.Is(err, ErrInvalidObjectLock) {
		t.Fatalf("disabling object lock = %v, want ErrInvalidObjectLock", err)
	}
	if err := s.SaveObjectFile("locktest", Object{Key: "doc.txt", Size: 3, ETag: "e1"}, writeTempFile(t, "abc")); err != nil {
		t.Fatal(err)
	}
	o, err := s.GetObject("locktest", "doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	if o.RetentionMode != "COMPLIANCE" || o.RetainUntil == nil || !o.RetainUntil.After(time.Now()) {
		t.Fatalf("default retention not applied: %+v", o)
	}
	if _, err := s.DeleteVersion("locktest", "doc.txt", o.VersionID, true); !errors.Is(err, ErrObjectLocked) {
		t.Fatalf("delete COMPLIANCE with bypass = %v, want ErrObjectLocked", err)
	}
	if _, err := s.DeleteObjectForS3("locktest", "doc.txt", "", false); err != nil {
		t.Fatalf("delete marker should be allowed on locked object: %v", err)
	}
	// Governance retention can be removed with bypass=true.
	if _, err := s.SetBucketObjectLock("locktest", true, "", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveObjectFile("locktest", Object{Key: "gov.txt", Size: 3, ETag: "e2"}, writeTempFile(t, "def")); err != nil {
		t.Fatal(err)
	}
	gov, err := s.GetObject("locktest", "gov.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetObjectRetention("locktest", "gov.txt", gov.VersionID, "GOVERNANCE", time.Now().Add(time.Hour), false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteVersion("locktest", "gov.txt", gov.VersionID, false); !errors.Is(err, ErrObjectLocked) {
		t.Fatalf("delete GOVERNANCE without bypass = %v, want ErrObjectLocked", err)
	}
	if _, err := s.SetObjectRetention("locktest", "gov.txt", gov.VersionID, "GOVERNANCE", time.Now().Add(-time.Minute), true); !errors.Is(err, ErrInvalidRetention) {
		t.Fatalf("past retention = %v, want ErrInvalidRetention", err)
	}
	// Legal hold blocks even governance bypass.
	if _, err := s.SetObjectLegalHold("locktest", "gov.txt", gov.VersionID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteVersion("locktest", "gov.txt", gov.VersionID, true); !errors.Is(err, ErrObjectLocked) {
		t.Fatalf("delete with legal hold = %v, want ErrObjectLocked", err)
	}
	if _, err := s.SetObjectLegalHold("locktest", "gov.txt", gov.VersionID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteVersion("locktest", "gov.txt", gov.VersionID, true); err != nil {
		t.Fatalf("delete GOVERNANCE with bypass: %v", err)
	}
}

func TestVersionQuotaCountsOldVersions(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("vqt"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketVersioning("vqt", "Enabled"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketQuota("vqt", 12); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.SaveObjectFile("vqt", Object{Key: "a.txt", Size: 6, ETag: "e"}, writeTempFile(t, "123456")); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	if err := s.SaveObjectFile("vqt", Object{Key: "a.txt", Size: 6, ETag: "e"}, writeTempFile(t, "654321")); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("third version = %v, want ErrQuotaExceeded", err)
	}
}

func TestFolderBucketRejectsVersioningAndLock(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root := t.TempDir()
	if err := os.WriteFile(root+"/keep.txt", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.SetAllowedRoots([]string{root})
	if _, err := s.CreateBucketAt("folderb", root); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketVersioning("folderb", "Enabled"); !errors.Is(err, ErrVersioningUnsupported) {
		t.Fatalf("folder versioning = %v, want ErrVersioningUnsupported", err)
	}
	if _, err := s.SetBucketObjectLock("folderb", true, "", 0); !errors.Is(err, ErrVersioningUnsupported) {
		t.Fatalf("folder object lock = %v, want ErrVersioningUnsupported", err)
	}
}

func TestLifecycleSweepsOldVersions(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.CreateBucket("vlife"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketVersioning("vlife", "Enabled"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBucketLifecycle("vlife", 7); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.SaveObjectFile("vlife", Object{Key: "a.txt", Size: 1, ETag: "e"}, writeTempFile(t, "x")); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.SweepLifecycle(time.Now().Add(8 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("swept = %d, want 2", n)
	}
	res, err := s.ListObjectVersions("vlife", "", "", "", "", 100)
	if err != nil || len(res.Versions) != 0 {
		t.Fatalf("versions after sweep = %d, err %v", len(res.Versions), err)
	}
}
