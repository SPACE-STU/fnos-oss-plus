package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"strings"

	"fnososs/internal/store"
)

type replicationConfigurationXML struct {
	XMLName xml.Name             `xml:"ReplicationConfiguration"`
	Role    string               `xml:"Role,omitempty"`
	Rules   []replicationRuleXML `xml:"Rule"`
}

type replicationRuleXML struct {
	ID       string `xml:"ID,omitempty"`
	Priority int    `xml:"Priority,omitempty"`
	Status   string `xml:"Status"`
	Filter   *struct {
		Prefix string `xml:"Prefix,omitempty"`
	} `xml:"Filter,omitempty"`
	Destination struct {
		Bucket string `xml:"Bucket"`
	} `xml:"Destination"`
	DeleteMarkerReplication *struct {
		Status string `xml:"Status"`
	} `xml:"DeleteMarkerReplication,omitempty"`
}

func (s *Server) handleGetReplication(w http.ResponseWriter, r *http.Request, bucket string) error {
	b, err := s.Store.GetBucket(bucket)
	if err != nil {
		return err
	}
	if b.Replication == nil {
		return errNoSuchReplication
	}
	cfg := replicationConfigurationXML{Role: "arn:aws:iam::fnos-oss:role/replication"}
	rule := replicationRuleXML{ID: "rule-1", Priority: 1, Status: "Disabled"}
	if b.Replication.Enabled {
		rule.Status = "Enabled"
	}
	if b.Replication.Prefix != "" {
		rule.Filter = &struct {
			Prefix string `xml:"Prefix,omitempty"`
		}{Prefix: b.Replication.Prefix}
	}
	rule.Destination.Bucket = "arn:aws:s3:::" + b.Replication.TargetBucket
	if b.Replication.DeleteMarkerReplication {
		rule.DeleteMarkerReplication = &struct {
			Status string `xml:"Status"`
		}{Status: "Enabled"}
	}
	cfg.Rules = []replicationRuleXML{rule}
	writeXML(w, http.StatusOK, cfg)
	return nil
}

func (s *Server) handlePutReplication(w http.ResponseWriter, r *http.Request, bucket string) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return errMalformedXML
	}
	var cfg replicationConfigurationXML
	if err := xml.Unmarshal(body, &cfg); err != nil || len(cfg.Rules) == 0 {
		return errMalformedXML
	}
	rule := cfg.Rules[0]
	target := strings.TrimPrefix(rule.Destination.Bucket, "arn:aws:s3:::")
	target = strings.Trim(target, "/")
	if target == "" {
		return errMalformedXML
	}
	rc := &store.ReplicationConfig{
		Enabled:      strings.EqualFold(rule.Status, "Enabled"),
		TargetBucket: target,
	}
	if rule.Filter != nil {
		rc.Prefix = rule.Filter.Prefix
	}
	if rule.DeleteMarkerReplication != nil {
		rc.DeleteMarkerReplication = strings.EqualFold(rule.DeleteMarkerReplication.Status, "Enabled")
	}
	if _, err := s.Store.SetBucketReplication(bucket, rc); err != nil {
		return err
	}
	w.WriteHeader(http.StatusOK)
	return nil
}
