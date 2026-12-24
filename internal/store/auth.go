package store

import (
	"encoding/json"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	metaAuthCredential = []byte("auth/credential")
	metaSessionSecret  = []byte("auth/session_secret")
)

// AuthCredential returns the stored local administrator credential.
func (s *Store) AuthCredential() (AuthCredential, bool, error) {
	var c AuthCredential
	var ok bool
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktMeta).Get(metaAuthCredential)
		if raw == nil {
			return nil
		}
		v, err := decode[AuthCredential](raw)
		if err != nil {
			return err
		}
		c, ok = v, true
		return nil
	})
	return c, ok, err
}

func (s *Store) SaveAuthCredential(c AuthCredential) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktMeta).Put(metaAuthCredential, raw)
	})
}

// SessionSecret returns the persisted HMAC secret, creating it on first use.
func (s *Store) SessionSecret(makeSecret func() ([]byte, error)) ([]byte, error) {
	var secret []byte
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktMeta)
		if raw := b.Get(metaSessionSecret); len(raw) > 0 {
			secret = append([]byte(nil), raw...)
			return nil
		}
		raw, err := makeSecret()
		if err != nil {
			return err
		}
		secret = raw
		return b.Put(metaSessionSecret, raw)
	})
	return secret, err
}

// SetBucketQuota updates the byte quota for a bucket. Zero removes the quota.
func (s *Store) SetBucketQuota(name string, quota int64) (Bucket, error) {
	if quota < 0 {
		return Bucket{}, ErrInvalidQuota
	}
	return s.updateBucket(name, func(b *Bucket) { b.QuotaBytes = quota })
}

// SetBucketLifecycle sets the automatic expiration age in days (0 = disabled).
func (s *Store) SetBucketLifecycle(name string, days int) (Bucket, error) {
	if days < 0 || days > 36500 {
		return Bucket{}, ErrInvalidLifecycle
	}
	return s.updateBucket(name, func(b *Bucket) { b.LifecycleDays = days })
}

func (s *Store) updateBucket(name string, mutate func(*Bucket)) (Bucket, error) {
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
		mutate(&b)
		out = b
		encoded, err := json.Marshal(b)
		if err != nil {
			return err
		}
		return root.Put([]byte(name), encoded)
	})
	return out, err
}

// usageExact computes fresh usage for quota checks (never uses the cache).
func (s *Store) usageExact(b Bucket) (int64, error) {
	if b.RootPath != "" {
		real, err := s.authorizedRoot(b.RootPath)
		if err != nil {
			return 0, err
		}
		_, size := s.usageFromRoot(real)
		return size, nil
	}
	var size int64
	src := bktObjects
	if b.Versioning != "" {
		src = bktVersions
	}
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(src).Cursor()
		prefix := []byte(b.Name + "\x00")
		for k, v := c.Seek(prefix); k != nil && len(k) >= len(prefix) && string(k[:len(prefix)]) == string(prefix); k, v = c.Next() {
			if o, err := decode[Object](v); err == nil && !o.DeleteMarker {
				size += o.Size
			}
		}
		return nil
	})
	return size, err
}

// checkQuota verifies that adding an object of newSize (replacing any existing
// object with the same key) stays within the bucket quota.
func (s *Store) checkQuota(b Bucket, key string, newSize int64) error {
	if b.QuotaBytes <= 0 {
		return nil
	}
	used, err := s.usageExact(b)
	if err != nil {
		return err
	}
	var oldSize int64
	switch {
	case b.RootPath == "" && b.Versioning == "Enabled":
		// Every put creates a new version; older versions keep using space.
		oldSize = 0
	case b.RootPath == "" && b.Versioning == "Suspended":
		// A suspended bucket replaces its existing null version.
		if old, err := s.GetObjectVersion(b.Name, key, "null"); err == nil && !old.DeleteMarker {
			oldSize = old.Size
		}
	default:
		if old, err := s.GetObject(b.Name, key); err == nil && !old.DeleteMarker {
			oldSize = old.Size
		}
	}
	if used-oldSize+newSize > b.QuotaBytes {
		return ErrQuotaExceeded
	}
	return nil
}

// SweepLifecycle applies each bucket's legacy LifecycleDays and custom
// prefix/tag lifecycle rules, returning the number of removed objects or
// versions.
func (s *Store) SweepLifecycle(now time.Time) (int, error) {
	buckets, err := s.ListBuckets()
	if err != nil {
		return 0, err
	}
	total := 0
	for _, b := range buckets {
		n, err := s.sweepBucketLifecycle(b, now)
		if err == nil {
			total += n
		}
	}
	return total, nil
}
