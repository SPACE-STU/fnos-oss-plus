package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	bolt "go.etcd.io/bbolt"
)

// ReplicationJob is a durable retry record for a failed replication push.
type ReplicationJob struct {
	ID          string    `json:"id"`
	Bucket      string    `json:"bucket"`
	Key         string    `json:"key"`
	Method      string    `json:"method"`
	Attempts    int       `json:"attempts"`
	NextAttempt time.Time `json:"nextAttempt"`
	Created     time.Time `json:"created"`
	Updated     time.Time `json:"updated"`
	LastError   string    `json:"lastError,omitempty"`
}

func replQueueBackoff(attempts int) time.Duration {
	d := time.Duration(1<<min(attempts, 8)) * time.Second
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	return d
}

func shouldQueueReplicationErr(err error) bool {
	if err == nil {
		return false
	}
	return !errors.Is(err, ErrObjectNotFound) && !errors.Is(err, ErrBucketNotFound) && !errors.Is(err, ErrInvalidReplication)
}

// enqueueReplication records (or refreshes) a failed replication job. Duplicate
// pending jobs for the same bucket/key/method are coalesced into one entry.
func (s *Store) enqueueReplication(bucket, key, method string, cause error) {
	now := time.Now().UTC()
	_ = s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktReplQueue)
		if b == nil {
			return nil
		}
		existingID := ""
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var j ReplicationJob
			if json.Unmarshal(v, &j) == nil && j.Bucket == bucket && j.Key == key && j.Method == method {
				existingID = j.ID
				break
			}
		}
		if existingID == "" {
			existingID = fmt.Sprintf("job-%020d", now.UnixNano())
		}
		j := ReplicationJob{ID: existingID, Bucket: bucket, Key: key, Method: method, Attempts: 1, NextAttempt: now.Add(replQueueBackoff(1)), Created: now, Updated: now, LastError: cause.Error()}
		raw, err := json.Marshal(j)
		if err != nil {
			return err
		}
		return b.Put([]byte(existingID), raw)
	})
}

// ListReplicationJobs returns pending replication retry jobs ordered by next attempt.
func (s *Store) ListReplicationJobs() ([]ReplicationJob, error) {
	out := []ReplicationJob{}
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktReplQueue)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var j ReplicationJob
			if json.Unmarshal(v, &j) == nil {
				out = append(out, j)
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].NextAttempt.Before(out[j].NextAttempt) })
	return out, err
}

// RetryReplicationJobs makes every pending job immediately due.
func (s *Store) RetryReplicationJobs() (int, error) {
	now := time.Now().UTC()
	n := 0
	err := s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktReplQueue)
		if b == nil {
			return nil
		}
		n = 0
		return b.ForEach(func(k, v []byte) error {
			var j ReplicationJob
			if json.Unmarshal(v, &j) != nil {
				return nil
			}
			j.NextAttempt = now
			j.Updated = now
			raw, _ := json.Marshal(j)
			n++
			return b.Put(k, raw)
		})
	})
	return n, err
}

// ProcessReplicationQueue retries due replication jobs. Failed jobs are
// rescheduled with exponential backoff (capped at 5 minutes) and keep their
// last error for operator visibility.
func (s *Store) ProcessReplicationQueue(now time.Time, max int) (ok, failed int, err error) {
	if max <= 0 {
		max = 50
	}
	jobs, err := s.ListReplicationJobs()
	if err != nil {
		return 0, 0, err
	}
	for _, j := range jobs {
		if len(jobs) == 0 || max <= 0 {
			break
		}
		if j.NextAttempt.After(now) {
			continue
		}
		max--
		var rerr error
		if j.Method == http.MethodDelete {
			rerr = s.replicateDeleteNow(j.Bucket, j.Key)
		} else {
			rerr = s.replicateObjectNow(j.Bucket, j.Key)
		}
		if rerr == nil || !shouldQueueReplicationErr(rerr) {
			_ = s.db.Update(func(tx *bolt.Tx) error {
				if b := tx.Bucket(bktReplQueue); b != nil {
					return b.Delete([]byte(j.ID))
				}
				return nil
			})
			ok++
			continue
		}
		failed++
		j.Attempts++
		j.LastError = rerr.Error()
		j.Updated = now
		j.NextAttempt = now.Add(replQueueBackoff(j.Attempts))
		_ = s.db.Update(func(tx *bolt.Tx) error {
			b := tx.Bucket(bktReplQueue)
			if b == nil {
				return nil
			}
			raw, _ := json.Marshal(j)
			return b.Put([]byte(j.ID), raw)
		})
	}
	return ok, failed, nil
}
