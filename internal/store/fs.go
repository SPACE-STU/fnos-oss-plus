package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

var (
	// ErrInvalidDirName rejects folder names that cannot be a single path element.
	ErrInvalidDirName = errors.New("invalid directory name")
	// ErrDirExists reports that a folder with the requested name is already present.
	ErrDirExists = errors.New("directory already exists")
)

// DirEntry describes one child directory shown by the folder browser.
type DirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// ListAuthorizedDirs lists child directories of an authorised folder. Only
// real directories are returned; symlinks are skipped so a listing cannot be
// used to discover paths outside the authorised roots.
func (s *Store) ListAuthorizedDirs(dir string) (string, []DirEntry, error) {
	real, err := s.authorizedRoot(dir)
	if err != nil {
		return "", nil, err
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		return "", nil, err
	}
	out := make([]DirEntry, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := e.Name()
		out = append(out, DirEntry{Name: name, Path: filepath.Join(real, name)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return real, out, nil
}

// CreateAuthorizedDir creates a single child folder below an authorised parent.
// The new folder can then be selected as a bucket directory.
func (s *Store) CreateAuthorizedDir(parent, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || len(name) > 255 {
		return "", ErrInvalidDirName
	}
	realParent, err := s.authorizedRoot(parent)
	if err != nil {
		return "", err
	}
	target := filepath.Join(realParent, name)
	if !withinRoot(target, realParent) {
		return "", ErrInvalidDirName
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		if os.IsExist(err) {
			return "", ErrDirExists
		}
		return "", fmt.Errorf("%w: 无法创建文件夹 %s（%v）", ErrInvalidRootPath, target, err)
	}
	return target, nil
}

// ParentWithinRoots returns the parent directory when it stays inside one of
// the authorised roots, otherwise an empty string (the folder is a root top).
func ParentWithinRoots(dir string, roots []string) string {
	if dir == "" {
		return ""
	}
	parent := filepath.Dir(dir)
	if parent == dir {
		return ""
	}
	for _, root := range roots {
		if withinRoot(parent, root) {
			return parent
		}
	}
	return ""
}
