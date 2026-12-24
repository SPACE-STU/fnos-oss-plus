package s3

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"fnososs/internal/store"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func (s *Server) handleCreateUpload(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	if !store.ValidObjectKey(key) {
		return errInvalidArgument.withMessage("Invalid object key.")
	}
	b, berr := s.Store.GetBucket(bucket)
	if berr != nil {
		return errNoSuchBucket
	}
	lockMode, lockUntil, legalHold, lerr := parseObjectLockHeaders(r)
	if lerr != nil {
		return lerr
	}
	if (lockMode != "" || lockUntil != nil || legalHold) && !b.ObjectLockEnabled {
		return errObjectLockDisabled
	}
	meta := objectFromRequest(r, key)
	ck, ckmd5, cerr := customerKeyFromRequest(r)
	if cerr != nil {
		return cerr
	}
	if ck != nil {
		if meta.SSE != "" {
			return errInvalidArgument.withMessage("Cannot combine SSE-C with server-side encryption headers.")
		}
		meta.SSE = "AES256-C"
		w.Header().Set("x-amz-server-side-encryption-customer-algorithm", "AES256")
		w.Header().Set("x-amz-server-side-encryption-customer-key-MD5", ckmd5)
	} else if err := validateSSEHeader(w, meta.SSE, meta.SSEKeyID); err != nil {
		return err
	}
	u, err := s.Store.CreateUpload(store.Upload{
		Bucket: bucket, Key: key, ContentType: meta.ContentType,
		StorageClass: "STANDARD", Headers: meta.Headers, UserMeta: meta.UserMeta,
		RetentionMode: lockMode, RetainUntil: lockUntil, LegalHold: legalHold,
		SSE: meta.SSE, SSEKeyID: meta.SSEKeyID, Tags: meta.Tags,
	})
	if err != nil {
		if err == store.ErrBucketNotFound {
			return errNoSuchBucket
		}
		return err
	}
	return writeXML(w, http.StatusOK, initiateMultipartResult{NS: s3NS, Bucket: bucket, Key: key, UploadID: u.UploadID})
}

func (s *Server) handleUploadPart(w http.ResponseWriter, r *http.Request, bucket, key string, q url.Values, ai *authInfo) error {
	uploadID := q.Get("uploadId")
	partNum, err := strconv.Atoi(q.Get("partNumber"))
	if err != nil || partNum < 1 || partNum > 10000 {
		return errInvalidArgument.withMessage("Part number must be an integer between 1 and 10000.")
	}
	u, err := s.Store.GetUpload(uploadID)
	if err != nil || u.Bucket != bucket || u.Key != key {
		return errNoSuchUpload
	}
	body, err := decodeBody(r.Body, ai, r.Header)
	if err != nil {
		return err
	}
	tmp, err := s.Store.TempFile()
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		tmp.Close()
		_ = removeIfExists(tmpName)
	}()
	h := md5.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), body)
	if err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	etag := hex.EncodeToString(h.Sum(nil))
	if u.SSE == "AES256-C" {
		ck, ckmd5, cerr := customerKeyFromRequest(r)
		if cerr != nil {
			return cerr
		}
		if ck == nil {
			return errInvalidArgument.withMessage("The multipart upload is encrypted with SSE-C; provide customer key headers for each part.")
		}
		if err := s.Store.EncryptFileWithCustomerKey(tmpName, ck); err != nil {
			return err
		}
		w.Header().Set("x-amz-server-side-encryption-customer-algorithm", "AES256")
		w.Header().Set("x-amz-server-side-encryption-customer-key-MD5", ckmd5)
	}
	if err := s.Store.PutPart(uploadID, store.Part{
		Number: partNum, Size: n, ETag: etag, ModTime: time.Now().UTC(),
	}, tmpName); err != nil {
		return err
	}
	w.Header().Set("ETag", quoteETag(etag))
	w.WriteHeader(http.StatusOK)
	return nil
}

func (s *Server) handleCompleteUpload(w http.ResponseWriter, r *http.Request, bucket, key string, q url.Values) error {
	uploadID := q.Get("uploadId")
	u, err := s.Store.GetUpload(uploadID)
	if err != nil || u.Bucket != bucket || u.Key != key {
		return errNoSuchUpload
	}
	var req completeMultipartRequest
	if err := xml.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		return errMalformedXML
	}
	if len(req.Parts) == 0 {
		return errMalformedXML
	}
	storedParts, err := s.Store.ListParts(uploadID)
	if err != nil {
		return errNoSuchUpload
	}
	byNum := map[int]store.Part{}
	for _, p := range storedParts {
		byNum[p.Number] = p
	}
	var chosen []store.Part
	last := 0
	for _, p := range req.Parts {
		sp, ok := byNum[p.PartNumber]
		if !ok {
			return newError("InvalidPart", "One or more of the specified parts could not be found.", http.StatusBadRequest)
		}
		if want := strings.Trim(p.ETag, `"`); want != "" && !strings.EqualFold(want, sp.ETag) {
			return newError("InvalidPart", "The part ETag you provided did not match the stored part.", http.StatusBadRequest)
		}
		if p.PartNumber <= last {
			return newError("InvalidPartOrder", "The list of parts was not in ascending order.", http.StatusBadRequest)
		}
		last = p.PartNumber
		chosen = append(chosen, sp)
	}
	if len(chosen) != len(storedParts) {
		return newError("InvalidPart", "Not all uploaded parts were included in the completion request.", http.StatusBadRequest)
	}
	sum := md5.New()
	for _, p := range chosen {
		raw, err := hex.DecodeString(p.ETag)
		if err != nil {
			return err
		}
		sum.Write(raw)
	}
	etag := fmt.Sprintf("%s-%d", hex.EncodeToString(sum.Sum(nil)), len(chosen))
	var customerKey []byte
	customerMD5 := ""
	if u.SSE == "AES256-C" {
		ck, ckmd5, cerr := customerKeyFromRequest(r)
		if cerr != nil {
			return cerr
		}
		if ck == nil {
			return errInvalidArgument.withMessage("The multipart upload is encrypted with SSE-C; provide customer key headers to complete it.")
		}
		customerKey, customerMD5 = ck, ckmd5
	}
	meta, err := s.Store.CompleteUploadWithKey(u, chosen, etag, customerKey)
	if err != nil {
		if err == store.ErrUploadNotFound {
			return errNoSuchUpload
		}
		return err
	}
	// The console and S3 API can sit behind HTTPS reverse proxies or CDNs, so
	// the advertised location must follow the scheme the client actually used.
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto == "https" || proto == "http" {
		scheme = proto
	}
	location := fmt.Sprintf("%s://%s/%s/%s", scheme, r.Host, bucket, url.PathEscape(key))
	w.Header().Set("ETag", quoteETag(meta.ETag))
	if meta.SSE == "AES256-C" {
		w.Header().Set("x-amz-server-side-encryption-customer-algorithm", "AES256")
		w.Header().Set("x-amz-server-side-encryption-customer-key-MD5", customerMD5)
	} else if meta.SSE != "" {
		w.Header().Set("x-amz-server-side-encryption", meta.SSE)
	}
	if meta.SSE == "aws:kms" {
		keyID := meta.SSEKeyID
		if keyID == "" {
			keyID = "default"
		}
		w.Header().Set("x-amz-server-side-encryption-aws-kms-key-id", keyID)
	}
	if saved, gerr := s.Store.GetObject(bucket, key); gerr == nil && saved.VersionID != "" {
		w.Header().Set("x-amz-version-id", saved.VersionID)
	}
	return writeXML(w, http.StatusOK, completeMultipartResult{
		NS: s3NS, Location: location, Bucket: bucket, Key: key, ETag: quoteETag(meta.ETag),
	})
}

func (s *Server) handleAbortUpload(w http.ResponseWriter, r *http.Request, bucket, key string, q url.Values) error {
	u, err := s.Store.GetUpload(q.Get("uploadId"))
	if err != nil || u.Bucket != bucket || u.Key != key {
		return errNoSuchUpload
	}
	if err := s.Store.AbortUpload(u.UploadID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleListParts(w http.ResponseWriter, r *http.Request, bucket, key string, q url.Values) error {
	u, err := s.Store.GetUpload(q.Get("uploadId"))
	if err != nil || u.Bucket != bucket || u.Key != key {
		return errNoSuchUpload
	}
	parts, err := s.Store.ListParts(u.UploadID)
	if err != nil {
		return errNoSuchUpload
	}
	out := listPartsResult{NS: s3NS, Bucket: bucket, Key: key, UploadID: u.UploadID, MaxParts: 1000}
	for _, p := range parts {
		out.Parts = append(out.Parts, xmlPart{
			PartNumber: p.Number, LastModified: isoTime(p.ModTime), ETag: quoteETag(p.ETag), Size: p.Size,
		})
	}
	return writeXML(w, http.StatusOK, out)
}

// ---------------------------------------------------------------- helpers
