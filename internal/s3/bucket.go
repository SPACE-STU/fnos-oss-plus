package s3

import (
	"encoding/xml"
	"fnososs/internal/store"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func (s *Server) handleListBuckets(w http.ResponseWriter, r *http.Request, ai *authInfo) error {
	if ai == nil {
		return errAccessDenied
	}
	buckets, err := s.Store.ListBuckets()
	if err != nil {
		return err
	}
	out := listAllBucketsResult{NS: s3NS, Owner: owner()}
	for _, b := range buckets {
		if !ai.allowsBucket(b.Name) {
			continue
		}
		at := ai.Tenant
		if at == "" {
			at = "default"
		}
		bt := b.Tenant
		if bt == "" {
			bt = "default"
		}
		if at != "default" && at != bt {
			continue
		}
		out.Buckets = append(out.Buckets, xmlBucket{Name: b.Name, CreationDate: isoTime(b.Created)})
	}
	return writeXML(w, http.StatusOK, out)
}

func (s *Server) handleCreateBucket(w http.ResponseWriter, r *http.Request, bucket string, ai *authInfo) error {
	if !store.ValidBucketName(bucket) {
		return errInvalidBucketName
	}
	if _, err := s.Store.CreateBucket(bucket); err != nil {
		if strings.Contains(err.Error(), "exists") {
			return errBucketExists
		}
		return err
	}
	if ai != nil && ai.Tenant != "" && ai.Tenant != "default" {
		if _, err := s.Store.SetBucketTenant(bucket, ai.Tenant); err != nil {
			_ = s.Store.DeleteBucket(bucket)
			return err
		}
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("x-amz-bucket-object-lock-enabled")), "true") {
		if _, err := s.Store.SetBucketObjectLock(bucket, true, "", 0); err != nil {
			_ = s.Store.DeleteBucket(bucket)
			return err
		}
	}
	w.Header().Set("Location", "/"+bucket)
	w.WriteHeader(http.StatusOK)
	return nil
}

func (s *Server) handleDeleteBucket(w http.ResponseWriter, r *http.Request, bucket string) error {
	err := s.Store.DeleteBucket(bucket)
	switch err {
	case nil:
		w.WriteHeader(http.StatusNoContent)
		return nil
	case store.ErrBucketNotFound:
		return errNoSuchBucket
	case store.ErrBucketNotEmpty:
		return errBucketNotEmpty
	default:
		return err
	}
}

func (s *Server) handleGetLocation(w http.ResponseWriter, r *http.Request) error {
	value := s.Region
	if value == "us-east-1" {
		value = ""
	}
	return writeXML(w, http.StatusOK, locationConstraint{NS: s3NS, Value: value})
}

func (s *Server) handleGetVersioning(w http.ResponseWriter, r *http.Request, bucket string) error {
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		if err == store.ErrBucketNotFound {
			return errNoSuchBucket
		}
		return err
	}
	return writeXML(w, http.StatusOK, versioningConfiguration{NS: s3NS, Status: b.Versioning})
}

func (s *Server) handlePutVersioning(w http.ResponseWriter, r *http.Request, bucket string) error {
	if _, err := s.Store.GetBucket(bucket); err != nil {
		return errNoSuchBucket
	}
	var req versioningConfiguration
	if err := xml.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return errMalformedXML
	}
	switch strings.ToLower(strings.TrimSpace(req.Status)) {
	case "suspended":
		if _, err := s.Store.SetBucketVersioning(bucket, "Suspended"); err != nil {
			return err
		}
		w.WriteHeader(http.StatusOK)
		return nil
	case "enabled":
		if _, err := s.Store.SetBucketVersioning(bucket, "Enabled"); err != nil {
			return err
		}
		w.WriteHeader(http.StatusOK)
		return nil
	default:
		return errMalformedXML
	}
}

func (s *Server) handleGetACL(w http.ResponseWriter, r *http.Request) error {
	const acl = `<?xml version="1.0" encoding="UTF-8"?>
<AccessControlPolicy xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Owner><ID>fnos</ID><DisplayName>fnos</DisplayName></Owner>
  <AccessControlList><Grant><Grantee xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="CanonicalUser"><ID>fnos</ID><DisplayName>fnos</DisplayName></Grantee><Permission>FULL_CONTROL</Permission></Grant></AccessControlList>
</AccessControlPolicy>`
	w.Header().Set("Content-Type", "application/xml")
	_, err := w.Write([]byte(acl))
	return err
}

func (s *Server) handleGetCORS(w http.ResponseWriter, r *http.Request) error {
	return newError("NoSuchCORSConfiguration", "The CORS configuration does not exist.", http.StatusNotFound)
}

// ---------------------------------------------------------------- listing

func (s *Server) handleListUploads(w http.ResponseWriter, r *http.Request, bucket string, q url.Values) error {
	if _, err := s.Store.GetBucket(bucket); err != nil {
		return errNoSuchBucket
	}
	uploads, err := s.Store.ListUploads(bucket)
	if err != nil {
		return err
	}
	prefix := q.Get("prefix")
	max := 1000
	if v := q.Get("max-uploads"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < max {
			max = n
		}
	}
	out := listUploadsResult{NS: s3NS, Bucket: bucket, MaxUploads: max}
	for _, u := range uploads {
		if prefix != "" && !strings.HasPrefix(u.Key, prefix) {
			continue
		}
		if len(out.Uploads) >= max {
			out.IsTruncated = true
			out.NextKeyMarker = u.Key
			out.NextUploadIDMarker = u.UploadID
			break
		}
		out.Uploads = append(out.Uploads, xmlUpload{
			Key: u.Key, UploadID: u.UploadID, Initiated: isoTime(u.Created),
			StorageClass: orDefault(u.StorageClass, "STANDARD"),
		})
	}
	return writeXML(w, http.StatusOK, out)
}

// ---------------------------------------------------------------- object ops
