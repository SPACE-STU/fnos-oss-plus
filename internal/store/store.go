package store

import (
	"encoding/json"
	"errors"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	ErrBucketNotFound    = errors.New("bucket not found")
	ErrBucketNotEmpty    = errors.New("bucket not empty")
	ErrObjectNotFound    = errors.New("object not found")
	ErrUploadNotFound    = errors.New("upload not found")
	ErrInvalidBucketName = errors.New("invalid bucket name")
	ErrInvalidKey        = errors.New("invalid object key")
	ErrKeyNotFound       = errors.New("access key not found")
	ErrQuotaExceeded     = errors.New("bucket quota exceeded")
	ErrInvalidQuota      = errors.New("invalid bucket quota")
	ErrInvalidLifecycle  = errors.New("invalid lifecycle days")
)

var bucketNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

var (
	bktBuckets   = []byte("buckets")
	bktObjects   = []byte("objects")
	bktUploads   = []byte("uploads")
	bktParts     = []byte("parts")
	bktKeys      = []byte("keys")
	bktVersions  = []byte("versions")
	bktMeta      = []byte("meta")
	bktIAM       = []byte("iam")
	bktKMS       = []byte("kms")
	bktReplQueue = []byte("replqueue")
)

// Store keeps object metadata in bbolt and object bytes on the filesystem.
// Both live under DataDir so a fnOS "var" volume backup captures everything.
type Store struct {
	db      *bolt.DB
	dataDir string

	rootMu       sync.RWMutex
	allowedRoots []string

	statsMu  sync.Mutex
	statsAt  time.Time
	statsVal Stats

	usageMu sync.Mutex
	usage   map[string]usageEntry
}

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	for _, d := range []string{"objects", "uploads", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dataDir, d), 0o755); err != nil {
			return nil, err
		}
	}
	db, err := bolt.Open(filepath.Join(dataDir, "meta.db"), 0o600, &bolt.Options{Timeout: 10 * time.Second})
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, dataDir: dataDir}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bktBuckets, bktObjects, bktVersions, bktUploads, bktParts, bktKeys, bktMeta, bktIAM, bktKMS, bktReplQueue} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) DataDir() string { return s.dataDir }

// ValidateMetaDB checks that path looks like a metadata database produced by
// this application. Restoring an arbitrary bbolt file (or another app's file)
// would leave the server unable to list buckets, so the required top-level
// buckets are verified before a restore is staged. The file is opened
// read-only and is never modified.
func ValidateMetaDB(path string) error {
	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true, Timeout: 3 * time.Second})
	if err != nil {
		return fmt.Errorf("无法读取元数据库：%w", err)
	}
	defer db.Close()
	return db.View(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bktBuckets, bktObjects, bktKeys, bktMeta} {
			if tx.Bucket(name) == nil {
				return fmt.Errorf("元数据库缺少 %q 表，可能不是本应用的备份", name)
			}
		}
		return nil
	})
}

// WriteSnapshot streams a consistent copy of the metadata database. bbolt
// copies from a read transaction, so a running server can keep writing while
// the backup is produced; copying meta.db as a plain file could capture a page
// in the middle of an update.
func (s *Store) WriteSnapshot(w io.Writer) error {
	return s.db.View(func(tx *bolt.Tx) error {
		_, err := tx.WriteTo(w)
		return err
	})
}

func ValidBucketName(name string) bool {
	return bucketNameRe.MatchString(name) && !strings.Contains(name, "..")
}

func ValidObjectKey(key string) bool {
	if key == "" || len(key) > 1024 || strings.ContainsRune(key, 0) || strings.HasSuffix(key, "/") {
		return false
	}
	// Object keys follow the documented rule: no empty, '.' or '..' segments.
	// File-bound buckets enforce this on disk; the internal blob layout must
	// reject the same keys so both bucket types behave identically.
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func objKey(bucket, key string) []byte {
	return []byte(bucket + "\x00" + key)
}

func decode[T any](raw []byte) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, errors.New("empty record")
	}
	err := json.Unmarshal(raw, &v)
	return v, err
}

// ---------------------------------------------------------------- buckets

type usageEntry struct {
	at      time.Time
	objects int64
	size    int64
}
