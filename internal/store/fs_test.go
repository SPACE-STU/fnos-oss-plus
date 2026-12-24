package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAuthorizedDirBrowseAndCreate(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "oss-storage")
	outside := filepath.Join(dir, "outside")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlink inside the root must not be listed or traversable.
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	st, err := Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SetAllowedRoots([]string{root})

	target, err := st.CreateAuthorizedDir(root, "photos")
	if err != nil {
		t.Fatalf("create folder: %v", err)
	}
	if target != filepath.Join(root, "photos") {
		t.Fatalf("target = %q", target)
	}
	if _, err := st.CreateAuthorizedDir(root, "photos"); !errors.Is(err, ErrDirExists) {
		t.Fatalf("duplicate err = %v, want ErrDirExists", err)
	}
	for _, bad := range []string{"", ".", "..", "a/b", "..\\x"} {
		if _, err := st.CreateAuthorizedDir(root, bad); !errors.Is(err, ErrInvalidDirName) {
			t.Fatalf("name %q err = %v, want ErrInvalidDirName", bad, err)
		}
	}
	if _, err := st.CreateAuthorizedDir(outside, "bad"); !errors.Is(err, ErrRootPathUnauthorized) {
		t.Fatalf("outside err = %v, want ErrRootPathUnauthorized", err)
	}
	real, dirs, err := st.ListAuthorizedDirs(root)
	if err != nil || real != root {
		t.Fatalf("list root: real=%q err=%v", real, err)
	}
	if len(dirs) != 1 || dirs[0].Name != "photos" || dirs[0].Path != filepath.Join(root, "photos") {
		t.Fatalf("dirs = %#v (symlink must be hidden)", dirs)
	}
	if _, _, err := st.ListAuthorizedDirs(filepath.Join(root, "escape")); !errors.Is(err, ErrRootPathUnauthorized) {
		t.Fatalf("list symlink escape err = %v, want ErrRootPathUnauthorized", err)
	}
	if _, _, err := st.ListAuthorizedDirs(outside); !errors.Is(err, ErrRootPathUnauthorized) {
		t.Fatalf("list outside err = %v", err)
	}
}

func TestBucketBindsExistingAuthorizedSubfolder(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "oss-storage")
	photos := filepath.Join(root, "photos")
	if err := os.MkdirAll(photos, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SetAllowedRoots([]string{root})
	b, err := st.CreateBucketAt("photos", photos)
	if err != nil {
		t.Fatalf("bind existing folder: %v", err)
	}
	if b.RootPath != photos {
		t.Fatalf("root = %q, want %q", b.RootPath, photos)
	}
	if _, err := st.CreateBucketAt("photos2", photos); !errors.Is(err, ErrRootPathInUse) {
		t.Fatalf("reuse bound folder err = %v, want ErrRootPathInUse", err)
	}
}
