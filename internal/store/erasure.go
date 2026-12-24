package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	bolt "go.etcd.io/bbolt"
)

// erasureShardPaths returns the three shard files for a blob path. Layout is
// a simple 2+1 XOR stripe: data shards e0 (first half) and e1 (second half),
// parity ep = e0 XOR e1 (padded to the longer shard).
func erasureShardPaths(base string) [3]string {
	return [3]string{base + ".e0", base + ".e1", base + ".ep"}
}

func writeFile0600(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// encodeErasureShards computes and stores e0/e1/ep next to base.
func encodeErasureShards(base string) error {
	data, err := os.ReadFile(base)
	if err != nil {
		return err
	}
	n0 := (len(data) + 1) / 2
	d0 := data[:n0]
	d1 := data[n0:]
	maxLen := len(d0)
	if len(d1) > maxLen {
		maxLen = len(d1)
	}
	parity := make([]byte, maxLen)
	for i := 0; i < maxLen; i++ {
		var a, b byte
		if i < len(d0) {
			a = d0[i]
		}
		if i < len(d1) {
			b = d1[i]
		}
		parity[i] = a ^ b
	}
	paths := erasureShardPaths(base)
	if err := writeFile0600(paths[0], d0); err != nil {
		return err
	}
	if err := writeFile0600(paths[1], d1); err != nil {
		return err
	}
	return writeFile0600(paths[2], parity)
}

// readErasureShards reconstructs the original bytes from any two of the three
// shards. size is the original blob size (encrypted payload size).
func readErasureShards(base string, size int64) ([]byte, error) {
	paths := erasureShardPaths(base)
	n0 := (size + 1) / 2
	n1 := size - n0
	read := func(p string) ([]byte, bool) {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, false
		}
		return b, true
	}
	d0, ok0 := read(paths[0])
	d1, ok1 := read(paths[1])
	ep, okp := read(paths[2])
	xor := func(a, b []byte, n int64) []byte {
		out := make([]byte, n)
		for i := int64(0); i < n; i++ {
			var x, y byte
			if i < int64(len(a)) {
				x = a[i]
			}
			if i < int64(len(b)) {
				y = b[i]
			}
			out[i] = x ^ y
		}
		return out
	}
	if !ok0 && ok1 && okp {
		d0, ok0 = xor(ep, d1, n0), true
	}
	if !ok1 && ok0 && okp {
		d1, ok1 = xor(ep, d0, n1), true
	}
	if !okp && ok0 && ok1 {
		// Parity is not needed to reconstruct original data; rebuild it later.
		okp = true
	}
	if !ok0 || !ok1 {
		return nil, errors.New("erasure shards unavailable")
	}
	if int64(len(d0)) > n0 {
		d0 = d0[:n0]
	}
	if int64(len(d1)) > n1 {
		d1 = d1[:n1]
	}
	out := make([]byte, 0, n0+n1)
	out = append(out, d0...)
	out = append(out, d1...)
	if okp {
		// no-op: keep lint quiet
	}
	_ = ep
	return out, nil
}

// healErasureBlob repairs a single blob path: rebuilds a missing primary blob
// from shards, or regenerates missing shards from the primary blob.
func healErasureBlob(base string, size int64) (bool, error) {
	_, err := os.Stat(base)
	missingPrimary := os.IsNotExist(err)
	if missingPrimary {
		data, rerr := readErasureShards(base, size)
		if rerr != nil {
			return false, rerr
		}
		if werr := writeFile0600(base, data); werr != nil {
			return false, werr
		}
		_ = encodeErasureShards(base)
		return true, nil
	}
	if err != nil {
		return false, err
	}
	paths := erasureShardPaths(base)
	need := false
	for _, p := range paths {
		if _, serr := os.Stat(p); serr != nil {
			need = true
		}
	}
	if need {
		if err := encodeErasureShards(base); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// HealErasure scans all erasure-protected objects (current and versioned) and
// repairs missing blobs or shards. It returns the number of repaired entries.
func (s *Store) HealErasure() (int, error) {
	repaired := 0
	buckets, err := s.ListBuckets()
	if err != nil {
		return 0, err
	}
	for _, b := range buckets {
		if b.RootPath != "" {
			continue
		}
		var objects []Object
		var keys [][]byte
		_ = s.db.View(func(tx *bolt.Tx) error {
			if b.Versioning != "" {
				_ = tx.Bucket(bktVersions).ForEach(func(k, v []byte) error {
					if len(k) < len(b.Name)+2 || string(k[:len(b.Name)]) != b.Name {
						return nil
					}
					var o Object
					if json.Unmarshal(v, &o) == nil && !o.DeleteMarker && o.Erasure {
						objects = append(objects, o)
						keys = append(keys, append([]byte(nil), k...))
					}
					return nil
				})
			} else {
				_ = tx.Bucket(bktObjects).ForEach(func(k, v []byte) error {
					if len(k) < len(b.Name)+2 || string(k[:len(b.Name)]) != b.Name {
						return nil
					}
					var o Object
					if json.Unmarshal(v, &o) == nil && o.Erasure {
						objects = append(objects, o)
					}
					return nil
				})
			}
			return nil
		})
		for _, o := range objects {
			base := s.blobVersionPath(b.Name, o.Key, o.VersionID)
			if o.ErasureScheme == erasureSchemeRS {
				if fixed, herr := s.healRSBlob(base, o); herr == nil && fixed {
					repaired++
				}
				continue
			}
			fixed, herr := healErasureBlob(base, o.Size)
			if herr != nil {
				continue
			}
			if fixed {
				repaired++
			}
		}
	}
	return repaired, nil
}
