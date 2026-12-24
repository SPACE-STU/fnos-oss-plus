package store

import (
	"encoding/json"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (s *Store) CreateBucket(name string) (Bucket, error) {
	return s.CreateBucketAt(name, "")
}

// CreateBucketAt creates a bucket. An empty rootPath keeps the bucket inside the
// app data volume; otherwise object keys are written as real files below it.
func (s *Store) CreateBucketAt(name, rootPath string) (Bucket, error) {
	if !ValidBucketName(name) {
		return Bucket{}, ErrInvalidBucketName
	}
	root, err := normalizeRoot(rootPath)
	if err != nil {
		return Bucket{}, err
	}
	if root != "" {
		real, err := s.ensureRootUsable(name, root)
		if err != nil {
			return Bucket{}, err
		}
		root = real
	}
	b := Bucket{Name: name, Created: time.Now().UTC(), Policy: "private", RootPath: root}
	err = s.db.Update(func(tx *bolt.Tx) error {
		bk := tx.Bucket(bktBuckets)
		if bk.Get([]byte(name)) != nil {
			return fmt.Errorf("bucket exists")
		}
		raw, _ := json.Marshal(b)
		return bk.Put([]byte(name), raw)
	})
	if err != nil {
		return Bucket{}, err
	}
	if b.RootPath == "" {
		if err := os.MkdirAll(filepath.Join(s.dataDir, "objects", name), 0o755); err != nil {
			return Bucket{}, err
		}
	}
	return b, nil
}

// CreateBucketUnder treats parentPath as the parent directory chosen by the user
// and creates a child directory named after the bucket below it. The bucket is
// bound to that child directory, so the same shared parent (for example
// /vol1/photos) can be selected repeatedly for different buckets.
func (s *Store) CreateBucketUnder(name, parentPath string) (Bucket, error) {
	if !ValidBucketName(name) {
		return Bucket{}, ErrInvalidBucketName
	}
	parent, err := normalizeRoot(parentPath)
	if err != nil {
		return Bucket{}, err
	}
	if parent == "" {
		return Bucket{}, fmt.Errorf("%w: 需要选择上级目录", ErrInvalidRootPath)
	}
	realParent, err := s.authorizedRoot(parent)
	if err != nil {
		return Bucket{}, err
	}
	target := filepath.Join(realParent, name)
	created := false
	if fi, statErr := os.Lstat(target); statErr == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return Bucket{}, fmt.Errorf("%w: %s 已存在且不是普通文件夹", ErrInvalidRootPath, target)
		}
	} else if os.IsNotExist(statErr) {
		if err := os.Mkdir(target, 0o755); err != nil {
			return Bucket{}, fmt.Errorf("%w: 无法在所选目录中创建存储桶目录 %s（%v）", ErrInvalidRootPath, target, err)
		}
		created = true
	} else {
		return Bucket{}, fmt.Errorf("%w: %v", ErrInvalidRootPath, statErr)
	}
	root, err := s.ensureRootUsable(name, target)
	if err != nil {
		if created {
			_ = os.Remove(target)
		}
		return Bucket{}, err
	}
	b := Bucket{Name: name, Created: time.Now().UTC(), Policy: "private", RootPath: root}
	err = s.db.Update(func(tx *bolt.Tx) error {
		bk := tx.Bucket(bktBuckets)
		if bk.Get([]byte(name)) != nil {
			return fmt.Errorf("bucket exists")
		}
		raw, err := json.Marshal(b)
		if err != nil {
			return err
		}
		return bk.Put([]byte(name), raw)
	})
	if err != nil {
		if created {
			_ = os.Remove(target)
		}
		return Bucket{}, err
	}
	return b, nil
}

// ensureRootUsable rejects folders outside the authorisation granted by fnOS,
// folders already bound to another bucket, and verifies the app user can
// actually write there. The folder must already exist: creating it implicitly
// would let a caller pick an arbitrary system path such as /tmp.
func (s *Store) ensureRootUsable(name, root string) (string, error) {
	fi, err := os.Stat(root)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%w: 目录不存在或不是文件夹", ErrInvalidRootPath)
	}
	real, err := s.authorizedRoot(root)
	if err != nil {
		return "", err
	}
	buckets, err := s.ListBuckets()
	if err != nil {
		return "", err
	}
	for _, other := range buckets {
		if other.Name == name || other.RootPath == "" {
			continue
		}
		if samePath(other.RootPath, real) {
			return "", ErrRootPathInUse
		}
	}
	probe, err := os.CreateTemp(real, ".fnos-oss-probe-*")
	if err != nil {
		return "", fmt.Errorf("%w: 应用没有该目录的写入权限", ErrInvalidRootPath)
	}
	probeName := probe.Name()
	probe.Close()
	_ = os.Remove(probeName)
	return real, nil
}

func (s *Store) GetBucket(name string) (Bucket, error) {
	var b Bucket
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktBuckets).Get([]byte(name))
		if raw == nil {
			return ErrBucketNotFound
		}
		var err error
		b, err = decode[Bucket](raw)
		return err
	})
	return b, err
}

func (s *Store) ListBuckets() ([]Bucket, error) {
	var out []Bucket
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bktBuckets).ForEach(func(k, v []byte) error {
			b, err := decode[Bucket](v)
			if err == nil {
				out = append(out, b)
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (s *Store) SetBucketPolicy(name, policy string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		root := tx.Bucket(bktBuckets)
		raw := root.Get([]byte(name))
		if raw == nil {
			return ErrBucketNotFound
		}
		b, err := decode[Bucket](raw)
		if err != nil {
			return err
		}
		b.Policy = policy
		raw, _ = json.Marshal(b)
		return root.Put([]byte(name), raw)
	})
}

// SetBucketRoot re-points a bucket at another folder without touching any
// files. This is what makes a copied data volume usable after a move to a
// different NAS, where the same folder usually lives under another path.
func (s *Store) SetBucketRoot(name, rootPath string) (Bucket, error) {
	root, err := normalizeRoot(rootPath)
	if err != nil {
		return Bucket{}, err
	}
	b, err := s.GetBucket(name)
	if err != nil {
		return Bucket{}, err
	}
	if root != "" {
		real, err := s.ensureRootUsable(name, root)
		if err != nil {
			return Bucket{}, err
		}
		root = real
	}
	b.RootPath = root
	err = s.db.Update(func(tx *bolt.Tx) error {
		raw, _ := json.Marshal(b)
		return tx.Bucket(bktBuckets).Put([]byte(name), raw)
	})
	if err != nil {
		return Bucket{}, err
	}
	if root == "" {
		if err := os.MkdirAll(filepath.Join(s.dataDir, "objects", name), 0o755); err != nil {
			return Bucket{}, err
		}
	}
	// Cached usage belongs to the previous location and would be wrong now.
	s.usageMu.Lock()
	delete(s.usage, name)
	s.usageMu.Unlock()
	return b, nil
}

func (s *Store) DeleteBucket(name string) error {
	b, err := s.GetBucket(name)
	if err != nil {
		return err
	}
	// A bucket bound to a folder only counts the files inside that folder, and
	// the folder itself is never deleted: it belongs to the user. If the folder
	// is no longer authorised, skip the scan instead of reading a system path;
	// deleting the bucket then only drops metadata.
	if b.RootPath != "" {
		if real, err := s.authorizedRoot(b.RootPath); err == nil {
			empty, err := dirIsEmpty(real)
			if err != nil {
				return err
			}
			if !empty {
				return ErrBucketNotEmpty
			}
		}
	} else {
		prefix := []byte(name + "\x00")
		hasObjects := false
		err := s.db.View(func(tx *bolt.Tx) error {
			c := tx.Bucket(bktObjects).Cursor()
			k, _ := c.Seek(prefix)
			if k != nil && strings.HasPrefix(string(k), name+"\x00") {
				hasObjects = true
			}
			if !hasObjects {
				vc := tx.Bucket(bktVersions).Cursor()
				vk, _ := vc.Seek(prefix)
				if vk != nil && strings.HasPrefix(string(vk), name+"\x00") {
					hasObjects = true
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if hasObjects {
			return ErrBucketNotEmpty
		}
	}
	// Abort any dangling multipart uploads for this bucket.
	uploads, _ := s.ListUploads(name)
	for _, u := range uploads {
		_ = s.AbortUpload(u.UploadID)
	}
	err = s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bktBuckets).Delete([]byte(name)); err != nil {
			return err
		}
		// Drop index records that may outlive files deleted in the file manager.
		root := tx.Bucket(bktObjects)
		c := root.Cursor()
		prefix := []byte(name + "\x00")
		for k, _ := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, _ = c.Next() {
			if err := c.Delete(); err != nil {
				return err
			}
		}
		vc := tx.Bucket(bktVersions).Cursor()
		for k, _ := vc.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, _ = vc.Next() {
			if err := vc.Delete(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if b.RootPath == "" {
		_ = os.RemoveAll(filepath.Join(s.dataDir, "objects", name))
	}
	s.invalidateStats()
	return nil
}

// ---------------------------------------------------------------- objects

// SetBucketTenant assigns a bucket to a tenant (used by S3 create for
// non-default tenant credentials and by the admin API).
func (s *Store) SetBucketTenant(name, tenant string) (Bucket, error) {
	if tenant == "" {
		tenant = "default"
	}
	return s.updateBucket(name, func(b *Bucket) { b.Tenant = tenant })
}
