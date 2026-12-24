package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func randomID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Store) CreateUpload(u Upload) (Upload, error) {
	if _, err := s.GetBucket(u.Bucket); err != nil {
		return Upload{}, err
	}
	u.UploadID = randomID(20)
	u.Created = time.Now().UTC()
	if u.StorageClass == "" {
		u.StorageClass = "STANDARD"
	}
	raw, _ := json.Marshal(u)
	err := s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bktUploads).Put([]byte(u.UploadID), raw); err != nil {
			return err
		}
		return tx.Bucket(bktMeta).Put([]byte("upload:"+u.UploadID), []byte(u.Bucket))
	})
	if err != nil {
		return Upload{}, err
	}
	_ = os.MkdirAll(filepath.Join(s.dataDir, "uploads", u.UploadID), 0o755)
	return u, nil
}

func (s *Store) GetUpload(id string) (Upload, error) {
	var u Upload
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktUploads).Get([]byte(id))
		if raw == nil {
			return ErrUploadNotFound
		}
		var err error
		u, err = decode[Upload](raw)
		return err
	})
	return u, err
}

func (s *Store) ListUploads(bucket string) ([]Upload, error) {
	var out []Upload
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bktUploads).ForEach(func(k, v []byte) error {
			u, err := decode[Upload](v)
			if err == nil && (bucket == "" || u.Bucket == bucket) {
				out = append(out, u)
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, err
}

func (s *Store) PutPart(id string, part Part, src string) error {
	if _, err := s.GetUpload(id); err != nil {
		return err
	}
	dst := filepath.Join(s.dataDir, "uploads", id, fmt.Sprintf("%05d", part.Number))
	if err := os.Rename(src, dst); err != nil {
		if err := copyFile(src, dst); err != nil {
			return err
		}
		_ = os.Remove(src)
	}
	raw, _ := json.Marshal(part)
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktParts).Put([]byte(fmt.Sprintf("%s\x00%05d", id, part.Number)), raw)
	})
}

func (s *Store) ListParts(id string) ([]Part, error) {
	if _, err := s.GetUpload(id); err != nil {
		return nil, err
	}
	var out []Part
	prefix := []byte(id + "\x00")
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bktParts).Cursor()
		for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), id+"\x00"); k, v = c.Next() {
			p, err := decode[Part](v)
			if err == nil {
				out = append(out, p)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, err
}

func (s *Store) PartPath(id string, number int) string {
	return filepath.Join(s.dataDir, "uploads", id, fmt.Sprintf("%05d", number))
}

func (s *Store) AbortUpload(id string) error {
	if _, err := s.GetUpload(id); err != nil {
		return err
	}
	err := s.db.Update(func(tx *bolt.Tx) error {
		if err := tx.Bucket(bktUploads).Delete([]byte(id)); err != nil {
			return err
		}
		_ = tx.Bucket(bktMeta).Delete([]byte("upload:" + id))
		c := tx.Bucket(bktParts).Cursor()
		prefix := []byte(id + "\x00")
		for k, _ := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), id+"\x00"); k, _ = c.Next() {
			if err := c.Delete(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	_ = os.RemoveAll(filepath.Join(s.dataDir, "uploads", id))
	s.invalidateStats()
	return nil
}

// CompleteUpload concatenates the requested parts in order and stores the
// result as a normal object. It returns the resulting metadata.
func (s *Store) CompleteUpload(u Upload, parts []Part, etag string) (Object, error) {
	return s.CompleteUploadWithKey(u, parts, etag, nil)
}

// CompleteUploadWithKey completes a multipart upload; SSE-C uploads require the
// customer key to decrypt each stored part before the final object is written.
func (s *Store) CompleteUploadWithKey(u Upload, parts []Part, etag string, customerKey []byte) (Object, error) {
	if u.SSE == "AES256-C" && len(customerKey) != 32 {
		return Object{}, ErrInvalidCustomerKey
	}
	tmp, err := s.TempFile()
	if err != nil {
		return Object{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	for _, p := range parts {
		f, err := os.Open(s.PartPath(u.UploadID, p.Number))
		if err != nil {
			tmp.Close()
			return Object{}, ErrUploadNotFound
		}
		src := f
		if u.SSE == "AES256-C" {
			encKey, macKey := sseCCustomerKeys(customerKey)
			plain, derr := s.decryptFileWithKeys(f, encKey, macKey)
			_ = f.Close()
			if derr != nil {
				tmp.Close()
				return Object{}, derr
			}
			src = plain
		}
		_, err = io.Copy(tmp, src)
		src.Close()
		if err != nil {
			tmp.Close()
			return Object{}, err
		}
	}
	if err := tmp.Close(); err != nil {
		return Object{}, err
	}
	meta := Object{
		Key:           u.Key,
		Size:          sumParts(parts),
		ETag:          etag,
		ModTime:       time.Now().UTC(),
		ContentType:   u.ContentType,
		StorageClass:  u.StorageClass,
		Headers:       u.Headers,
		UserMeta:      u.UserMeta,
		RetentionMode: u.RetentionMode,
		RetainUntil:   u.RetainUntil,
		LegalHold:     u.LegalHold,
		SSE:           u.SSE,
		SSEKeyID:      u.SSEKeyID,
		CustomerKey:   customerKey,
		Tags:          u.Tags,
	}
	if meta.ContentType == "" {
		meta.ContentType = "application/octet-stream"
	}
	if err := s.SaveObjectFile(u.Bucket, meta, tmpName); err != nil {
		return Object{}, err
	}
	_ = s.AbortUpload(u.UploadID)
	return meta, nil
}

func sumParts(parts []Part) int64 {
	var n int64
	for _, p := range parts {
		n += p.Size
	}
	return n
}

// ---------------------------------------------------------------- keys
