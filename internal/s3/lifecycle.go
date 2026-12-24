package s3

import (
	"encoding/xml"
	"fnososs/internal/store"
	"io"
	"net/http"
	"strings"
)

type lifecycleTagXML struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

type lifecycleAndXML struct {
	Prefix *string           `xml:"Prefix,omitempty"`
	Tags   []lifecycleTagXML `xml:"Tag,omitempty"`
}

type lifecycleFilterXML struct {
	Prefix *string          `xml:"Prefix,omitempty"`
	Tag    *lifecycleTagXML `xml:"Tag,omitempty"`
	And    *lifecycleAndXML `xml:"And,omitempty"`
}

type lifecycleExpirationXML struct {
	Days int `xml:"Days,omitempty"`
}

type lifecycleNoncurrentXML struct {
	NoncurrentDays int `xml:"NoncurrentDays,omitempty"`
}

type lifecycleRuleXML struct {
	ID         string                  `xml:"ID,omitempty"`
	Prefix     *string                 `xml:"Prefix,omitempty"`
	Filter     *lifecycleFilterXML     `xml:"Filter,omitempty"`
	Status     string                  `xml:"Status"`
	Expiration *lifecycleExpirationXML `xml:"Expiration,omitempty"`
	Noncurrent *lifecycleNoncurrentXML `xml:"NoncurrentVersionExpiration,omitempty"`
}

type lifecycleConfigurationXML struct {
	XMLName xml.Name           `xml:"LifecycleConfiguration"`
	NS      string             `xml:"xmlns,attr,omitempty"`
	Rules   []lifecycleRuleXML `xml:"Rule"`
}

func (s *Server) handleGetLifecycle(w http.ResponseWriter, r *http.Request, bucket string) error {
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		return errNoSuchBucket
	}
	if len(b.LifecycleRules) == 0 && b.LifecycleDays <= 0 {
		return newError("NoSuchLifecycleConfiguration", "The lifecycle configuration does not exist.", http.StatusNotFound)
	}
	out := lifecycleConfigurationXML{NS: s3NS}
	if b.LifecycleDays > 0 {
		empty := ""
		out.Rules = append(out.Rules, lifecycleRuleXML{
			ID: "default-expiration", Status: "Enabled",
			Filter:     &lifecycleFilterXML{Prefix: &empty},
			Expiration: &lifecycleExpirationXML{Days: b.LifecycleDays},
		})
	}
	for _, rule := range b.LifecycleRules {
		prefix := rule.Prefix
		xr := lifecycleRuleXML{
			ID: rule.ID, Status: "Disabled",
			Filter: &lifecycleFilterXML{Prefix: &prefix},
		}
		if rule.Enabled {
			xr.Status = "Enabled"
		}
		if len(rule.Tags) > 0 {
			and := &lifecycleAndXML{Prefix: &prefix}
			for k, v := range rule.Tags {
				and.Tags = append(and.Tags, lifecycleTagXML{Key: k, Value: v})
			}
			xr.Filter = &lifecycleFilterXML{And: and}
		}
		if rule.ExpirationDays > 0 {
			xr.Expiration = &lifecycleExpirationXML{Days: rule.ExpirationDays}
		}
		if rule.NoncurrentVersionExpirationDays > 0 {
			xr.Noncurrent = &lifecycleNoncurrentXML{NoncurrentDays: rule.NoncurrentVersionExpirationDays}
		}
		out.Rules = append(out.Rules, xr)
	}
	return writeXML(w, http.StatusOK, out)
}

func lifecyclePrefix(f *lifecycleFilterXML) string {
	if f == nil {
		return ""
	}
	if f.And != nil && f.And.Prefix != nil {
		return *f.And.Prefix
	}
	if f.Prefix != nil {
		return *f.Prefix
	}
	return ""
}

func lifecycleTags(f *lifecycleFilterXML) map[string]string {
	if f == nil {
		return nil
	}
	var out map[string]string
	add := func(t lifecycleTagXML) {
		if out == nil {
			out = map[string]string{}
		}
		if t.Key != "" {
			out[t.Key] = t.Value
		}
	}
	if f.Tag != nil {
		add(*f.Tag)
	}
	if f.And != nil {
		for _, t := range f.And.Tags {
			add(t)
		}
	}
	return out
}

func (s *Server) handlePutLifecycle(w http.ResponseWriter, r *http.Request, bucket string) error {
	if _, err := s.Store.GetBucket(bucket); err != nil {
		return errNoSuchBucket
	}
	var req lifecycleConfigurationXML
	if err := xml.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return errMalformedXML
	}
	if len(req.Rules) == 0 {
		return errMalformedXML
	}
	rules := make([]store.LifecycleRule, 0, len(req.Rules))
	for _, xr := range req.Rules {
		status := strings.ToLower(strings.TrimSpace(xr.Status))
		if status != "enabled" && status != "disabled" {
			return errMalformedXML
		}
		rule := store.LifecycleRule{ID: xr.ID, Enabled: status == "enabled"}
		// Legacy prefix element or Filter-based prefix.
		if xr.Prefix != nil {
			rule.Prefix = *xr.Prefix
		}
		if xr.Filter != nil {
			rule.Prefix = lifecyclePrefix(xr.Filter)
			rule.Tags = lifecycleTags(xr.Filter)
		}
		if xr.Expiration != nil {
			rule.ExpirationDays = xr.Expiration.Days
		}
		if xr.Noncurrent != nil {
			rule.NoncurrentVersionExpirationDays = xr.Noncurrent.NoncurrentDays
		}
		if status == "enabled" && rule.ExpirationDays <= 0 && rule.NoncurrentVersionExpirationDays <= 0 {
			return errMalformedXML
		}
		// A disabled rule with no actions is allowed by the store validator
		// only if it has days; skip pure placeholders.
		if rule.ExpirationDays <= 0 && rule.NoncurrentVersionExpirationDays <= 0 {
			continue
		}
		rules = append(rules, rule)
	}
	if _, err := s.Store.SetBucketLifecycleRules(bucket, rules); err != nil {
		return err
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

func (s *Server) handleDeleteLifecycle(w http.ResponseWriter, r *http.Request, bucket string) error {
	if _, err := s.Store.GetBucket(bucket); err != nil {
		return errNoSuchBucket
	}
	if _, err := s.Store.SetBucketLifecycleRules(bucket, nil); err != nil {
		return err
	}
	if _, err := s.Store.SetBucketLifecycle(bucket, 0); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
