package store

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	// ErrObjectLocked is returned when a version cannot be deleted or its
	// retention shortened because retention or legal hold protects it.
	ErrObjectLocked = errors.New("object is locked by retention or legal hold")
	// ErrInvalidRetention is returned for malformed or past retention values.
	ErrInvalidRetention = errors.New("invalid object lock retention")
	// ErrInvalidVersioning is returned for unknown versioning status values.
	ErrInvalidVersioning = errors.New("invalid versioning status")
	// ErrInvalidObjectLock is returned for invalid object lock configuration.
	ErrInvalidObjectLock = errors.New("invalid object lock configuration")
	// ErrVersioningUnsupported is returned when versioning or object lock is
	// requested for a folder-bound bucket (whose files are user-owned).
	ErrVersioningUnsupported = errors.New("versioning is not supported for folder-bound buckets")
)

func versionKey(bucket, key, versionID string) []byte {
	return []byte(bucket + "\x00" + key + "\x00" + versionID)
}

func newVersionID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%020d%s", time.Now().UTC().UnixNano(), hex.EncodeToString(b))
}

func (s *Store) blobVersionPath(bucket, key, versionID string) string {
	if versionID == "" || versionID == "null" {
		return s.blobPath(bucket, key)
	}
	sum := sha256.Sum256([]byte(key))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(s.dataDir, "objects", bucket, "v", h[:2], h[2:4], h, "v-"+versionID)
}

// migrateNullVersions records every existing object of a bucket as its "null"
// version, which is what S3 does when versioning is first enabled.
func migrateNullVersions(tx *bolt.Tx, name string) error {
	c := tx.Bucket(bktObjects).Cursor()
	prefix := []byte(name + "\x00")
	var list []Object
	for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), name+"\x00"); k, v = c.Next() {
		o, err := decode[Object](v)
		if err != nil {
			continue
		}
		if o.VersionID == "" {
			o.VersionID = "null"
			list = append(list, o)
		}
	}
	for _, o := range list {
		raw, err := json.Marshal(o)
		if err != nil {
			return err
		}
		if err := tx.Bucket(bktVersions).Put(versionKey(name, o.Key, "null"), raw); err != nil {
			return err
		}
		if err := tx.Bucket(bktObjects).Put(objKey(name, o.Key), raw); err != nil {
			return err
		}
	}
	return nil
}

// SetBucketVersioning switches versioning on or off (suspended) for a bucket.
func (s *Store) SetBucketVersioning(name, status string) (Bucket, error) {
	status = strings.TrimSpace(status)
	if status != "Enabled" && status != "Suspended" {
		return Bucket{}, ErrInvalidVersioning
	}
	var out Bucket
	err := s.db.Update(func(tx *bolt.Tx) error {
		root := tx.Bucket(bktBuckets)
		raw := root.Get([]byte(name))
		if raw == nil {
			return ErrBucketNotFound
		}
		b, err := decode[Bucket](raw)
		if err != nil {
			return err
		}
		if b.RootPath != "" {
			return ErrVersioningUnsupported
		}
		if b.ObjectLockEnabled && status == "Suspended" {
			return fmt.Errorf("%w: versioning cannot be suspended while object lock is enabled", ErrInvalidObjectLock)
		}
		if b.Versioning == "" && status == "Enabled" {
			if err := migrateNullVersions(tx, name); err != nil {
				return err
			}
		}
		b.Versioning = status
		out = b
		encoded, err := json.Marshal(b)
		if err != nil {
			return err
		}
		return root.Put([]byte(name), encoded)
	})
	if err != nil {
		return Bucket{}, err
	}
	return out, nil
}

// SetBucketObjectLock enables object lock (which also enables versioning and can
// never be undone), or changes the default retention applied to new objects.
func (s *Store) SetBucketObjectLock(name string, enabled bool, mode string, days int) (Bucket, error) {
	mode = strings.ToUpper(strings.TrimSpace(mode))
	if mode != "" && mode != "GOVERNANCE" && mode != "COMPLIANCE" {
		return Bucket{}, ErrInvalidObjectLock
	}
	if mode != "" && (days < 1 || days > 36500) {
		return Bucket{}, ErrInvalidObjectLock
	}
	if mode == "" && days != 0 {
		return Bucket{}, ErrInvalidObjectLock
	}
	var out Bucket
	err := s.db.Update(func(tx *bolt.Tx) error {
		root := tx.Bucket(bktBuckets)
		raw := root.Get([]byte(name))
		if raw == nil {
			return ErrBucketNotFound
		}
		b, err := decode[Bucket](raw)
		if err != nil {
			return err
		}
		if b.RootPath != "" {
			return ErrVersioningUnsupported
		}
		if !enabled {
			if b.ObjectLockEnabled {
				return fmt.Errorf("%w: object lock cannot be disabled once enabled", ErrInvalidObjectLock)
			}
			if mode != "" || days != 0 {
				return ErrInvalidObjectLock
			}
			out = b
			return nil
		}
		if !b.ObjectLockEnabled {
			if b.Versioning == "" {
				if err := migrateNullVersions(tx, name); err != nil {
					return err
				}
			}
			b.Versioning = "Enabled"
			b.ObjectLockEnabled = true
		}
		b.ObjectLockMode = mode
		b.ObjectLockDays = days
		out = b
		encoded, err := json.Marshal(b)
		if err != nil {
			return err
		}
		return root.Put([]byte(name), encoded)
	})
	if err != nil {
		return Bucket{}, err
	}
	return out, nil
}

// saveObjectVersioned stores a new version (or the null version while
// versioning is suspended) of an object in an internal bucket.
func (s *Store) saveObjectVersioned(b Bucket, meta Object, src string) error {
	now := time.Now().UTC()
	meta.ModTime = now
	meta.DeleteMarker = false
	if meta.StorageClass == "" {
		meta.StorageClass = "STANDARD"
	}
	if b.Versioning == "Enabled" {
		if meta.VersionID == "" {
			meta.VersionID = newVersionID()
		}
	} else {
		meta.VersionID = "null"
	}
	if meta.RetentionMode != "" || meta.RetainUntil != nil || meta.LegalHold {
		if !b.ObjectLockEnabled {
			return fmt.Errorf("%w: object lock is not enabled on this bucket", ErrInvalidRetention)
		}
	}
	if b.ObjectLockEnabled {
		if meta.RetentionMode != "" || meta.RetainUntil != nil {
			if meta.RetentionMode == "" || meta.RetainUntil == nil || !meta.RetainUntil.After(now) {
				return ErrInvalidRetention
			}
			if meta.RetentionMode != "GOVERNANCE" && meta.RetentionMode != "COMPLIANCE" {
				return ErrInvalidRetention
			}
		} else if b.ObjectLockMode != "" && b.ObjectLockDays > 0 {
			until := now.Add(time.Duration(b.ObjectLockDays) * 24 * time.Hour)
			meta.RetentionMode = b.ObjectLockMode
			meta.RetainUntil = &until
		}
	}
	if err := s.checkQuota(b, meta.Key, meta.Size); err != nil {
		return err
	}
	dst := s.blobVersionPath(b.Name, meta.Key, meta.VersionID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		if err := copyFile(src, dst); err != nil {
			return err
		}
		_ = os.Remove(src)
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
	raw, err := json.Marshal(meta)
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	err = s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bktVersions).Put(versionKey(b.Name, meta.Key, meta.VersionID), raw); err != nil {
			return err
		}
		return tx.Bucket(bktObjects).Put(objKey(b.Name, meta.Key), raw)
	})
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	s.invalidateStats()
	return nil
}

// GetObjectVersion returns the current version (versionID == "") or one
// specific version. Delete markers are returned as objects with DeleteMarker.
func (s *Store) GetObjectVersion(bucket, key, versionID string) (Object, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return Object{}, err
	}
	if b.RootPath != "" {
		if versionID != "" {
			return Object{}, ErrVersioningUnsupported
		}
		return s.getObjectFromRoot(b, key)
	}
	if versionID == "" {
		return s.getObjectBlob(bucket, key)
	}
	var o Object
	err = s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktVersions).Get(versionKey(bucket, key, versionID))
		if raw == nil {
			return ErrObjectNotFound
		}
		var derr error
		o, derr = decode[Object](raw)
		return derr
	})
	return o, err
}

// OpenObjectVersion opens a specific version's payload; versionID == "" picks
// the current version. Delete markers never open a file.
func (s *Store) OpenObjectVersion(bucket, key, versionID string) (*os.File, Object, error) {
	return s.OpenObjectVersionWithKey(bucket, key, versionID, nil)
}

// OpenObjectVersionWithKey is OpenObjectVersion with an optional SSE-C
// customer key for decrypting AES256-C objects.
func (s *Store) OpenObjectVersionWithKey(bucket, key, versionID string, customerKey []byte) (*os.File, Object, error) {
	o, err := s.GetObjectVersion(bucket, key, versionID)
	if err != nil {
		return nil, o, err
	}
	if o.DeleteMarker {
		return nil, o, ErrObjectNotFound
	}
	b, err := s.GetBucket(bucket)
	if err != nil {
		return nil, o, err
	}
	var p string
	if b.RootPath != "" {
		real, err := s.authorizedRoot(b.RootPath)
		if err != nil {
			return nil, o, err
		}
		p, err = secureObjectPath(real, key)
		if err != nil {
			return nil, o, err
		}
	} else {
		p = s.blobVersionPath(bucket, key, o.VersionID)
	}
	f, err := os.Open(p)
	if err != nil && os.IsNotExist(err) && o.Erasure && o.ErasureScheme == erasureSchemeRS {
		if nf, rerr := s.openRSBlob(p, o); rerr == nil {
			f, err = nf, nil
		}
	}
	if err != nil && os.IsNotExist(err) && o.Erasure {
		if data, rerr := readErasureShards(p, o.Size); rerr == nil {
			if tmp, terr := s.TempFile(); terr == nil {
				if _, werr := tmp.Write(data); werr == nil {
					_ = tmp.Close()
					if nf, oerr := os.Open(tmp.Name()); oerr == nil {
						_ = os.Remove(tmp.Name())
						f, err = nf, nil
					}
				} else {
					_ = tmp.Close()
				}
			}
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			return nil, o, ErrObjectNotFound
		}
		return nil, o, err
	}
	if o.SSE != "" {
		plain, derr := s.decryptObjectFile(f, o, customerKey)
		_ = f.Close()
		if derr != nil {
			return nil, o, derr
		}
		return plain, o, nil
	}
	return f, o, nil
}

// VersionDeleteResult describes what a delete produced (a delete marker on a
// versioned bucket, or the removed version when a versionId was supplied).
type VersionDeleteResult struct {
	VersionID             string
	DeleteMarker          bool
	DeleteMarkerVersionID string
}

func lockPreventsDelete(o Object, now time.Time, bypass bool) bool {
	if o.LegalHold {
		return true
	}
	if o.RetainUntil != nil && now.Before(*o.RetainUntil) {
		if o.RetentionMode == "COMPLIANCE" || !bypass {
			return true
		}
	}
	return false
}

// DeleteVersion permanently removes one version. Deleting the current version
// reveals the newest remaining version (or removes the object entirely).
func (s *Store) DeleteVersion(bucket, key, versionID string, bypass bool) (Object, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return Object{}, err
	}
	if b.RootPath != "" {
		return Object{}, ErrVersioningUnsupported
	}
	var out Object
	var blobToRemove string
	err = s.db.Update(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktVersions).Get(versionKey(bucket, key, versionID))
		if raw == nil {
			return ErrObjectNotFound
		}
		o, err := decode[Object](raw)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if lockPreventsDelete(o, now, bypass) {
			return ErrObjectLocked
		}
		if err := tx.Bucket(bktVersions).Delete(versionKey(bucket, key, versionID)); err != nil {
			return err
		}
		objB := tx.Bucket(bktObjects)
		curRaw := objB.Get(objKey(bucket, key))
		if curRaw != nil {
			cur, err := decode[Object](curRaw)
			if err == nil && cur.VersionID == versionID {
				next, ok, err := newestVersionTx(tx, bucket, key)
				if err != nil {
					return err
				}
				if ok {
					raw2, err := json.Marshal(next)
					if err != nil {
						return err
					}
					if err := objB.Put(objKey(bucket, key), raw2); err != nil {
						return err
					}
				} else if err := objB.Delete(objKey(bucket, key)); err != nil {
					return err
				}
			}
		}
		out = o
		if !o.DeleteMarker {
			blobToRemove = s.blobVersionPath(bucket, key, versionID)
		}
		return nil
	})
	if err != nil {
		return Object{}, err
	}
	if blobToRemove != "" {
		_ = os.Remove(blobToRemove)
		if out.ErasureScheme == erasureSchemeRS {
			st, _ := s.Settings()
			s.removeRSShards(st, out.ErasureID)
		}
	}
	s.invalidateStats()
	return out, nil
}

// newestVersionTx picks the most recently written remaining version for a key.
func newestVersionTx(tx *bolt.Tx, bucket, key string) (Object, bool, error) {
	prefix := []byte(bucket + "\x00" + key + "\x00")
	c := tx.Bucket(bktVersions).Cursor()
	var best Object
	found := false
	for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, v = c.Next() {
		o, err := decode[Object](v)
		if err != nil {
			continue
		}
		if !found || o.ModTime.After(best.ModTime) || (o.ModTime.Equal(best.ModTime) && versionOrder(o, best)) {
			best = o
			found = true
		}
	}
	return best, found, nil
}

// versionOrder reports whether a should sort before b (newest first).
func versionOrder(a, b Object) bool {
	if a.VersionID == b.VersionID {
		return false
	}
	if a.VersionID == "null" {
		return false
	}
	if b.VersionID == "null" {
		return true
	}
	return a.VersionID > b.VersionID
}

func (s *Store) putDeleteMarker(b Bucket, marker Object) error {
	raw, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	err = s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bktVersions).Put(versionKey(b.Name, marker.Key, marker.VersionID), raw); err != nil {
			return err
		}
		return tx.Bucket(bktObjects).Put(objKey(b.Name, marker.Key), raw)
	})
	if err != nil {
		return err
	}
	if marker.VersionID == "null" {
		_ = os.Remove(s.blobVersionPath(b.Name, marker.Key, "null"))
	}
	s.invalidateStats()
	return nil
}

// DeleteObjectForS3 implements S3 delete semantics: a delete without a version
// id adds a delete marker on a versioned bucket, and deletes the object on an
// unversioned bucket.
func (s *Store) DeleteObjectForS3(bucket, key, versionID string, bypass bool) (VersionDeleteResult, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return VersionDeleteResult{}, err
	}
	if b.RootPath != "" {
		if versionID != "" {
			return VersionDeleteResult{}, ErrVersioningUnsupported
		}
		_, err := s.deleteFromRoot(b, key)
		return VersionDeleteResult{}, err
	}
	if versionID != "" {
		o, err := s.DeleteVersion(bucket, key, versionID, bypass)
		if err != nil {
			return VersionDeleteResult{}, err
		}
		return VersionDeleteResult{VersionID: o.VersionID}, nil
	}
	switch b.Versioning {
	case "Enabled", "Suspended":
		id := "null"
		if b.Versioning == "Enabled" {
			id = newVersionID()
		}
		marker := Object{
			Key: key, VersionID: id, DeleteMarker: true, ModTime: time.Now().UTC(),
			StorageClass: "STANDARD", ContentType: contentTypeForKey(key),
		}
		if err := s.putDeleteMarker(b, marker); err != nil {
			return VersionDeleteResult{}, err
		}
		return VersionDeleteResult{DeleteMarker: true, DeleteMarkerVersionID: id}, nil
	default:
		if _, err := s.DeleteObject(bucket, key); err != nil {
			return VersionDeleteResult{}, err
		}
		return VersionDeleteResult{}, nil
	}
}

func (s *Store) getVersionRecordTx(tx *bolt.Tx, bucket, key, versionID string) (Object, error) {
	var raw []byte
	if versionID == "" {
		raw = tx.Bucket(bktObjects).Get(objKey(bucket, key))
	} else {
		raw = tx.Bucket(bktVersions).Get(versionKey(bucket, key, versionID))
	}
	if raw == nil {
		return Object{}, ErrObjectNotFound
	}
	return decode[Object](raw)
}

func (s *Store) saveVersionRecordTx(tx *bolt.Tx, bucket string, o Object) error {
	raw, err := json.Marshal(o)
	if err != nil {
		return err
	}
	if o.VersionID != "" {
		if err := tx.Bucket(bktVersions).Put(versionKey(bucket, o.Key, o.VersionID), raw); err != nil {
			return err
		}
	}
	objB := tx.Bucket(bktObjects)
	curRaw := objB.Get(objKey(bucket, o.Key))
	if curRaw != nil {
		cur, err := decode[Object](curRaw)
		if err == nil && cur.VersionID == o.VersionID {
			return objB.Put(objKey(bucket, o.Key), raw)
		}
	}
	return nil
}

// SetObjectRetention changes the retention of one version ("" = current). A
// shorter period on an active COMPLIANCE lock is rejected; on GOVERNANCE it
// requires bypass.
func (s *Store) SetObjectRetention(bucket, key, versionID, mode string, until time.Time, bypass bool) (Object, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return Object{}, err
	}
	if b.RootPath != "" || !b.ObjectLockEnabled {
		return Object{}, fmt.Errorf("%w: object lock is not enabled on this bucket", ErrInvalidObjectLock)
	}
	mode = strings.ToUpper(strings.TrimSpace(mode))
	if mode != "" && mode != "GOVERNANCE" && mode != "COMPLIANCE" {
		return Object{}, ErrInvalidRetention
	}
	now := time.Now().UTC()
	var out Object
	err = s.db.Update(func(tx *bolt.Tx) error {
		o, err := s.getVersionRecordTx(tx, bucket, key, versionID)
		if err != nil {
			return err
		}
		if o.DeleteMarker {
			return ErrObjectNotFound
		}
		oldActive := o.RetainUntil != nil && now.Before(*o.RetainUntil)
		shortening := o.RetainUntil != nil && (mode == "" || until.Before(*o.RetainUntil))
		if oldActive && shortening {
			if o.RetentionMode == "COMPLIANCE" {
				return ErrObjectLocked
			}
			if !bypass {
				return ErrObjectLocked
			}
		}
		if mode == "" {
			o.RetentionMode = ""
			o.RetainUntil = nil
		} else {
			if !until.After(now) {
				return ErrInvalidRetention
			}
			o.RetentionMode = mode
			u := until.UTC()
			o.RetainUntil = &u
		}
		if err := s.saveVersionRecordTx(tx, bucket, o); err != nil {
			return err
		}
		out = o
		return nil
	})
	if err != nil {
		return Object{}, err
	}
	s.invalidateStats()
	return out, nil
}

// SetObjectLegalHold turns legal hold ON or OFF for one version.
func (s *Store) SetObjectLegalHold(bucket, key, versionID string, on bool) (Object, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return Object{}, err
	}
	if b.RootPath != "" || !b.ObjectLockEnabled {
		return Object{}, fmt.Errorf("%w: object lock is not enabled on this bucket", ErrInvalidObjectLock)
	}
	var out Object
	err = s.db.Update(func(tx *bolt.Tx) error {
		o, err := s.getVersionRecordTx(tx, bucket, key, versionID)
		if err != nil {
			return err
		}
		if o.DeleteMarker {
			return ErrObjectNotFound
		}
		o.LegalHold = on
		if err := s.saveVersionRecordTx(tx, bucket, o); err != nil {
			return err
		}
		out = o
		return nil
	})
	if err != nil {
		return Object{}, err
	}
	return out, nil
}

// ListVersionsResult is the result of ListObjectVersions.
type ListVersionsResult struct {
	Versions            []Object
	DeleteMarkers       []Object
	CommonPrefixes      []string
	IsTruncated         bool
	NextKeyMarker       string
	NextVersionIDMarker string
	KeyCount            int
}

type versionEntry struct {
	key       string
	versionID string
	o         Object
	latest    bool
}

// ListObjectVersions lists every version and delete marker under prefix, with
// the newest version of each key first.
func (s *Store) ListObjectVersions(bucket, prefix, delimiter, keyMarker, versionIDMarker string, max int) (ListVersionsResult, error) {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return ListVersionsResult{}, err
	}
	if max <= 0 || max > 1000 {
		max = 1000
	}
	base := []byte(bucket + "\x00")
	byKey := map[string][]Object{}
	current := map[string]string{}
	err = s.db.View(func(tx *bolt.Tx) error {
		curB := tx.Bucket(bktObjects)
		c := curB.Cursor()
		for k, v := c.Seek(base); k != nil && strings.HasPrefix(string(k), string(base)); k, v = c.Next() {
			key := string(k[len(base):])
			if o, err := decode[Object](v); err == nil {
				current[key] = o.VersionID
			}
		}
		var src *bolt.Bucket
		if b.RootPath == "" && b.Versioning != "" {
			src = tx.Bucket(bktVersions)
		} else {
			src = curB
		}
		c2 := src.Cursor()
		for k, v := c2.Seek(base); k != nil && strings.HasPrefix(string(k), string(base)); k, v = c2.Next() {
			rest := string(k[len(base):])
			if src == curB {
				// objects are keyed bucket\x00key
				o, err := decode[Object](v)
				if err != nil {
					continue
				}
				if o.VersionID == "" {
					o.VersionID = "null"
				}
				byKey[rest] = append(byKey[rest], o)
				continue
			}
			i := strings.IndexByte(rest, 0)
			if i < 0 {
				continue
			}
			key := rest[:i]
			o, err := decode[Object](v)
			if err != nil {
				continue
			}
			byKey[key] = append(byKey[key], o)
		}
		return nil
	})
	if err != nil {
		return ListVersionsResult{}, err
	}
	keys := make([]string, 0, len(byKey))
	cpSet := map[string]bool{}
	for key := range byKey {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		if delimiter != "" {
			rest := key[len(prefix):]
			if idx := strings.Index(rest, delimiter); idx >= 0 {
				cpSet[prefix+rest[:idx+len(delimiter)]] = true
				continue
			}
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var entries []versionEntry
	for _, key := range keys {
		list := byKey[key]
		sort.SliceStable(list, func(i, j int) bool {
			if !list[i].ModTime.Equal(list[j].ModTime) {
				return list[i].ModTime.After(list[j].ModTime)
			}
			return versionOrder(list[i], list[j])
		})
		for _, o := range list {
			latest := false
			if b.RootPath == "" && b.Versioning != "" {
				latest = current[key] == o.VersionID
			} else {
				latest = true
			}
			entries = append(entries, versionEntry{key: key, versionID: o.VersionID, o: o, latest: latest})
		}
	}
	// Apply key/version markers.
	startIdx := 0
	if keyMarker != "" {
		if versionIDMarker != "" {
			for i, e := range entries {
				if e.key == keyMarker && e.versionID == versionIDMarker {
					startIdx = i + 1
					break
				}
			}
		} else {
			for i, e := range entries {
				if e.key > keyMarker {
					startIdx = i
					break
				}
				if i == len(entries)-1 {
					startIdx = len(entries)
				}
			}
			if len(entries) == 0 {
				startIdx = 0
			}
		}
	}
	remaining := entries[startIdx:]
	out := ListVersionsResult{}
	cps := make([]string, 0, len(cpSet))
	for cp := range cpSet {
		cps = append(cps, cp)
	}
	sort.Strings(cps)
	// Common prefixes come after keys in S3 ordering; simpler: if no version
	// entries remain, return the prefixes now.
	if len(remaining) == 0 {
		if len(cps) > max {
			cps = cps[:max]
			out.IsTruncated = true
		}
		out.CommonPrefixes = cps
		out.KeyCount = len(cps)
		return out, nil
	}
	taken := remaining
	if len(taken) > max {
		taken = taken[:max]
		out.IsTruncated = true
		last := taken[len(taken)-1]
		out.NextKeyMarker = last.key
		out.NextVersionIDMarker = last.versionID
	}
	for _, e := range taken {
		o := e.o
		// IsLatest is communicated through the XML DeleteMarker/Version fields.
		if e.o.DeleteMarker {
			out.DeleteMarkers = append(out.DeleteMarkers, o)
		} else {
			out.Versions = append(out.Versions, o)
		}
	}
	// Store the latest flag via a side table is unnecessary for S3 XML: the
	// handler computes IsLatest by comparing with the current object.
	out.CommonPrefixes = cps
	out.KeyCount = len(taken)
	return out, nil
}

// IsLatestVersion reports whether versionID is the current version of key.
func (s *Store) IsLatestVersion(bucket, key, versionID string) bool {
	o, err := s.GetObject(bucket, key)
	if err != nil {
		return false
	}
	if o.VersionID == "" {
		return versionID == "null"
	}
	return o.VersionID == versionID
}

// sweepVersioned removes expired object versions and delete markers whose age
// exceeds cutoff unless protected by retention or legal hold.
func (s *Store) sweepVersioned(b Bucket, cutoff time.Time) (int, error) {
	var candidates []Object
	prefix := []byte(b.Name + "\x00")
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bktVersions).Cursor()
		for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, v = c.Next() {
			o, err := decode[Object](v)
			if err != nil {
				continue
			}
			if o.ModTime.Before(cutoff) {
				candidates = append(candidates, o)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	total := 0
	for _, o := range candidates {
		if o.LegalHold {
			continue
		}
		if o.RetainUntil != nil && now.Before(*o.RetainUntil) {
			continue
		}
		if _, err := s.DeleteVersion(b.Name, o.Key, o.VersionID, false); err == nil {
			total++
		}
	}
	return total, nil
}
