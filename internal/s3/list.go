package s3

import (
	"encoding/base64"
	"fnososs/internal/store"
	"net/http"
	"net/url"
	"strconv"
)

func (s *Server) handleListObjects(w http.ResponseWriter, r *http.Request, bucket string, q url.Values) error {
	prefix := q.Get("prefix")
	delimiter := q.Get("delimiter")
	maxKeys := 1000
	if v := q.Get("max-keys"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return errInvalidArgument.withMessage("Invalid max-keys.")
		}
		if n < maxKeys {
			maxKeys = n
		}
	}
	after := ""
	v2 := q.Get("list-type") == "2"
	if v2 {
		if tok := q.Get("continuation-token"); tok != "" {
			raw, err := base64.RawURLEncoding.DecodeString(tok)
			if err == nil {
				after = string(raw)
			}
		} else {
			after = q.Get("start-after")
		}
	} else {
		after = q.Get("marker")
	}
	if maxKeys <= 0 {
		maxKeys = 1
	}
	res, err := s.Store.ListObjects(bucket, prefix, delimiter, after, maxKeys)
	if err != nil {
		if err == store.ErrBucketNotFound {
			return errNoSuchBucket
		}
		return err
	}
	out := listBucketResult{
		NS: s3NS, Name: bucket, Prefix: prefix, Delimiter: delimiter,
		MaxKeys: maxKeys, IsTruncated: res.IsTruncated, KeyCount: res.KeyCount,
	}
	if v2 {
		out.ContinuationToken = q.Get("continuation-token")
		out.StartAfter = q.Get("start-after")
		if res.IsTruncated {
			out.NextContinuationToken = base64.RawURLEncoding.EncodeToString([]byte(res.NextMarker))
		}
	} else {
		out.Marker = q.Get("marker")
		if res.IsTruncated {
			out.NextMarker = res.NextMarker
		}
	}
	for _, o := range res.Objects {
		out.Contents = append(out.Contents, xmlObject{
			Key: o.Key, LastModified: isoTime(o.ModTime), ETag: quoteETag(o.ETag),
			Size: o.Size, StorageClass: orDefault(o.StorageClass, "STANDARD"),
		})
	}
	for _, p := range res.CommonPrefixes {
		out.CommonPrefixes = append(out.CommonPrefixes, xmlCommonPrefix{Prefix: p})
	}
	return writeXML(w, http.StatusOK, out)
}
