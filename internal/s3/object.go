package s3

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fnososs/internal/store"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

func objectFromRequest(r *http.Request, key string) store.Object {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		ct = mime.TypeByExtension(path.Ext(key))
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	headers := map[string]string{}
	for _, h := range []string{"Cache-Control", "Content-Disposition", "Content-Language", "Expires"} {
		if v := r.Header.Get(h); v != "" {
			headers[h] = v
		}
	}
	if ce := r.Header.Get("Content-Encoding"); ce != "" && !strings.Contains(ce, "aws-chunked") {
		headers["Content-Encoding"] = ce
	}
	userMeta := map[string]string{}
	for name, vals := range r.Header {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-amz-meta-") && len(vals) > 0 {
			userMeta[lower[len("x-amz-meta-"):]] = vals[0]
		}
	}
	obj := store.Object{
		Key: key, ContentType: ct, StorageClass: "STANDARD",
		Headers: headers, UserMeta: userMeta,
		SSE:      r.Header.Get("x-amz-server-side-encryption"),
		SSEKeyID: r.Header.Get("x-amz-server-side-encryption-aws-kms-key-id"),
	}
	if raw := r.Header.Get("x-amz-tagging"); raw != "" {
		if q, err := url.ParseQuery(raw); err == nil && len(q) > 0 {
			tags := map[string]string{}
			for k, vals := range q {
				if len(vals) > 0 && k != "" {
					tags[k] = vals[0]
				}
			}
			if len(tags) > 0 {
				obj.Tags = tags
			}
		}
	}
	return obj
}

func validateSSEHeader(w http.ResponseWriter, sse, keyID string) error {
	switch sse {
	case "":
		return nil
	case "AES256":
		w.Header().Set("x-amz-server-side-encryption", "AES256")
		return nil
	case "aws:kms":
		if keyID == "" {
			keyID = "default"
		}
		w.Header().Set("x-amz-server-side-encryption", "aws:kms")
		w.Header().Set("x-amz-server-side-encryption-aws-kms-key-id", keyID)
		return nil
	default:
		return errSSEUnsupported
	}
}

func (s *Server) handlePutObject(w http.ResponseWriter, r *http.Request, bucket, key string, ai *authInfo) error {
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		return errNoSuchBucket
	}
	lockMode, lockUntil, legalHold, err := parseObjectLockHeaders(r)
	if err != nil {
		return err
	}
	if (lockMode != "" || lockUntil != nil || legalHold) && !b.ObjectLockEnabled {
		return errObjectLockDisabled
	}
	if !store.ValidObjectKey(key) {
		return errInvalidArgument.withMessage("Invalid object key.")
	}
	maxSize := int64(0)
	if settings, err := s.Store.Settings(); err == nil {
		maxSize = settings.MaxUploadSize
	}
	if maxSize > 0 && r.ContentLength > maxSize {
		return errEntityTooLarge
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

	md5Hash := md5.New()
	shaHash := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, md5Hash, shaHash), body)
	if err != nil {
		return errInvalidArgument.withMessage("Failed to read request body: " + err.Error())
	}
	if r.ContentLength >= 0 && !isChunkedEncoding(r) && n != r.ContentLength {
		return errIncompleteBody
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if v := r.Header.Get("X-Amz-Decoded-Content-Length"); v != "" {
		if want, err := strconv.ParseInt(v, 10, 64); err == nil && n != want {
			return errIncompleteBody
		}
	}
	if maxSize > 0 && n > maxSize {
		return errEntityTooLarge
	}
	if v := r.Header.Get("Content-MD5"); v != "" {
		want, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return errInvalidArgument.withMessage("Invalid Content-MD5.")
		}
		if !hmacEqualBytes(want, md5Hash.Sum(nil)) {
			return newError("BadDigest", "The Content-MD5 you specified did not match what we received.", http.StatusBadRequest)
		}
	}
	if ai != nil && len(ai.PayloadHash) == 64 && !ai.Streaming {
		if hex.EncodeToString(shaHash.Sum(nil)) != strings.ToLower(ai.PayloadHash) {
			return newError("XAmzContentSHA256Mismatch", "The provided 'x-amz-content-sha256' header does not match what was computed.", http.StatusBadRequest)
		}
	}
	meta := objectFromRequest(r, key)
	customerKey, customerMD5, cerr := customerKeyFromRequest(r)
	if cerr != nil {
		return cerr
	}
	if customerKey != nil {
		if meta.SSE != "" {
			return errInvalidArgument.withMessage("Cannot combine SSE-C with server-side encryption headers.")
		}
		meta.SSE = "AES256-C"
		meta.CustomerKey = customerKey
		w.Header().Set("x-amz-server-side-encryption-customer-algorithm", "AES256")
		w.Header().Set("x-amz-server-side-encryption-customer-key-MD5", customerMD5)
	} else if err := validateSSEHeader(w, meta.SSE, meta.SSEKeyID); err != nil {
		return err
	}
	meta.Size = n
	meta.ETag = hex.EncodeToString(md5Hash.Sum(nil))
	meta.ModTime = time.Now().UTC()
	meta.RetentionMode, meta.RetainUntil, meta.LegalHold = lockMode, lockUntil, legalHold
	if err := s.Store.SaveObjectFile(bucket, meta, tmpName); err != nil {
		return err
	}
	if saved, gerr := s.Store.GetObject(bucket, key); gerr == nil && saved.VersionID != "" {
		w.Header().Set("x-amz-version-id", saved.VersionID)
	}
	w.Header().Set("ETag", quoteETag(meta.ETag))
	w.WriteHeader(http.StatusOK)
	return nil
}

func (s *Server) handleGetObject(w http.ResponseWriter, r *http.Request, bucket, key string, head bool) error {
	versionID := r.URL.Query().Get("versionId")
	customerKey, customerMD5, cpErr := customerKeyFromRequest(r)
	if cpErr != nil {
		return cpErr
	}
	f, o, err := s.Store.OpenObjectVersionWithKey(bucket, key, versionID, customerKey)
	if err == store.ErrInvalidCustomerKey {
		return errInvalidArgument.withMessage("The object is encrypted with a customer-provided key; provide x-amz-server-side-encryption-customer-* headers.")
	}
	if err == store.ErrObjectCorrupted && o.SSE == "AES256-C" {
		return errAccessDenied.withMessage("The customer-provided encryption key is incorrect.")
	}
	if err != nil {
		if err == store.ErrObjectNotFound {
			if o.DeleteMarker {
				h := w.Header()
				h.Set("x-amz-delete-marker", "true")
				if o.VersionID != "" {
					h.Set("x-amz-version-id", o.VersionID)
				}
				h.Set("Last-Modified", o.ModTime.UTC().Format(http.TimeFormat))
				if versionID != "" {
					return newError("MethodNotAllowed", "The specified method is not allowed against this resource.", http.StatusMethodNotAllowed)
				}
				return errNoSuchKey
			}
			if versionID != "" {
				return errNoSuchVersion
			}
			return errNoSuchKey
		}
		return err
	}
	defer f.Close()
	h := w.Header()
	if o.VersionID != "" {
		h.Set("x-amz-version-id", o.VersionID)
	}
	if o.RetentionMode != "" {
		h.Set("x-amz-object-lock-mode", o.RetentionMode)
	}
	if o.RetainUntil != nil {
		h.Set("x-amz-object-lock-retain-until-date", o.RetainUntil.UTC().Format(time.RFC3339))
	}
	if o.LegalHold {
		h.Set("x-amz-object-lock-legal-hold", "ON")
	}
	if o.SSE == "AES256-C" {
		h.Set("x-amz-server-side-encryption-customer-algorithm", "AES256")
		h.Set("x-amz-server-side-encryption-customer-key-MD5", customerMD5)
	} else if o.SSE != "" {
		h.Set("x-amz-server-side-encryption", o.SSE)
	}
	if o.SSE == "aws:kms" {
		keyID := o.SSEKeyID
		if keyID == "" {
			keyID = "default"
		}
		h.Set("x-amz-server-side-encryption-aws-kms-key-id", keyID)
	}
	h.Set("ETag", quoteETag(o.ETag))
	h.Set("Content-Type", orDefault(o.ContentType, "application/octet-stream"))
	h.Set("Accept-Ranges", "bytes")
	h.Set("Last-Modified", o.ModTime.UTC().Format(http.TimeFormat))
	for k, v := range o.Headers {
		h.Set(k, v)
	}
	for k, v := range o.UserMeta {
		h.Set("x-amz-meta-"+k, v)
	}
	if o.StorageClass != "" {
		h.Set("x-amz-storage-class", o.StorageClass)
	}
	if head {
		h.Set("Content-Length", strconv.FormatInt(o.Size, 10))
		w.WriteHeader(http.StatusOK)
		return nil
	}
	http.ServeContent(w, r, o.Key, o.ModTime, f)
	return nil
}

func (s *Server) handleCopyObject(w http.ResponseWriter, r *http.Request, bucket, key string, ai *authInfo) error {
	if !store.ValidObjectKey(key) {
		return errInvalidArgument.withMessage("Invalid object key.")
	}
	src := r.Header.Get("x-amz-copy-source")
	// Copy sources use escaped path syntax; QueryUnescape would turn a literal
	// '+' in a key into a space.
	src, _ = url.PathUnescape(src)
	src = strings.TrimPrefix(src, "/")
	srcBucket, srcKey, _ := strings.Cut(src, "/")
	srcVersionID := ""
	if i := strings.Index(srcKey, "?"); i >= 0 {
		if qv, qerr := url.ParseQuery(srcKey[i+1:]); qerr == nil {
			srcVersionID = qv.Get("versionId")
		}
		srcKey = srcKey[:i]
	}
	if srcBucket == "" || srcKey == "" {
		return errInvalidArgument.withMessage("Invalid x-amz-copy-source.")
	}
	if !store.ValidObjectKey(srcKey) {
		return errInvalidArgument.withMessage("Invalid x-amz-copy-source.")
	}
	// authorize only checked the destination bucket. A key scoped to one bucket
	// must not be able to copy an object out of another bucket.
	if ai != nil && !ai.allowsBucket(srcBucket) {
		return errAccessDenied.withMessage("This access key is not allowed to access the copy source bucket.")
	}
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		return errNoSuchBucket
	}
	lockMode, lockUntil, legalHold, err := parseObjectLockHeaders(r)
	if err != nil {
		return err
	}
	if (lockMode != "" || lockUntil != nil || legalHold) && !b.ObjectLockEnabled {
		return errObjectLockDisabled
	}
	srcCustomerKey, _, scerr := copySourceCustomerKey(r)
	if scerr != nil {
		return scerr
	}
	f, srcMeta, err := s.Store.OpenObjectVersionWithKey(srcBucket, srcKey, srcVersionID, srcCustomerKey)
	if err == store.ErrInvalidCustomerKey {
		return errInvalidArgument.withMessage("The copy source is encrypted with a customer-provided key; provide x-amz-copy-source-server-side-encryption-customer-* headers.")
	}
	if err == store.ErrObjectCorrupted && srcMeta.SSE == "AES256-C" {
		return errAccessDenied.withMessage("The copy source customer-provided encryption key is incorrect.")
	}
	if err != nil {
		return errNoSuchKey
	}
	defer f.Close()

	destCustomerKey, destCustomerMD5, cerr := customerKeyFromRequest(r)
	if cerr != nil {
		return cerr
	}
	replace := strings.EqualFold(r.Header.Get("x-amz-metadata-directive"), "REPLACE")
	meta := srcMeta
	meta.Key = key
	meta.CustomerKey = nil
	if replace {
		meta = objectFromRequest(r, key)
		meta.Key = key
		meta.CustomerKey = nil
		if meta.SSE == "" && srcMeta.SSE != "AES256-C" {
			meta.SSE = srcMeta.SSE
			meta.SSEKeyID = srcMeta.SSEKeyID
		}
		if meta.Tags == nil {
			meta.Tags = srcMeta.Tags
		}
	}
	if destCustomerKey != nil {
		if meta.SSE != "" && meta.SSE != "AES256-C" {
			return errInvalidArgument.withMessage("Cannot combine SSE-C with server-side encryption headers.")
		}
		meta.SSE = "AES256-C"
		meta.CustomerKey = destCustomerKey
		w.Header().Set("x-amz-server-side-encryption-customer-algorithm", "AES256")
		w.Header().Set("x-amz-server-side-encryption-customer-key-MD5", destCustomerMD5)
	} else {
		if meta.SSE == "AES256-C" {
			if !replace {
				return errInvalidArgument.withMessage("Copying an SSE-C object requires destination SSE-C headers.")
			}
			meta.SSE = ""
		}
		if err := validateSSEHeader(w, meta.SSE, meta.SSEKeyID); err != nil {
			return err
		}
	}
	// A copy always produces a new version; object lock settings start from
	// the bucket default unless this request supplies them explicitly.
	meta.VersionID = ""
	meta.DeleteMarker = false
	meta.RetentionMode, meta.RetainUntil, meta.LegalHold = lockMode, lockUntil, legalHold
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
	n, err := io.Copy(io.MultiWriter(tmp, h), f)
	if err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if r.Header.Get("x-amz-copy-source-range") != "" {
		return errNotImplemented.withMessage("Range copies require multipart copy, which is not supported.")
	}
	meta.Size = n
	meta.ETag = hex.EncodeToString(h.Sum(nil))
	meta.ModTime = time.Now().UTC()
	if err := s.Store.SaveObjectFile(bucket, meta, tmpName); err != nil {
		return err
	}
	w.Header().Set("ETag", quoteETag(meta.ETag))
	if srcVersionID != "" {
		w.Header().Set("x-amz-copy-source-version-id", srcVersionID)
	} else if srcMeta.VersionID != "" {
		w.Header().Set("x-amz-copy-source-version-id", srcMeta.VersionID)
	}
	if saved, gerr := s.Store.GetObject(bucket, key); gerr == nil && saved.VersionID != "" {
		w.Header().Set("x-amz-version-id", saved.VersionID)
	}
	return writeXML(w, http.StatusOK, copyObjectResult{LastModified: isoTime(meta.ModTime), ETag: quoteETag(meta.ETag)})
}

func (s *Server) handleDeleteObject(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	if _, err := s.Store.GetBucket(bucket); err != nil {
		return errNoSuchBucket
	}
	versionID := r.URL.Query().Get("versionId")
	bypass := strings.EqualFold(r.Header.Get("x-amz-bypass-governance-retention"), "true")
	res, err := s.Store.DeleteObjectForS3(bucket, key, versionID, bypass)
	if err != nil {
		return err
	}
	if res.DeleteMarker {
		w.Header().Set("x-amz-delete-marker", "true")
		w.Header().Set("x-amz-version-id", res.DeleteMarkerVersionID)
	} else if res.VersionID != "" {
		w.Header().Set("x-amz-version-id", res.VersionID)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) handleDeleteObjects(w http.ResponseWriter, r *http.Request, bucket string) error {
	if _, err := s.Store.GetBucket(bucket); err != nil {
		return errNoSuchBucket
	}
	var req deleteRequest
	if err := xml.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		return errMalformedXML
	}
	if len(req.Objects) == 0 || len(req.Objects) > 1000 {
		return errMalformedXML
	}
	out := deleteResult{NS: s3NS}
	bypass := strings.EqualFold(r.Header.Get("x-amz-bypass-governance-retention"), "true")
	for _, obj := range req.Objects {
		res, err := s.Store.DeleteObjectForS3(bucket, obj.Key, obj.VersionID, bypass)
		if err != nil {
			apiErr := wrapErr(err)
			ae, _ := apiErr.(*APIError)
			msg := apiErr.Error()
			code := "InternalError"
			if ae != nil {
				code = ae.Code
				msg = ae.Message
			}
			out.Errors = append(out.Errors, deleteError{Key: obj.Key, VersionID: obj.VersionID, Code: code, Message: msg})
			continue
		}
		if req.Quiet {
			continue
		}
		d := deletedObject{Key: obj.Key, VersionID: res.VersionID, DeleteMarker: res.DeleteMarker, DeleteMarkerVersionID: res.DeleteMarkerVersionID}
		out.Deleted = append(out.Deleted, d)
	}
	return writeXML(w, http.StatusOK, out)
}

// ---------------------------------------------------------------- multipart
