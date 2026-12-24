package store

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	goerrors "errors"
)

var (
	ErrInvalidReplication = goerrors.New("invalid replication configuration")
	replicationMu         sync.Mutex
)

// validateReplicationTarget normalises and validates one replication target.
func (s *Store) validateReplicationTarget(name string, cfg *ReplicationConfig) error {
	if cfg == nil || strings.TrimSpace(cfg.TargetBucket) == "" {
		return fmt.Errorf("%w: target bucket is required", ErrInvalidReplication)
	}
	cfg.TargetBucket = strings.TrimSpace(cfg.TargetBucket)
	cfg.Endpoint = strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if cfg.Endpoint != "" {
		if !strings.HasPrefix(cfg.Endpoint, "http://") && !strings.HasPrefix(cfg.Endpoint, "https://") {
			return fmt.Errorf("%w: endpoint must start with http:// or https://", ErrInvalidReplication)
		}
		if strings.TrimSpace(cfg.AccessKey) == "" || strings.TrimSpace(cfg.SecretKey) == "" {
			return fmt.Errorf("%w: remote endpoint requires accessKey and secretKey", ErrInvalidReplication)
		}
		if cfg.Region == "" {
			cfg.Region = "us-east-1"
		}
	} else {
		if cfg.TargetBucket == name {
			return fmt.Errorf("%w: target bucket must differ from source", ErrInvalidReplication)
		}
		if _, err := s.GetBucket(cfg.TargetBucket); err != nil {
			return fmt.Errorf("%w: target bucket not found", ErrInvalidReplication)
		}
	}
	cfg.Prefix = strings.TrimPrefix(cfg.Prefix, "/")
	return nil
}

// SetBucketReplication configures single-rule cross-bucket replication.
func (s *Store) SetBucketReplication(name string, cfg *ReplicationConfig) (Bucket, error) {
	if cfg == nil {
		return s.updateBucket(name, func(b *Bucket) {
			b.Replication = nil
			b.ReplicationTargets = nil
		})
	}
	if strings.TrimSpace(cfg.TargetBucket) == "" {
		return Bucket{}, fmt.Errorf("%w: target bucket is required", ErrInvalidReplication)
	}
	if err := s.validateReplicationTarget(name, cfg); err != nil {
		return Bucket{}, err
	}
	cp := *cfg
	return s.updateBucket(name, func(b *Bucket) {
		b.Replication = &cp
		b.ReplicationTargets = nil
	})
}

// SetBucketReplicationTargets replaces the replication configuration with a
// list of targets. Passing an empty slice clears replication.
func (s *Store) SetBucketReplicationTargets(name string, targets []ReplicationConfig) (Bucket, error) {
	if len(targets) == 0 {
		return s.updateBucket(name, func(b *Bucket) {
			b.Replication = nil
			b.ReplicationTargets = nil
		})
	}
	cleaned := make([]ReplicationConfig, 0, len(targets))
	seen := map[string]bool{}
	for i := range targets {
		cfg := targets[i]
		if err := s.validateReplicationTarget(name, &cfg); err != nil {
			return Bucket{}, err
		}
		key := cfg.TargetBucket + "|" + cfg.Prefix + "|" + cfg.Endpoint
		if seen[key] {
			continue
		}
		seen[key] = true
		cleaned = append(cleaned, cfg)
	}
	return s.updateBucket(name, func(b *Bucket) {
		b.Replication = &cleaned[0]
		if len(cleaned) > 1 {
			b.ReplicationTargets = cleaned[1:]
		} else {
			b.ReplicationTargets = nil
		}
	})
}

// replicationTargets returns every enabled replication target of a bucket.
func replicationTargets(b Bucket) []ReplicationConfig {
	var out []ReplicationConfig
	if b.Replication != nil {
		out = append(out, *b.Replication)
	}
	out = append(out, b.ReplicationTargets...)
	return out
}

// ReplicateObject copies an object (current version) from a source bucket to
// its configured replication target, preserving metadata and tags. SSE content
// is transparently decrypted and re-encrypted under the target bucket key.
func (s *Store) ReplicateObject(bucket, key string) error {
	err := s.replicateObjectNow(bucket, key)
	if shouldQueueReplicationErr(err) {
		s.enqueueReplication(bucket, key, http.MethodPut, err)
	}
	return err
}

func (s *Store) replicateObjectNow(bucket, key string) error {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return err
	}
	var targets []ReplicationConfig
	for _, t := range replicationTargets(b) {
		if !t.Enabled {
			continue
		}
		if t.Prefix != "" && !strings.HasPrefix(key, t.Prefix) {
			continue
		}
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		return nil
	}
	if src, gerr := s.GetObject(bucket, key); gerr == nil && src.SSE == "AES256-C" {
		// SSE-C objects cannot be decrypted server-side for replication; the
		// customer key exists only in the request that wrote the object.
		return nil
	}
	f, meta, err := s.OpenObject(bucket, key)
	if err != nil {
		return err
	}
	defer f.Close()
	tmp, err := s.TempFile()
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := md5.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), f)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	nm := meta
	nm.Key = key
	nm.VersionID = ""
	nm.DeleteMarker = false
	nm.Size = n
	nm.ETag = hex.EncodeToString(h.Sum(nil))
	nm.ModTime = time.Now().UTC()
	nm.RetentionMode = ""
	nm.RetainUntil = nil
	nm.LegalHold = false
	nm.WrappedKey = nil
	nm.Erasure = false
	nm.ErasureScheme = ""
	nm.ErasureID = ""
	nm.ErasureK, nm.ErasureM, nm.ErasureShardSize = 0, 0, 0
	nm.ErasureEncSize = 0
	var firstErr error
	var payload []byte
	for _, cfg := range targets {
		cfg := cfg
		var terr error
		if cfg.Endpoint != "" {
			if payload == nil {
				payload, terr = os.ReadFile(tmpName)
				if terr != nil {
					return terr
				}
			}
			rm := nm
			rm.SSE = ""
			rm.SSEKeyID = ""
			terr = replicateRemote(&cfg, http.MethodPut, key, rm, payload)
		} else {
			// SaveObjectFile consumes its source file, so give every target
			// its own copy of the staged plaintext.
			copyName, cerr := s.cloneReplicationTemp(tmpName)
			if cerr != nil {
				terr = cerr
			} else {
				terr = s.SaveObjectFile(cfg.TargetBucket, nm, copyName)
				_ = os.Remove(copyName)
			}
		}
		if terr != nil && firstErr == nil {
			firstErr = terr
		}
	}
	return firstErr
}

// cloneReplicationTemp copies a staged plaintext file to a fresh temp file.
func (s *Store) cloneReplicationTemp(src string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	tf, err := s.TempFile()
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(tf, in); err != nil {
		tf.Close()
		_ = os.Remove(tf.Name())
		return "", err
	}
	if err := tf.Close(); err != nil {
		_ = os.Remove(tf.Name())
		return "", err
	}
	return tf.Name(), nil
}

// replicateRemote pushes one object or delete to a remote S3 endpoint using
// SigV4. It is intentionally synchronous per request and best-effort at the
// caller (the S3 handler logs failures without failing the source write).
func replicateRemote(cfg *ReplicationConfig, method, key string, meta Object, payload []byte) error {
	if cfg.Prefix != "" && !strings.HasPrefix(key, cfg.Prefix) {
		return nil
	}
	u := strings.TrimRight(cfg.Endpoint, "/") + "/" + url.PathEscape(cfg.TargetBucket) + "/" + escapeKeyPath(key)
	var body io.Reader
	if method == http.MethodPut {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return err
	}
	if method == http.MethodPut {
		req.Header.Set("Content-Type", meta.ContentType)
		for k, v := range meta.UserMeta {
			req.Header.Set("x-amz-meta-"+k, v)
		}
	}
	payloadHash := sha256.Sum256(payload)
	if method != http.MethodPut {
		payloadHash = sha256.Sum256(nil)
	}
	signRemoteRequest(req, cfg.AccessKey, cfg.SecretKey, cfg.Region, hex.EncodeToString(payloadHash[:]))
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("remote replication %s %s returned HTTP %d", method, key, resp.StatusCode)
	}
	return nil
}

func escapeKeyPath(key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// signRemoteRequest adds AWS Signature Version 4 headers for the S3 service.
func signRemoteRequest(req *http.Request, accessKey, secretKey, region, payloadHash string) {
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("Host", req.URL.Host)
	headerNames := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if req.Header.Get("Content-Type") != "" {
		headerNames = []string{"content-type", "host", "x-amz-content-sha256", "x-amz-date"}
	}
	sort.Strings(headerNames)
	var canonicalHeaders strings.Builder
	for _, hn := range headerNames {
		v := req.Header.Get(hn)
		if hn == "host" {
			v = req.URL.Host
		}
		canonicalHeaders.WriteString(hn + ":" + strings.TrimSpace(v) + "\n")
	}
	signedHeaders := strings.Join(headerNames, ";")
	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalQuery := req.URL.Query().Encode()
	canonicalRequest := strings.Join([]string{
		req.Method, canonicalURI, canonicalQuery, canonicalHeaders.String(), signedHeaders, payloadHash,
	}, "\n")
	crHash := sha256.Sum256([]byte(canonicalRequest))
	scope := dateStamp + "/" + region + "/s3/aws4_request"
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(crHash[:]),
	}, "\n")
	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	sig := hmacSHA256(kSigning, stringToSign)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaders, hex.EncodeToString(sig)))
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// ReplicateDelete propagates deletion of the current object to the target
// bucket when DeleteMarkerReplication is enabled.
func (s *Store) ReplicateDelete(bucket, key string) error {
	err := s.replicateDeleteNow(bucket, key)
	if shouldQueueReplicationErr(err) {
		s.enqueueReplication(bucket, key, http.MethodDelete, err)
	}
	return err
}

func (s *Store) replicateDeleteNow(bucket, key string) error {
	b, err := s.GetBucket(bucket)
	if err != nil {
		return err
	}
	var firstErr error
	for _, cfg := range replicationTargets(b) {
		cfg := cfg
		if !cfg.Enabled || !cfg.DeleteMarkerReplication {
			continue
		}
		if cfg.Prefix != "" && !strings.HasPrefix(key, cfg.Prefix) {
			continue
		}
		var terr error
		if cfg.Endpoint != "" {
			terr = replicateRemote(&cfg, http.MethodDelete, key, Object{Key: key}, nil)
		} else if _, derr := s.DeleteObject(cfg.TargetBucket, key); derr != nil && !errors.Is(derr, ErrObjectNotFound) {
			terr = derr
		}
		if terr != nil && firstErr == nil {
			firstErr = terr
		}
	}
	return firstErr
}
