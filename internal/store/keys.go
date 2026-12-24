package store

import (
	"encoding/json"
	bolt "go.etcd.io/bbolt"
	"sort"
	"strings"
	"time"
)

func (s *Store) CreateKey(label string) (APIKey, error) {
	return s.CreateKeyScoped(label, nil, false)
}

// CreateKeyScoped creates a key restricted to the given buckets. An empty bucket
// list keeps the key unrestricted, matching the behaviour before scopes existed.
func (s *Store) CreateKeyScoped(label string, buckets []string, readOnly bool) (APIKey, error) {
	if label == "" {
		label = "default"
	}
	k := APIKey{
		AccessKey: "AKIA" + strings.ToUpper(randomID(8)),
		SecretKey: randomID(20),
		Label:     label,
		Created:   time.Now().UTC(),
		Enabled:   true,
		Buckets:   normalizeBuckets(buckets),
		ReadOnly:  readOnly,
	}
	raw, _ := json.Marshal(k)
	err := s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktKeys).Put([]byte(k.AccessKey), raw)
	})
	return k, err
}

// SetKeyScope replaces the key's bucket scope and read-only flag. An empty bucket
// list removes the restriction and grants every bucket.
func (s *Store) SetKeyScope(access string, buckets []string, readOnly bool) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktKeys)
		raw := b.Get([]byte(access))
		if raw == nil {
			return ErrKeyNotFound
		}
		var k APIKey
		if err := json.Unmarshal(raw, &k); err != nil {
			return err
		}
		k.Buckets = normalizeBuckets(buckets)
		k.ReadOnly = readOnly
		out, err := json.Marshal(k)
		if err != nil {
			return err
		}
		return b.Put([]byte(k.AccessKey), out)
	})
}

func normalizeBuckets(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, b := range in {
		b = strings.TrimSpace(b)
		if b == "" || seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, b)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Store) ListKeys() ([]APIKey, error) {
	var out []APIKey
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bktKeys).ForEach(func(k, v []byte) error {
			key, err := decode[APIKey](v)
			if err == nil {
				out = append(out, key)
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, err
}

func (s *Store) GetKey(access string) (APIKey, error) {
	var k APIKey
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktKeys).Get([]byte(access))
		if raw == nil {
			return ErrKeyNotFound
		}
		var err error
		k, err = decode[APIKey](raw)
		if err == nil && k.ExpiresAt != nil && time.Now().UTC().After(*k.ExpiresAt) {
			return ErrKeyNotFound
		}
		return err
	})
	return k, err
}

func (s *Store) SetKeyEnabled(access string, enabled bool) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		root := tx.Bucket(bktKeys)
		raw := root.Get([]byte(access))
		if raw == nil {
			return ErrKeyNotFound
		}
		k, err := decode[APIKey](raw)
		if err != nil {
			return err
		}
		k.Enabled = enabled
		raw, _ = json.Marshal(k)
		return root.Put([]byte(access), raw)
	})
}

func (s *Store) TouchKey(access string) {
	_ = s.db.Update(func(tx *bolt.Tx) error {
		root := tx.Bucket(bktKeys)
		raw := root.Get([]byte(access))
		if raw == nil {
			return nil
		}
		k, err := decode[APIKey](raw)
		if err != nil {
			return nil
		}
		now := time.Now().UTC()
		k.LastUsed = &now
		raw, _ = json.Marshal(k)
		return root.Put([]byte(access), raw)
	})
}

func (s *Store) DeleteKey(access string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktKeys).Delete([]byte(access))
	})
}

func (s *Store) EnsureDefaultKey() (APIKey, bool, error) {
	keys, err := s.ListKeys()
	if err != nil {
		return APIKey{}, false, err
	}
	if len(keys) > 0 {
		return keys[0], false, nil
	}
	k, err := s.CreateKey("default")
	return k, true, err
}

// ---------------------------------------------------------------- settings
