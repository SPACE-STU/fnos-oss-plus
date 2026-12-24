package store

import (
	bolt "go.etcd.io/bbolt"
	"time"
)

func (s *Store) Stats() (Stats, error) {
	s.statsMu.Lock()
	defer s.statsMu.Unlock()
	if time.Since(s.statsAt) < 3*time.Second {
		return s.statsVal, nil
	}
	var st Stats
	buckets, err := s.ListBuckets()
	if err != nil {
		return st, err
	}
	st.Buckets = len(buckets)
	_ = s.db.View(func(tx *bolt.Tx) error {
		st.Uploads = tx.Bucket(bktUploads).Stats().KeyN
		return nil
	})
	for _, b := range buckets {
		objects, size := s.BucketUsage(b.Name)
		st.Objects += objects
		st.Size += size
	}
	free, total := diskUsage(s.dataDir)
	st.StorageFree, st.StorageTotal = free, total
	s.statsVal = st
	s.statsAt = time.Now()
	return st, nil
}

func (s *Store) invalidateStats() {
	s.statsMu.Lock()
	s.statsAt = time.Time{}
	s.statsMu.Unlock()

	s.usageMu.Lock()
	s.usage = nil
	s.usageMu.Unlock()
}
