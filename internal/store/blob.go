package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	bolt "go.etcd.io/bbolt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (s *Store) blobPath(bucket, key string) string {
	sum := sha256.Sum256([]byte(key))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(s.dataDir, "objects", bucket, h[:2], h[2:4], h)
}

func (s *Store) BlobPath(bucket, key string) string { return s.blobPath(bucket, key) }

// BucketUsage scans the object index for a bucket. Bucket counts are small
// enough on a NAS that this is cheaper than maintaining separate counters that
// can drift after crashes. Buckets bound to a folder are counted from disk and
// cached briefly, because a user's folder can hold a lot of files.
func (s *Store) BucketUsage(name string) (objects int64, size int64) {
	b, err := s.GetBucket(name)
	if err != nil {
		return 0, 0
	}
	if b.RootPath != "" {
		real, err := s.authorizedRoot(b.RootPath)
		if err != nil {
			return 0, 0
		}
		if objects, size, ok := s.cachedUsage(name); ok {
			return objects, size
		}
		objects, size = s.usageFromRoot(real)
		s.cacheUsage(name, objects, size)
		return objects, size
	}
	prefix := []byte(name + "\x00")
	src := bktObjects
	if b.Versioning != "" {
		src = bktVersions
	}
	_ = s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(src).Cursor()
		for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, v = c.Next() {
			o, err := decode[Object](v)
			if err == nil && !o.DeleteMarker {
				objects++
				size += o.Size
			}
		}
		return nil
	})
	return objects, size
}

func (s *Store) cachedUsage(bucket string) (int64, int64, bool) {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	e, ok := s.usage[bucket]
	if !ok || time.Since(e.at) > time.Minute {
		return 0, 0, false
	}
	return e.objects, e.size, true
}

func (s *Store) cacheUsage(bucket string, objects, size int64) {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	if s.usage == nil {
		s.usage = map[string]usageEntry{}
	}
	s.usage[bucket] = usageEntry{at: time.Now(), objects: objects, size: size}
}

func (s *Store) TempFile() (*os.File, error) {
	return os.CreateTemp(filepath.Join(s.dataDir, "tmp"), "oss-*")
}

// SaveObjectFile atomically installs src as the object payload and writes its
// metadata. The caller owns src and may delete it after this returns.
func (s *Store) SaveObjectFile(bucket string, meta Object, src string) error {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return err
	}
	switch meta.SSE {
	case "":
	case "AES256":
		if b.RootPath != "" {
			return ErrSSEUnsupported
		}
		if err := s.encryptFile(src, ""); err != nil {
			return err
		}
	case "aws:kms":
		if b.RootPath != "" {
			return ErrSSEUnsupported
		}
		if st, serr := s.Settings(); serr == nil && strings.TrimSpace(st.ExternalKMSEndpoint) != "" {
			if id, ok := externalKeyID(st, meta.SSEKeyID); ok {
				wrapped, werr := s.encryptFileExternal(src, id)
				if werr != nil {
					return werr
				}
				meta.SSEKeyID = id
				meta.WrappedKey = wrapped
				break
			}
		}
		if meta.SSEKeyID == "" {
			meta.SSEKeyID = "default"
		}
		if err := s.encryptFile(src, meta.SSEKeyID); err != nil {
			return err
		}
	case "AES256-C":
		if b.RootPath != "" {
			return ErrSSEUnsupported
		}
		if len(meta.CustomerKey) != 32 {
			return ErrInvalidCustomerKey
		}
		encKey, macKey := sseCCustomerKeys(meta.CustomerKey)
		if err := s.encryptFileWithKeys(src, encKey, macKey); err != nil {
			return err
		}
	default:
		return ErrSSEUnsupported
	}
	if b.RootPath == "" {
		if st, serr := s.Settings(); serr == nil && st.ErasureParity > 0 && meta.Size > 0 {
			meta.Erasure = true
		}
	}
	if b.RootPath == "" && b.Versioning != "" {
		return s.saveObjectVersioned(b, meta, src)
	}
	if err := s.checkQuota(b, meta.Key, meta.Size); err != nil {
		return err
	}
	if b.RootPath != "" {
		return s.saveObjectToRoot(b, meta, src)
	}
	return s.saveObjectBlob(bucket, meta, src)
}

func (s *Store) saveObjectBlob(bucket string, meta Object, src string) error {
	dst := s.blobPath(bucket, meta.Key)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		// Cross-device fallback (tmp and objects normally share a volume).
		if err := copyFile(src, dst); err != nil {
			return err
		}
		_ = os.Remove(src)
	}
	if meta.ModTime.IsZero() {
		meta.ModTime = time.Now().UTC()
	}
	if meta.StorageClass == "" {
		meta.StorageClass = "STANDARD"
	}
	if meta.Erasure {
		var eerr error
		if st, serr := s.Settings(); serr == nil && st.ErasureMode == "rs" {
			eerr = s.encodeRSBlob(&meta, dst)
		} else {
			eerr = encodeErasureShards(dst)
		}
		if eerr != nil {
			_ = os.Remove(dst)
			return eerr
		}
	}
	raw, _ := json.Marshal(meta)
	err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktObjects).Put(objKey(bucket, meta.Key), raw)
	})
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	s.invalidateStats()
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(out, in)
	if err := out.Close(); err != nil && cerr == nil {
		cerr = err
	}
	if cerr != nil {
		_ = os.Remove(dst)
	}
	return cerr
}

func (s *Store) GetObject(bucket, key string) (Object, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return Object{}, err
	}
	if b.RootPath != "" {
		return s.getObjectFromRoot(b, key)
	}
	o, err := s.getObjectBlob(bucket, key)
	if err != nil {
		return o, err
	}
	if o.DeleteMarker {
		return o, ErrObjectNotFound
	}
	return o, nil
}

func (s *Store) getObjectBlob(bucket, key string) (Object, error) {
	var o Object
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktObjects).Get(objKey(bucket, key))
		if raw == nil {
			return ErrObjectNotFound
		}
		var err error
		o, err = decode[Object](raw)
		return err
	})
	return o, err
}

func (s *Store) OpenObject(bucket, key string) (*os.File, Object, error) {
	return s.OpenObjectVersion(bucket, key, "")
}

func (s *Store) DeleteObject(bucket, key string) (bool, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return false, err
	}
	if b.RootPath != "" {
		return s.deleteFromRoot(b, key)
	}
	if b.Versioning != "" {
		res, err := s.DeleteObjectForS3(bucket, key, "", false)
		if err != nil {
			return false, err
		}
		return res.DeleteMarker || res.VersionID != "", nil
	}
	existed := false
	var oldRaw []byte
	err = s.db.Update(func(tx *bolt.Tx) error {
		root := tx.Bucket(bktObjects)
		k := objKey(bucket, key)
		if raw := root.Get(k); raw != nil {
			existed = true
			oldRaw = append([]byte(nil), raw...)
		}
		return root.Delete(k)
	})
	if err != nil {
		return existed, err
	}
	if existed {
		var old Object
		if len(oldRaw) > 0 {
			_ = json.Unmarshal(oldRaw, &old)
		}
		base := s.blobPath(bucket, key)
		_ = os.Remove(base)
		if old.ErasureScheme == erasureSchemeRS {
			st, _ := s.Settings()
			s.removeRSShards(st, old.ErasureID)
		}
		s.invalidateStats()
	}
	return existed, nil
}

func (s *Store) ListObjects(bucket, prefix, delimiter, after string, max int) (ListResult, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return ListResult{}, err
	}
	if max <= 0 || max > 1000 {
		max = 1000
	}
	if b.RootPath != "" {
		return s.listObjectsFromRoot(b, prefix, delimiter, after, max)
	}
	return s.listObjectsIndex(bucket, prefix, delimiter, after, max)
}

func (s *Store) listObjectsIndex(bucket, prefix, delimiter, after string, max int) (ListResult, error) {
	res := ListResult{}
	seenPrefix := map[string]bool{}
	base := []byte(bucket + "\x00")
	full := append(append([]byte{}, base...), []byte(prefix)...)
	count := 0
	lastMarker := ""
	// When the previous page ended on a common prefix, the marker is that
	// prefix itself; every key below it belongs to the already-returned group.
	skipPrefix := ""
	if delimiter != "" && after != "" && strings.HasSuffix(after, delimiter) {
		skipPrefix = after
	}

	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bktObjects).Cursor()
		for k, v := c.Seek(full); k != nil && strings.HasPrefix(string(k), string(base)); k, v = c.Next() {
			key := string(k[len(base):])
			if !strings.HasPrefix(key, prefix) {
				break
			}
			if after != "" && key <= after {
				continue
			}
			if skipPrefix != "" && strings.HasPrefix(key, skipPrefix) {
				continue
			}
			o, err := decode[Object](v)
			if err != nil || o.DeleteMarker {
				continue
			}
			if count >= max {
				res.IsTruncated = true
				res.NextMarker = lastMarker
				break
			}
			if delimiter != "" {
				rest := key[len(prefix):]
				if idx := strings.Index(rest, delimiter); idx >= 0 {
					cp := prefix + rest[:idx+len(delimiter)]
					if !seenPrefix[cp] {
						seenPrefix[cp] = true
						res.CommonPrefixes = append(res.CommonPrefixes, cp)
						count++
						lastMarker = cp
					}
					continue
				}
			}
			res.Objects = append(res.Objects, o)
			count++
			lastMarker = key
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	sort.Strings(res.CommonPrefixes)
	res.KeyCount = len(res.Objects) + len(res.CommonPrefixes)
	return res, nil
}

// ---------------------------------------------------------------- multipart
