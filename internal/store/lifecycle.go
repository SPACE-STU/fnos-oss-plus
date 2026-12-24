package store

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// ErrInvalidLifecycleRule indicates a malformed lifecycle rule definition.
var ErrInvalidLifecycleRule = errors.New("invalid lifecycle rule")

// SetBucketLifecycleRules replaces the bucket's rule list. Passing an empty
// slice clears all custom rules.
func (s *Store) SetBucketLifecycleRules(name string, rules []LifecycleRule) (Bucket, error) {
	if len(rules) > 100 {
		return Bucket{}, fmt.Errorf("%w: too many rules (max 100)", ErrInvalidLifecycleRule)
	}
	seen := map[string]bool{}
	clean := make([]LifecycleRule, 0, len(rules))
	for i, r := range rules {
		r.ID = strings.TrimSpace(r.ID)
		if r.ID == "" {
			r.ID = fmt.Sprintf("rule-%d", i+1)
		}
		if seen[r.ID] {
			return Bucket{}, fmt.Errorf("%w: duplicate rule id %q", ErrInvalidLifecycleRule, r.ID)
		}
		seen[r.ID] = true
		if r.ExpirationDays <= 0 && r.NoncurrentVersionExpirationDays <= 0 {
			return Bucket{}, fmt.Errorf("%w: rule %q needs expirationDays or noncurrentVersionExpirationDays", ErrInvalidLifecycleRule, r.ID)
		}
		if r.ExpirationDays < 0 || r.ExpirationDays > 36500 || r.NoncurrentVersionExpirationDays < 0 || r.NoncurrentVersionExpirationDays > 36500 {
			return Bucket{}, fmt.Errorf("%w: rule %q days out of range 1..36500", ErrInvalidLifecycleRule, r.ID)
		}
		if len(r.Tags) > 10 {
			return Bucket{}, fmt.Errorf("%w: rule %q has too many tags (max 10)", ErrInvalidLifecycleRule, r.ID)
		}
		for k, v := range r.Tags {
			if strings.TrimSpace(k) == "" || v == "" {
				return Bucket{}, fmt.Errorf("%w: rule %q has an empty tag key/value", ErrInvalidLifecycleRule, r.ID)
			}
		}
		if r.Tags != nil {
			tags := make(map[string]string, len(r.Tags))
			for k, v := range r.Tags {
				tags[k] = v
			}
			r.Tags = tags
		}
		clean = append(clean, r)
	}
	return s.updateBucket(name, func(b *Bucket) {
		b.LifecycleRules = clean
	})
}

func lifecycleRuleMatches(o Object, r LifecycleRule) bool {
	if r.Prefix != "" && !strings.HasPrefix(o.Key, r.Prefix) {
		return false
	}
	for k, v := range r.Tags {
		if o.Tags == nil || o.Tags[k] != v {
			return false
		}
	}
	return true
}

func (s *Store) effectiveLifecycleRules(b Bucket) []LifecycleRule {
	out := make([]LifecycleRule, 0, len(b.LifecycleRules)+1)
	if b.LifecycleDays > 0 {
		out = append(out, LifecycleRule{ID: "legacy-lifecycle-days", ExpirationDays: b.LifecycleDays, Enabled: true})
	}
	for _, r := range b.LifecycleRules {
		if r.Enabled && (r.ExpirationDays > 0 || r.NoncurrentVersionExpirationDays > 0) {
			out = append(out, r)
		}
	}
	return out
}

// sweepBucketLifecycle applies prefix/tag expiry and noncurrent version
// expiration for one bucket and returns the number of removed objects/versions.
func (s *Store) sweepBucketLifecycle(b Bucket, now time.Time) (int, error) {
	rules := s.effectiveLifecycleRules(b)
	if len(rules) == 0 {
		return 0, nil
	}
	total := 0
	if b.RootPath == "" && b.Versioning != "" {
		// Versioned bucket: read the latest pointer per key first.
		latest := map[string]string{}
		_ = s.db.View(func(tx *bolt.Tx) error {
			prefix := []byte(b.Name + "\x00")
			c := tx.Bucket(bktObjects).Cursor()
			for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, v = c.Next() {
				o, err := decode[Object](v)
				if err == nil {
					latest[o.Key] = o.VersionID
				}
			}
			return nil
		})
		var candidates []Object
		prefix := []byte(b.Name + "\x00")
		err := s.db.View(func(tx *bolt.Tx) error {
			c := tx.Bucket(bktVersions).Cursor()
			for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, v = c.Next() {
				o, derr := decode[Object](v)
				if derr == nil {
					candidates = append(candidates, o)
				}
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
		expiredKeys := map[string]bool{}
		for _, o := range candidates {
			isLatest := latest[o.Key] == o.VersionID
			for _, r := range rules {
				if !lifecycleRuleMatches(o, r) {
					continue
				}
				if r.ID == "legacy-lifecycle-days" && r.ExpirationDays > 0 {
					cutoff := now.Add(-time.Duration(r.ExpirationDays) * 24 * time.Hour)
					if o.ModTime.Before(cutoff) && !o.LegalHold && (o.RetainUntil == nil || now.After(*o.RetainUntil)) {
						if _, err := s.DeleteVersion(b.Name, o.Key, o.VersionID, false); err == nil {
							total++
						}
					}
					continue
				}
				if isLatest && !o.DeleteMarker && r.ExpirationDays > 0 {
					cutoff := now.Add(-time.Duration(r.ExpirationDays) * 24 * time.Hour)
					if o.ModTime.Before(cutoff) && !expiredKeys[o.Key] {
						if _, err := s.DeleteObjectForS3(b.Name, o.Key, "", false); err == nil {
							total++
							expiredKeys[o.Key] = true
						}
					}
				}
				if !isLatest && r.NoncurrentVersionExpirationDays > 0 {
					cutoff := now.Add(-time.Duration(r.NoncurrentVersionExpirationDays) * 24 * time.Hour)
					if o.ModTime.Before(cutoff) {
						if o.LegalHold || (o.RetainUntil != nil && now.Before(*o.RetainUntil)) {
							continue
						}
						if _, err := s.DeleteVersion(b.Name, o.Key, o.VersionID, false); err == nil {
							total++
						}
					}
				}
			}
		}
		return total, nil
	}
	// Unversioned or folder-bound bucket: walk pages of current objects.
	after := ""
	for {
		res, err := s.ListObjects(b.Name, "", "", after, 1000)
		if err != nil {
			return total, err
		}
		for _, o := range res.Objects {
			for _, r := range rules {
				if r.ExpirationDays <= 0 || !lifecycleRuleMatches(o, r) {
					continue
				}
				cutoff := now.Add(-time.Duration(r.ExpirationDays) * 24 * time.Hour)
				if o.ModTime.Before(cutoff) {
					if deleted, err := s.DeleteObject(b.Name, o.Key); err == nil && deleted {
						total++
					}
					break
				}
			}
		}
		if !res.IsTruncated || res.NextMarker == "" || res.NextMarker == after {
			break
		}
		after = res.NextMarker
	}
	return total, nil
}

// ParseLifecycleTagQuery is a small helper used by tests and admin tooling.
func ParseLifecycleTagQuery(raw string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.Split(raw, "&") {
		if pair == "" {
			continue
		}
		k, v, ok := strings.Cut(pair, "=")
		if ok && k != "" {
			out[http.CanonicalHeaderKey(k)] = v
		}
	}
	return out
}
