package store

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	ErrKMSKeyNotFound = errors.New("kms key not found")
	ErrKMSKeyDisabled = errors.New("kms key disabled")
	ErrKMSKeyExists   = errors.New("kms key exists")
)

// KMSKey is a local customer master key handle. The actual encryption key is
// derived from the store master key and this key's ID, so metadata backups plus
// meta.db's encryption master are sufficient to decrypt (single-node model).
type KMSKey struct {
	ID          string    `json:"id"`
	Description string    `json:"description,omitempty"`
	Created     time.Time `json:"created"`
	Enabled     bool      `json:"enabled"`
}

func (s *Store) EnsureDefaultKMSKey() (KMSKey, error) {
	if k, err := s.GetKMSKey("default"); err == nil {
		return k, nil
	}
	return s.CreateKMSKey("default", "default master key")
}

func (s *Store) CreateKMSKey(id, description string) (KMSKey, error) {
	if id == "" {
		id = "key-" + strings.ToLower(randomID(8))
	}
	if !validIAMName(id) {
		return KMSKey{}, ErrIAMInvalid
	}
	if _, err := s.GetKMSKey(id); err == nil {
		return KMSKey{}, ErrKMSKeyExists
	}
	k := KMSKey{ID: id, Description: description, Created: time.Now().UTC(), Enabled: true}
	raw, _ := json.Marshal(k)
	err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktKMS).Put([]byte(id), raw)
	})
	return k, err
}

func (s *Store) GetKMSKey(id string) (KMSKey, error) {
	var k KMSKey
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktKMS).Get([]byte(id))
		if raw == nil {
			return ErrKMSKeyNotFound
		}
		return json.Unmarshal(raw, &k)
	})
	return k, err
}

func (s *Store) ListKMSKeys() ([]KMSKey, error) {
	var out []KMSKey
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bktKMS).ForEach(func(k, v []byte) error {
			var kk KMSKey
			if json.Unmarshal(v, &kk) == nil {
				out = append(out, kk)
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, err
}

func (s *Store) SetKMSKeyEnabled(id string, enabled bool) (KMSKey, error) {
	var k KMSKey
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktKMS)
		raw := b.Get([]byte(id))
		if raw == nil {
			return ErrKMSKeyNotFound
		}
		if err := json.Unmarshal(raw, &k); err != nil {
			return err
		}
		k.Enabled = enabled
		out, _ := json.Marshal(k)
		return b.Put([]byte(id), out)
	})
	return k, err
}

func (s *Store) DeleteKMSKey(id string) error {
	if id == "default" {
		return ErrKMSKeyDisabled
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktKMS)
		if b.Get([]byte(id)) == nil {
			return ErrKMSKeyNotFound
		}
		return b.Delete([]byte(id))
	})
}
