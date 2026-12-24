package store

import (
	"encoding/json"
	bolt "go.etcd.io/bbolt"
)

func (s *Store) Settings() (Settings, error) {
	out := DefaultSettings()
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktMeta).Get([]byte("settings"))
		if raw == nil {
			return nil
		}
		return json.Unmarshal(raw, &out)
	})
	return out, err
}

func (s *Store) SaveSettings(v Settings) error {
	raw, _ := json.Marshal(v)
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktMeta).Put([]byte("settings"), raw)
	})
}

// ---------------------------------------------------------------- stats
