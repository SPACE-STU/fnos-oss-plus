package admin

import (
	"fnososs/internal/store"
	"net/http"
	"strings"
)

type replicationBody struct {
	Enabled                 bool   `json:"enabled"`
	TargetBucket            string `json:"targetBucket"`
	Prefix                  string `json:"prefix"`
	DeleteMarkerReplication bool   `json:"deleteMarkerReplication"`
	Endpoint                string `json:"endpoint"`
	Region                  string `json:"region"`
	AccessKey               string `json:"accessKey"`
	SecretKey               string `json:"secretKey"`
}

func (a *Admin) maskReplication(cfg store.ReplicationConfig) store.ReplicationConfig {
	out := cfg
	out.SecretKey = ""
	return out
}

// carryReplicationSecret fills an omitted remote secret from an existing
// target with the same endpoint and access key.
func carryReplicationSecret(in store.ReplicationConfig, b store.Bucket) store.ReplicationConfig {
	if in.SecretKey != "" || in.Endpoint == "" {
		return in
	}
	existing := []store.ReplicationConfig{}
	if b.Replication != nil {
		existing = append(existing, *b.Replication)
	}
	existing = append(existing, b.ReplicationTargets...)
	for _, old := range existing {
		if old.Endpoint == in.Endpoint && old.AccessKey == in.AccessKey && old.SecretKey != "" {
			in.SecretKey = old.SecretKey
			break
		}
	}
	return in
}

func (a *Admin) handleGetReplication(w http.ResponseWriter, r *http.Request, bucket string) {
	b, err := a.Store.GetBucket(bucket)
	if err != nil {
		writeErr(w, err)
		return
	}
	var resp *store.ReplicationConfig
	if b.Replication != nil {
		masked := a.maskReplication(*b.Replication)
		resp = &masked
	}
	targets := make([]store.ReplicationConfig, 0, len(b.ReplicationTargets))
	for _, t := range b.ReplicationTargets {
		targets = append(targets, a.maskReplication(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"bucket": b.Name, "replication": resp, "targets": targets,
		"secretKeyConfigured": b.Replication != nil && b.Replication.SecretKey != "",
	})
}

func (a *Admin) handlePutReplication(w http.ResponseWriter, r *http.Request, bucket string) {
	var body struct {
		replicationBody
		Targets    []replicationBody `json:"targets"`
		Clear      bool              `json:"clear"`
		ReplaceAll bool              `json:"replaceAll"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Clear {
		b, err := a.Store.SetBucketReplicationTargets(bucket, nil)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"bucket": b.Name, "replication": nil, "targets": []store.ReplicationConfig{}})
		return
	}
	old, _ := a.Store.GetBucket(bucket)
	toConfig := func(in replicationBody) store.ReplicationConfig {
		return store.ReplicationConfig{
			Enabled:                 in.Enabled,
			TargetBucket:            strings.TrimSpace(in.TargetBucket),
			Prefix:                  strings.TrimPrefix(in.Prefix, "/"),
			DeleteMarkerReplication: in.DeleteMarkerReplication,
			Endpoint:                strings.TrimSpace(in.Endpoint),
			Region:                  strings.TrimSpace(in.Region),
			AccessKey:               strings.TrimSpace(in.AccessKey),
			SecretKey:               strings.TrimSpace(in.SecretKey),
		}
	}
	if len(body.Targets) > 0 {
		if !body.ReplaceAll && body.Targets[0].TargetBucket == "" && body.Targets[0].Endpoint == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "每个复制目标需要 targetBucket。"})
			return
		}
		targets := make([]store.ReplicationConfig, 0, len(body.Targets))
		for _, t := range body.Targets {
			cfg := toConfig(t)
			if cfg.TargetBucket == "" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "每个复制目标需要 targetBucket。"})
				return
			}
			targets = append(targets, carryReplicationSecret(cfg, old))
		}
		b, err := a.Store.SetBucketReplicationTargets(bucket, targets)
		if err != nil {
			writeErr(w, err)
			return
		}
		a.writeReplication(w, b)
		return
	}
	var cfg *store.ReplicationConfig
	if tb := strings.TrimSpace(body.TargetBucket); tb != "" {
		c := toConfig(body.replicationBody)
		c = carryReplicationSecret(c, old)
		cfg = &c
	} else if body.ReplaceAll {
		cfg = nil
	} else {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "复制目标 targetBucket 不能为空；清空配置请使用 clear:true。"})
		return
	}
	b, err := a.Store.SetBucketReplication(bucket, cfg)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.writeReplication(w, b)
}

func (a *Admin) writeReplication(w http.ResponseWriter, b store.Bucket) {
	var resp *store.ReplicationConfig
	if b.Replication != nil {
		m := a.maskReplication(*b.Replication)
		resp = &m
	}
	targets := make([]store.ReplicationConfig, 0, len(b.ReplicationTargets))
	for _, t := range b.ReplicationTargets {
		targets = append(targets, a.maskReplication(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"bucket": b.Name, "replication": resp, "targets": targets})
}
