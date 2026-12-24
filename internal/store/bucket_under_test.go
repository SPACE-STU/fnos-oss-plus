package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCreateBucketUnderCreatesChildDirectory(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "oss-storage")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SetAllowedRoots([]string{parent})

	b1, err := st.CreateBucketUnder("photos", parent)
	if err != nil {
		t.Fatalf("create under parent: %v", err)
	}
	want1 := filepath.Join(parent, "photos")
	if b1.RootPath != want1 {
		t.Fatalf("root = %q, want %q", b1.RootPath, want1)
	}
	if fi, err := os.Stat(want1); err != nil || !fi.IsDir() {
		t.Fatalf("child dir missing: %v", err)
	}
	// The same parent can be picked again for another bucket.
	b2, err := st.CreateBucketUnder("videos", parent)
	if err != nil {
		t.Fatalf("second bucket under same parent: %v", err)
	}
	if b2.RootPath != filepath.Join(parent, "videos") {
		t.Fatalf("second root = %q", b2.RootPath)
	}
	// Existing unbound child directory is reused.
	if err := os.Mkdir(filepath.Join(parent, "reuse"), 0o755); err != nil {
		t.Fatal(err)
	}
	if b, err := st.CreateBucketUnder("reuse", parent); err != nil || b.RootPath != filepath.Join(parent, "reuse") {
		t.Fatalf("reuse child: %v %q", err, b.RootPath)
	}
	// A regular file with the bucket name is rejected.
	if err := os.WriteFile(filepath.Join(parent, "afile"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateBucketUnder("afile", parent); !errors.Is(err, ErrInvalidRootPath) {
		t.Fatalf("file conflict err = %v, want ErrInvalidRootPath", err)
	}
	// Parent outside authorized roots is rejected.
	outside := filepath.Join(dir, "outside")
	_ = os.Mkdir(outside, 0o755)
	if _, err := st.CreateBucketUnder("bad", outside); !errors.Is(err, ErrRootPathUnauthorized) {
		t.Fatalf("unauthorized parent err = %v", err)
	}
}
