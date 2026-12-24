package s3

import (
	"encoding/xml"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"fnososs/internal/store"
)

// s3PolicyContext builds the request attributes available to IAM Condition blocks.
func s3PolicyContext(r *http.Request) map[string]string {
	ip := ""
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil {
		ip = host
	} else {
		ip = strings.TrimSpace(r.RemoteAddr)
	}
	ctx := map[string]string{
		"aws:SourceIp":        ip,
		"s3:prefix":           r.URL.Query().Get("prefix"),
		"s3:delimiter":        r.URL.Query().Get("delimiter"),
		"s3:max-keys":         r.URL.Query().Get("max-keys"),
		"aws:SecureTransport": strconv.FormatBool(r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")),
	}
	return ctx
}

func stsAction(r *http.Request) string {
	action := r.URL.Query().Get("Action")
	if action == "" {
		action = r.Header.Get("X-Amz-Action")
	}
	if action == "" && r.Method == http.MethodPost {
		if err := r.ParseForm(); err == nil {
			action = r.PostForm.Get("Action")
		}
	}
	switch action {
	case "AssumeRole", "GetCallerIdentity", "GetSessionToken":
		return action
	}
	return ""
}

// s3ActionResource maps an S3 request to an IAM action name and resource ARN.
func s3ActionResource(r *http.Request, bucket, key string) (string, string) {
	if bucket == "" {
		return "s3:ListAllMyBuckets", "*"
	}
	resource := "arn:aws:s3:::" + bucket
	if key != "" {
		resource += "/" + key
	}
	q := r.URL.Query()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if key == "" {
			if q.Has("location") {
				return "s3:GetBucketLocation", resource
			}
			if q.Has("versions") {
				return "s3:ListBucketVersions", resource
			}
			if q.Has("policy") || q.Has("lifecycle") || q.Has("cors") || q.Has("replication") || q.Has("acl") || q.Has("versioning") || q.Has("object-lock") || q.Has("uploads") {
				return "s3:GetBucket*", resource
			}
			return "s3:ListBucket", resource
		}
		if q.Has("retention") || q.Has("legal-hold") {
			return "s3:GetObjectRetention", resource
		}
		return "s3:GetObject", resource
	case http.MethodPut:
		if key == "" {
			if q.Has("lifecycle") || q.Has("cors") || q.Has("versioning") || q.Has("replication") || q.Has("object-lock") || q.Has("acl") {
				return "s3:PutBucket*", resource
			}
			return "s3:CreateBucket", "arn:aws:s3:::" + bucket
		}
		if q.Has("retention") || q.Has("legal-hold") {
			return "s3:PutObjectRetention", resource
		}
		return "s3:PutObject", resource
	case http.MethodDelete:
		if key == "" {
			if q.Has("lifecycle") {
				return "s3:PutBucket*", resource
			}
			return "s3:DeleteBucket", resource
		}
		if q.Get("uploadId") != "" {
			return "s3:AbortMultipartUpload", resource
		}
		return "s3:DeleteObject", resource
	case http.MethodPost:
		if q.Has("delete") {
			return "s3:DeleteObject", resource + "*"
		}
		if q.Has("uploads") {
			return "s3:PutObject", resource
		}
		if q.Has("uploadId") {
			return "s3:PutObject", resource
		}
		if q.Has("select") {
			return "s3:GetObject", resource
		}
		return "s3:PutObject", resource
	}
	return "s3:*", resource
}

type stsCredentialsXML struct {
	AccessKeyID     string `xml:"AccessKeyId"`
	SecretAccessKey string `xml:"SecretAccessKey"`
	SessionToken    string `xml:"SessionToken"`
	Expiration      string `xml:"Expiration"`
}

type assumeRoleResultXML struct {
	XMLName xml.Name `xml:"AssumeRoleResponse"`
	NS      string   `xml:"xmlns,attr"`
	Result  struct {
		Credentials     stsCredentialsXML `xml:"Credentials"`
		AssumedRoleUser struct {
			Arn           string `xml:"Arn"`
			AssumedRoleID string `xml:"AssumedRoleId"`
		} `xml:"AssumedRoleUser"`
	} `xml:"AssumeRoleResult"`
	RequestID string `xml:"ResponseMetadata>RequestId"`
}

type callerIdentityXML struct {
	XMLName xml.Name `xml:"GetCallerIdentityResponse"`
	NS      string   `xml:"xmlns,attr"`
	Result  struct {
		UserID  string `xml:"UserId"`
		Account string `xml:"Account"`
		Arn     string `xml:"Arn"`
	} `xml:"GetCallerIdentityResult"`
	RequestID string `xml:"ResponseMetadata>RequestId"`
}

type stsErrorXML struct {
	XMLName xml.Name `xml:"ErrorResponse"`
	NS      string   `xml:"xmlns,attr"`
	Error   struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	} `xml:"Error"`
	RequestID string `xml:"RequestId"`
}

func writeSTSError(w http.ResponseWriter, status int, code, msg string) error {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	out := stsErrorXML{NS: "https://sts.amazonaws.com/doc/2011-06-15/"}
	out.Error.Code = code
	out.Error.Message = msg
	out.RequestID = newRequestID()
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(out)
	return nil
}

func (s *Server) handleSTS(w http.ResponseWriter, r *http.Request, action string) error {
	if err := r.ParseForm(); err != nil {
		return writeSTSError(w, http.StatusBadRequest, "ValidationError", "invalid request form")
	}
	ai, err := s.authenticate(r)
	if err != nil || ai == nil {
		return writeSTSError(w, http.StatusForbidden, "AccessDenied", "authentication required")
	}
	reqID := newRequestID()
	switch action {
	case "GetCallerIdentity":
		out := callerIdentityXML{NS: "https://sts.amazonaws.com/doc/2011-06-15/", RequestID: reqID}
		out.Result.Account = "fnos-oss"
		out.Result.UserID = ai.AccessKey
		out.Result.Arn = "arn:aws:iam::fnos-oss:user/" + ai.AccessKey
		if ai.SessionName != "" {
			out.Result.Arn = "arn:aws:sts::fnos-oss:assumed-role/" + ai.SessionName
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(xml.Header))
		return xml.NewEncoder(w).Encode(out)
	case "GetSessionToken":
		return writeSTSError(w, http.StatusNotImplemented, "NotImplemented", "GetSessionToken is not supported; use AssumeRole")
	case "AssumeRole":
		roleArn := r.PostForm.Get("RoleArn")
		if roleArn == "" {
			roleArn = r.URL.Query().Get("RoleArn")
		}
		roleName := roleArn
		if i := strings.LastIndexAny(roleName, "/:"); i >= 0 {
			roleName = roleName[i+1:]
		}
		sessionName := r.PostForm.Get("RoleSessionName")
		if sessionName == "" {
			sessionName = r.URL.Query().Get("RoleSessionName")
		}
		dur := time.Hour
		if raw := r.PostForm.Get("DurationSeconds"); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil {
				dur = time.Duration(n) * time.Second
			}
		}
		key, err := s.Store.AssumeRole(roleName, sessionName, dur)
		if err != nil {
			if err == store.ErrIAMNotFound {
				return writeSTSError(w, http.StatusForbidden, "AccessDenied", "role not found: "+roleName)
			}
			return writeSTSError(w, http.StatusBadRequest, "ValidationError", err.Error())
		}
		// If the caller belongs to a tenant, only allow assuming roles in that tenant.
		if ai.Tenant != "" && ai.Tenant != "default" && key.Tenant != ai.Tenant {
			_ = s.Store.DeleteKey(key.AccessKey)
			return writeSTSError(w, http.StatusForbidden, "AccessDenied", "role belongs to another tenant")
		}
		out := assumeRoleResultXML{NS: "https://sts.amazonaws.com/doc/2011-06-15/", RequestID: reqID}
		out.Result.Credentials.AccessKeyID = key.AccessKey
		out.Result.Credentials.SecretAccessKey = key.SecretKey
		out.Result.Credentials.SessionToken = key.SessionToken
		if key.ExpiresAt != nil {
			out.Result.Credentials.Expiration = key.ExpiresAt.Format(time.RFC3339)
		}
		out.Result.AssumedRoleUser.Arn = "arn:aws:sts::fnos-oss:assumed-role/" + roleName + "/" + sessionName
		out.Result.AssumedRoleUser.AssumedRoleID = roleName + ":" + sessionName
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(xml.Header))
		return xml.NewEncoder(w).Encode(out)
	}
	return writeSTSError(w, http.StatusBadRequest, "InvalidAction", "unsupported STS action")
}
