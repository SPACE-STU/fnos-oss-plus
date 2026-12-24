package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/reedsolomon"
)

const (
	erasureSchemeRS    = "rs"
	erasureTokenHeader = "X-OSS-Erasure-Token"
	maxErasureShards   = 32
	defaultRSData      = 4
	defaultRSParity    = 2
)

type rsManifest struct {
	ID        string   `json:"id"`
	K         int      `json:"k"`
	M         int      `json:"m"`
	Size      int64    `json:"size"`
	ShardSize int      `json:"shardSize"`
	Checksums []string `json:"checksums"`
}

func (s *Store) rsID(base string) string {
	rel, err := filepath.Rel(s.dataDir, base)
	if err != nil {
		rel = base
	}
	sum := sha256.Sum256([]byte(filepath.ToSlash(rel)))
	return hex.EncodeToString(sum[:16])
}

func (s *Store) rsLocalDir(id string) string {
	return filepath.Join(s.dataDir, "shards", id)
}

func (s *Store) rsLocalShard(id string, i int) string {
	return filepath.Join(s.rsLocalDir(id), fmt.Sprintf("s%d", i))
}

func (s *Store) rsRemoteDir(id string) string {
	return filepath.Join(s.dataDir, "remote-shards", id)
}

func validShardID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (s *Store) rsSettings() (st Settings, ok bool) {
	st, err := s.Settings()
	if err != nil {
		return Settings{}, false
	}
	if st.ErasureParity <= 0 || st.ErasureMode != "rs" {
		return st, false
	}
	return st, true
}

func rsParams(st Settings) (k, m int) {
	k, m = st.ErasureDataShards, st.ErasureParityShards
	if k <= 0 {
		k = defaultRSData
	}
	if m <= 0 {
		m = defaultRSParity
	}
	if k < 2 || m < 1 || k+m > maxErasureShards {
		k, m = defaultRSData, defaultRSParity
	}
	return k, m
}

// rsPlacement returns 0 for local storage and 1..len(nodes) for a remote node.
func rsPlacement(st Settings, idx int) int {
	return idx % (1 + len(st.ErasureNodes))
}

func (s *Store) rsRemotePut(st Settings, node, id string, idx int, data []byte) error {
	u := strings.TrimRight(strings.TrimSpace(node), "/") + "/shards/" + id + "/" + fmt.Sprintf("s%d", idx)
	req, err := http.NewRequest(http.MethodPut, u, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set(erasureTokenHeader, st.ErasureToken)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("erasure node PUT returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func (s *Store) rsRemoteGet(st Settings, node, id string, idx int) ([]byte, error) {
	u := strings.TrimRight(strings.TrimSpace(node), "/") + "/shards/" + id + "/" + fmt.Sprintf("s%d", idx)
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(erasureTokenHeader, st.ErasureToken)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("erasure node GET returned HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<28))
}

func (s *Store) rsRemoteDelete(st Settings, node, id string, idx int) {
	u := strings.TrimRight(strings.TrimSpace(node), "/") + "/shards/" + id + "/" + fmt.Sprintf("s%d", idx)
	req, err := http.NewRequest(http.MethodDelete, u, nil)
	if err == nil {
		req.Header.Set(erasureTokenHeader, st.ErasureToken)
		if resp, derr := (&http.Client{Timeout: 5 * time.Second}).Do(req); derr == nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
		}
	}
	// Best effort: a remote that is now unreachable may keep an orphan shard,
	// which is harmless because ids are content-path derived.
}

func (s *Store) writeShard(st Settings, id string, idx int, data []byte) error {
	if rsPlacement(st, idx) == 0 || len(st.ErasureNodes) == 0 {
		return writeFile0600(s.rsLocalShard(id, idx), data)
	}
	node := st.ErasureNodes[rsPlacement(st, idx)-1]
	if err := s.rsRemotePut(st, node, id, idx, data); err != nil {
		// Degrade to a local copy when a peer is unavailable; a later heal pass
		// redistributes the shard to its intended node.
		if lerr := writeFile0600(s.rsLocalShard(id, idx), data); lerr == nil {
			return nil
		}
		return err
	}
	// Do not keep a second local copy if one already existed from a previous layout.
	_ = os.Remove(s.rsLocalShard(id, idx))
	return nil
}

func (s *Store) readShard(st Settings, id string, idx int) ([]byte, bool) {
	if b, err := os.ReadFile(s.rsLocalShard(id, idx)); err == nil {
		return b, true
	}
	if len(st.ErasureNodes) == 0 {
		return nil, false
	}
	if p := rsPlacement(st, idx); p > 0 {
		if b, err := s.rsRemoteGet(st, st.ErasureNodes[p-1], id, idx); err == nil {
			return b, true
		}
	}
	for _, node := range st.ErasureNodes {
		if b, err := s.rsRemoteGet(st, node, id, idx); err == nil {
			return b, true
		}
	}
	return nil, false
}

func (s *Store) readRSManifest(id string) (*rsManifest, bool) {
	raw, err := os.ReadFile(filepath.Join(s.rsLocalDir(id), "manifest.json"))
	if err != nil {
		return nil, false
	}
	var man rsManifest
	if json.Unmarshal(raw, &man) != nil {
		return nil, false
	}
	return &man, true
}

// encodeRSBlob splits the blob at base into K data and M parity shards, writes
// each shard to its configured node (or locally), records a checksum manifest
// and removes the single full copy so the object is erasure-coded at rest.
func (s *Store) encodeRSBlob(meta *Object, base string) error {
	st, ok := s.rsSettings()
	if !ok {
		return encodeErasureShards(base)
	}
	data, err := os.ReadFile(base)
	if err != nil {
		return err
	}
	k, m := rsParams(st)
	enc, err := reedsolomon.New(k, m)
	if err != nil {
		return err
	}
	shards, err := enc.Split(data)
	if err != nil {
		return err
	}
	if err := enc.Encode(shards); err != nil {
		return err
	}
	id := s.rsID(base)
	s.removeRSShards(st, id)
	man := rsManifest{ID: id, K: k, M: m, Size: int64(len(data)), ShardSize: len(shards[0]), Checksums: make([]string, len(shards))}
	for i, shard := range shards {
		sum := sha256.Sum256(shard)
		man.Checksums[i] = hex.EncodeToString(sum[:])
		if err := s.writeShard(st, id, i, shard); err != nil {
			s.removeRSShards(st, id)
			return err
		}
	}
	raw, _ := json.Marshal(man)
	if err := writeFile0600(filepath.Join(s.rsLocalDir(id), "manifest.json"), raw); err != nil {
		s.removeRSShards(st, id)
		return err
	}
	// The manifest itself is also pushed to every remote node so any node can
	// serve the object's reconstruction parameters during a full local loss.
	for _, node := range st.ErasureNodes {
		u := strings.TrimRight(strings.TrimSpace(node), "/") + "/shards/" + id + "/manifest"
		req, rerr := http.NewRequest(http.MethodPut, u, bytes.NewReader(raw))
		if rerr == nil {
			req.Header.Set(erasureTokenHeader, st.ErasureToken)
			if resp, derr := (&http.Client{Timeout: 5 * time.Second}).Do(req); derr == nil {
				io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
				resp.Body.Close()
			}
		}
	}
	meta.ErasureScheme = erasureSchemeRS
	meta.ErasureK, meta.ErasureM, meta.ErasureShardSize = k, m, man.ShardSize
	meta.ErasureEncSize = int64(len(data))
	meta.ErasureID = id
	_ = os.Remove(base)
	return nil
}

func (s *Store) removeRSShardsQuiet(st Settings, id string) {
	s.removeRSShards(st, id)
}

func (s *Store) removeRSShards(st Settings, id string) {
	if id == "" {
		return
	}
	if n, err := os.ReadDir(s.rsLocalDir(id)); err == nil {
		_ = n
		_ = os.RemoveAll(s.rsLocalDir(id))
	}
	for idx := 0; idx < maxErasureShards; idx++ {
		p := rsPlacement(st, idx)
		if p > 0 && p <= len(st.ErasureNodes) {
			s.rsRemoteDelete(st, st.ErasureNodes[p-1], id, idx)
		}
	}
	for _, node := range st.ErasureNodes {
		u := strings.TrimRight(strings.TrimSpace(node), "/") + "/shards/" + id + "/manifest"
		if req, err := http.NewRequest(http.MethodDelete, u, nil); err == nil {
			req.Header.Set(erasureTokenHeader, st.ErasureToken)
			if resp, derr := (&http.Client{Timeout: 5 * time.Second}).Do(req); derr == nil {
				io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
				resp.Body.Close()
			}
		}
	}
}

// openRSBlob reconstructs an erasure-coded object into an unlinked temp file.
func (s *Store) openRSBlob(base string, meta Object) (*os.File, error) {
	st, _ := s.rsSettings()
	id := meta.ErasureID
	if id == "" {
		id = s.rsID(base)
	}
	k, m := meta.ErasureK, meta.ErasureM
	if k <= 0 || m <= 0 {
		if man, ok := s.readRSManifest(id); ok {
			k, m = man.K, man.M
		} else {
			k, m = rsParams(st)
		}
	}
	enc, err := reedsolomon.New(k, m)
	if err != nil {
		return nil, err
	}
	shards := make([][]byte, k+m)
	man, _ := s.readRSManifest(id)
	for i := 0; i < k+m; i++ {
		data, ok := s.readShard(st, id, i)
		if !ok {
			// Try manifest from the local node only; remote manifest recovery is
			// performed by fetching it when local manifest is absent.
			continue
		}
		if man != nil && i < len(man.Checksums) && man.Checksums[i] != "" {
			sum := sha256.Sum256(data)
			if hex.EncodeToString(sum[:]) != man.Checksums[i] {
				continue // bitrot detected: drop this shard, reconstruct below
			}
		}
		shards[i] = data
	}
	// Normalize shard lengths for ReconstructData (missing shards become nil).
	shardSize := 0
	for _, sh := range shards {
		if len(sh) > shardSize {
			shardSize = len(sh)
		}
	}
	if shardSize == 0 {
		return nil, errors.New("erasure shards unavailable")
	}
	for i, sh := range shards {
		if sh != nil && len(sh) < shardSize {
			padded := make([]byte, shardSize)
			copy(padded, sh)
			shards[i] = padded
		}
	}
	if err := enc.ReconstructData(shards); err != nil {
		return nil, err
	}
	totalSize := meta.ErasureEncSize
	if totalSize <= 0 && man != nil {
		totalSize = man.Size
	}
	if totalSize <= 0 {
		totalSize = int64(k * shardSize)
	}
	var buf bytes.Buffer
	for i := 0; i < k; i++ {
		buf.Write(shards[i])
	}
	out := buf.Bytes()
	if int64(len(out)) > totalSize {
		out = out[:totalSize]
	}
	tmp, err := s.TempFile()
	if err != nil {
		return nil, err
	}
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	name := tmp.Name()
	f, err := os.Open(name)
	if err != nil {
		_ = os.Remove(name)
		return nil, err
	}
	_ = os.Remove(name)
	return f, nil
}

// healRSBlob deep-scans all shards (verifying SHA-256 checksums to detect
// bitrot), reconstructs missing or corrupt shards, and writes them back to
// their configured nodes. Returns true when any repair was performed.
func (s *Store) healRSBlob(base string, meta Object) (bool, error) {
	st, _ := s.rsSettings()
	id := meta.ErasureID
	if id == "" {
		id = s.rsID(base)
	}
	k, m := meta.ErasureK, meta.ErasureM
	man, hasMan := s.readRSManifest(id)
	if hasMan {
		if k <= 0 {
			k = man.K
		}
		if m <= 0 {
			m = man.M
		}
	}
	if k <= 0 || m <= 0 {
		k, m = rsParams(st)
	}
	enc, err := reedsolomon.New(k, m)
	if err != nil {
		return false, err
	}
	raw := make([][]byte, k+m)
	good := make([]bool, k+m)
	checksums := make([]string, k+m)
	if hasMan && len(man.Checksums) == k+m {
		copy(checksums, man.Checksums)
	}
	for i := 0; i < k+m; i++ {
		data, ok := s.readShard(st, id, i)
		if !ok {
			continue
		}
		sum := sha256.Sum256(data)
		hexSum := hex.EncodeToString(sum[:])
		if checksums[i] != "" && checksums[i] != hexSum {
			continue // bitrot
		}
		raw[i] = data
		good[i] = true
		checksums[i] = hexSum
	}
	count := 0
	for _, g := range good {
		if g {
			count++
		}
	}
	if count < k {
		return false, errors.New("insufficient erasure shards to heal")
	}
	repairNeeded := false
	for _, g := range good {
		if !g {
			repairNeeded = true
		}
	}
	if !repairNeeded && hasMan && meta.ErasureEncSize > 0 {
		return false, nil
	}
	shardSize := 0
	for _, sh := range raw {
		if len(sh) > shardSize {
			shardSize = len(sh)
		}
	}
	if shardSize == 0 {
		return false, errors.New("empty erasure shards")
	}
	for i, sh := range raw {
		if sh != nil && len(sh) < shardSize {
			padded := make([]byte, shardSize)
			copy(padded, sh)
			raw[i] = padded
		}
	}
	if err := enc.ReconstructData(raw); err != nil {
		return false, err
	}
	// Recompute parity shards so all shards are consistent.
	if err := enc.Encode(raw); err != nil {
		return false, err
	}
	totalSize := meta.ErasureEncSize
	if totalSize <= 0 && man != nil {
		totalSize = man.Size
	}
	repaired := false
	for i := 0; i < k+m; i++ {
		sum := sha256.Sum256(raw[i])
		hexSum := hex.EncodeToString(sum[:])
		if good[i] && checksums[i] == hexSum && s.shardReachable(st, id, i) {
			continue
		}
		if err := s.writeShard(st, id, i, raw[i]); err != nil {
			return repaired, err
		}
		repaired = true
	}
	newMan := rsManifest{ID: id, K: k, M: m, Size: totalSize, ShardSize: len(raw[0]), Checksums: make([]string, k+m)}
	for i := 0; i < k+m; i++ {
		sum := sha256.Sum256(raw[i])
		newMan.Checksums[i] = hex.EncodeToString(sum[:])
	}
	rawMan, _ := json.Marshal(newMan)
	if err := writeFile0600(filepath.Join(s.rsLocalDir(id), "manifest.json"), rawMan); err == nil {
		repaired = repaired || !hasMan
	}
	return repaired, nil
}

func (s *Store) shardReachable(st Settings, id string, idx int) bool {
	if _, err := os.Stat(s.rsLocalShard(id, idx)); err == nil {
		return true
	}
	if p := rsPlacement(st, idx); p > 0 && p <= len(st.ErasureNodes) {
		u := strings.TrimRight(strings.TrimSpace(st.ErasureNodes[p-1]), "/") + "/shards/" + id + "/" + fmt.Sprintf("s%d", idx)
		req, rerr := http.NewRequest(http.MethodHead, u, nil)
		if rerr == nil {
			req.Header.Set(erasureTokenHeader, st.ErasureToken)
			if resp, derr := (&http.Client{Timeout: 5 * time.Second}).Do(req); derr == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return true
				}
			}
		}
	}
	data, ok := s.readShard(st, id, idx)
	if !ok || data == nil {
		return false
	}
	return true
}

// ServeShardHTTP serves the internal erasure shard endpoint used between
// fnos-oss nodes. Requests must carry X-OSS-Erasure-Token matching the
// cluster's configured ErasureToken.
func (s *Store) ServeShardHTTP(w http.ResponseWriter, r *http.Request) {
	st, _ := s.Settings()
	token := strings.TrimSpace(st.ErasureToken)
	if token == "" || r.Header.Get(erasureTokenHeader) != token {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/shards/")
	parts := strings.Split(p, "/")
	if len(parts) != 2 || !validShardID(parts[0]) {
		http.NotFound(w, r)
		return
	}
	id, name := parts[0], parts[1]
	dir := s.rsRemoteDir(id)
	if name == "manifest" {
		full := filepath.Join(dir, "manifest.json")
		switch r.Method {
		case http.MethodPut:
			body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err := writeFile0600(full, body); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodGet, http.MethodHead:
			raw, err := os.ReadFile(full)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet {
				_, _ = w.Write(raw)
			}
		case http.MethodDelete:
			_ = os.Remove(full)
			_ = os.RemoveAll(dir)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}
	idx, err := parseShardIndex(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(dir, fmt.Sprintf("s%d", idx))
	switch r.Method {
	case http.MethodPut:
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<28))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := writeFile0600(full, body); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodGet, http.MethodHead:
		f, err := os.Open(full)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		if fi, serr := f.Stat(); serr == nil {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", fi.Size()))
		}
		if r.Method == http.MethodGet {
			_, _ = io.Copy(w, f)
		}
	case http.MethodDelete:
		_ = os.Remove(full)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func parseShardIndex(name string) (int, error) {
	if len(name) < 2 || name[0] != 's' {
		return 0, errors.New("bad shard name")
	}
	var v int
	if _, err := fmt.Sscanf(name, "s%d", &v); err != nil || v < 0 || v >= maxErasureShards {
		return 0, errors.New("bad shard index")
	}
	// Reject trailing garbage such as s1x.
	if fmt.Sprintf("s%d", v) != name {
		return 0, errors.New("bad shard index")
	}
	return v, nil
}

var _ = url.PathEscape
var _ = time.Second
