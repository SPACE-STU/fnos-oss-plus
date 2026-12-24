package s3

import (
	"encoding/xml"
	"errors"
	"fnososs/internal/store"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func parseObjectLockHeaders(r *http.Request) (mode string, until *time.Time, legalHold bool, err error) {
	mode = strings.ToUpper(strings.TrimSpace(r.Header.Get("x-amz-object-lock-mode")))
	if mode != "" && mode != "GOVERNANCE" && mode != "COMPLIANCE" {
		return "", nil, false, errInvalidRetention
	}
	if v := strings.TrimSpace(r.Header.Get("x-amz-object-lock-retain-until-date")); v != "" {
		t, perr := time.Parse(time.RFC3339Nano, v)
		if perr != nil {
			if t2, e2 := time.Parse("2006-01-02T15:04:05Z", v); e2 == nil {
				t = t2
			} else {
				return "", nil, false, errInvalidRetention
			}
		}
		ut := t.UTC()
		until = &ut
	}
	if (mode != "") != (until != nil) {
		return "", nil, false, errInvalidRetention
	}
	switch strings.ToUpper(strings.TrimSpace(r.Header.Get("x-amz-object-lock-legal-hold"))) {
	case "ON":
		legalHold = true
	case "", "OFF":
	default:
		return "", nil, false, errInvalidRetention
	}
	return mode, until, legalHold, nil
}

func (s *Server) handleListObjectVersions(w http.ResponseWriter, r *http.Request, bucket string, q url.Values) error {
	prefix := q.Get("prefix")
	delimiter := q.Get("delimiter")
	keyMarker := q.Get("key-marker")
	versionMarker := q.Get("version-id-marker")
	maxKeys := 1000
	if v := q.Get("max-keys"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return errInvalidArgument.withMessage("Invalid max-keys.")
		}
		if n <= 0 {
			n = 1
		}
		if n < maxKeys {
			maxKeys = n
		}
	}
	res, err := s.Store.ListObjectVersions(bucket, prefix, delimiter, keyMarker, versionMarker, maxKeys)
	if err != nil {
		if err == store.ErrBucketNotFound {
			return errNoSuchBucket
		}
		return err
	}
	out := listVersionsResult{
		NS: s3NS, Name: bucket, Prefix: prefix, Delimiter: delimiter,
		KeyMarker: keyMarker, VersionIDMarker: versionMarker,
		MaxKeys: maxKeys, IsTruncated: res.IsTruncated,
		NextKeyMarker: res.NextKeyMarker, NextVersionIDMarker: res.NextVersionIDMarker,
	}
	for _, o := range res.Versions {
		out.Versions = append(out.Versions, xmlVersion{
			Key: o.Key, VersionID: o.VersionID, IsLatest: s.Store.IsLatestVersion(bucket, o.Key, o.VersionID),
			LastModified: isoTime(o.ModTime), ETag: quoteETag(o.ETag), Size: o.Size,
			StorageClass: orDefault(o.StorageClass, "STANDARD"),
		})
	}
	for _, o := range res.DeleteMarkers {
		out.DeleteMarkers = append(out.DeleteMarkers, xmlDeleteMarker{
			Key: o.Key, VersionID: o.VersionID, IsLatest: s.Store.IsLatestVersion(bucket, o.Key, o.VersionID),
			LastModified: isoTime(o.ModTime),
		})
	}
	for _, p := range res.CommonPrefixes {
		out.CommonPrefixes = append(out.CommonPrefixes, xmlCommonPrefix{Prefix: p})
	}
	return writeXML(w, http.StatusOK, out)
}

func (s *Server) handleGetObjectLock(w http.ResponseWriter, r *http.Request, bucket string) error {
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		if errors.Is(err, store.ErrBucketNotFound) {
			return errNoSuchBucket
		}
		return err
	}
	if !b.ObjectLockEnabled {
		return newError("ObjectLockConfigurationNotFoundError", "Object Lock configuration does not exist for this bucket.", http.StatusNotFound)
	}
	out := objectLockConfiguration{NS: s3NS, ObjectLockEnabled: "Enabled"}
	if b.ObjectLockMode != "" && b.ObjectLockDays > 0 {
		out.Rule = &objectLockRule{DefaultRetention: defaultRetention{Mode: b.ObjectLockMode, Days: b.ObjectLockDays}}
	}
	return writeXML(w, http.StatusOK, out)
}

func (s *Server) handlePutObjectLock(w http.ResponseWriter, r *http.Request, bucket string) error {
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		if errors.Is(err, store.ErrBucketNotFound) {
			return errNoSuchBucket
		}
		return err
	}
	var req objectLockConfiguration
	if err := xml.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return errMalformedXML
	}
	if req.ObjectLockEnabled != "Enabled" {
		return newError("InvalidRequest", "Object lock can only be enabled, not disabled; send ObjectLockEnabled=Enabled.", http.StatusBadRequest)
	}
	if !b.ObjectLockEnabled {
		return errInvalidBucketState.withMessage("Bucket is missing Object Lock Configuration.")
	}
	mode := ""
	days := 0
	if req.Rule != nil {
		dr := req.Rule.DefaultRetention
		mode = strings.ToUpper(strings.TrimSpace(dr.Mode))
		days = dr.Days
		if dr.Days == 0 && dr.Years > 0 {
			days = dr.Years * 365
		}
		if mode != "GOVERNANCE" && mode != "COMPLIANCE" {
			return errMalformedXML
		}
		if days < 1 || days > 36500 {
			return errMalformedXML
		}
	}
	if _, err := s.Store.SetBucketObjectLock(bucket, true, mode, days); err != nil {
		return err
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

func (s *Server) handlePutObjectRetention(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	versionID := r.URL.Query().Get("versionId")
	var req retentionConfiguration
	if err := xml.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return errMalformedXML
	}
	mode := strings.ToUpper(strings.TrimSpace(req.Mode))
	var until time.Time
	if mode != "" {
		if strings.TrimSpace(req.RetainUntilDate) == "" {
			return errInvalidRetention
		}
		t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(req.RetainUntilDate))
		if err != nil {
			return errInvalidRetention
		}
		until = t.UTC()
	} else if strings.TrimSpace(req.RetainUntilDate) != "" {
		return errInvalidRetention
	}
	bypass := strings.EqualFold(r.Header.Get("x-amz-bypass-governance-retention"), "true")
	if _, err := s.Store.SetObjectRetention(bucket, key, versionID, mode, until, bypass); err != nil {
		if errors.Is(err, store.ErrObjectNotFound) {
			if versionID != "" {
				return errNoSuchVersion
			}
			return errNoSuchKey
		}
		if errors.Is(err, store.ErrObjectLocked) {
			return errObjectLocked
		}
		return err
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

func (s *Server) handlePutObjectLegalHold(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	versionID := r.URL.Query().Get("versionId")
	var req legalHoldConfiguration
	if err := xml.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return errMalformedXML
	}
	status := strings.ToUpper(strings.TrimSpace(req.Status))
	if status != "ON" && status != "OFF" {
		return errMalformedXML
	}
	if _, err := s.Store.SetObjectLegalHold(bucket, key, versionID, status == "ON"); err != nil {
		if errors.Is(err, store.ErrObjectNotFound) {
			if versionID != "" {
				return errNoSuchVersion
			}
			return errNoSuchKey
		}
		return err
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

func (s *Server) handleGetObjectRetention(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	versionID := r.URL.Query().Get("versionId")
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		return errNoSuchBucket
	}
	if !b.ObjectLockEnabled {
		return errObjectLockDisabled
	}
	o, err := s.Store.GetObjectVersion(bucket, key, versionID)
	if err != nil {
		if errors.Is(err, store.ErrObjectNotFound) {
			if versionID != "" {
				return errNoSuchVersion
			}
			return errNoSuchKey
		}
		return err
	}
	if o.DeleteMarker {
		w.Header().Set("x-amz-delete-marker", "true")
		return errMethodNotAllowed
	}
	if o.RetentionMode == "" || o.RetainUntil == nil {
		return newError("NoSuchObjectLockConfiguration", "The specified object does not have a retention configuration.", http.StatusNotFound)
	}
	return writeXML(w, http.StatusOK, retentionConfiguration{
		NS: s3NS, Mode: o.RetentionMode, RetainUntilDate: o.RetainUntil.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleGetObjectLegalHold(w http.ResponseWriter, r *http.Request, bucket, key string) error {
	versionID := r.URL.Query().Get("versionId")
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		return errNoSuchBucket
	}
	if !b.ObjectLockEnabled {
		return errObjectLockDisabled
	}
	o, err := s.Store.GetObjectVersion(bucket, key, versionID)
	if err != nil {
		if errors.Is(err, store.ErrObjectNotFound) {
			if versionID != "" {
				return errNoSuchVersion
			}
			return errNoSuchKey
		}
		return err
	}
	if o.DeleteMarker {
		w.Header().Set("x-amz-delete-marker", "true")
		return errMethodNotAllowed
	}
	status := "OFF"
	if o.LegalHold {
		status = "ON"
	}
	return writeXML(w, http.StatusOK, legalHoldConfiguration{NS: s3NS, Status: status})
}
