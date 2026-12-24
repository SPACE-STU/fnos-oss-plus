package admin

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"fnososs/internal/store"
)

func (a *Admin) handleListKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := a.Store.ListKeys()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": keys})
}

func (a *Admin) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Label    string   `json:"label"`
		Buckets  []string `json:"buckets"`
		ReadOnly bool     `json:"readOnly"`
		Tenant   string   `json:"tenant"`
		Policy   string   `json:"policy"`
		Owner    string   `json:"owner"`
		IAMUser  string   `json:"iamUser"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	buckets, err := a.validateKeyBuckets(body.Buckets)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	tenant := strings.TrimSpace(body.Tenant)
	if tenant != "" && !store.ValidTenantName(tenant) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "租户名称只能包含字母、数字、点、下划线和连字符。"})
		return
	}
	policy := strings.TrimSpace(body.Policy)
	if policy != "" {
		doc, err := a.Store.MergePolicyNames(strings.Split(policy, ","))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "IAM 策略不存在：" + policy})
			return
		}
		policy = doc
	}
	var k store.APIKey
	if strings.TrimSpace(body.IAMUser) != "" {
		k, err = a.Store.CreateKeyForIAMUser(strings.TrimSpace(body.Label), strings.TrimSpace(body.IAMUser), buckets, body.ReadOnly)
	} else {
		k, err = a.Store.CreateKeyEx(strings.TrimSpace(body.Label), tenant, policy, strings.TrimSpace(body.Owner), buckets, body.ReadOnly)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": k})
}

// validateKeyBuckets drops duplicates and rejects names that no longer exist, so
// a key can never be scoped to a bucket that is not there.
func (a *Admin) validateKeyBuckets(in []string) ([]string, error) {
	out := make([]string, 0, 1)
	seen := make(map[string]bool, len(in))
	for _, b := range in {
		b = strings.TrimSpace(b)
		if b == "" || seen[b] {
			continue
		}
		if _, err := a.Store.GetBucket(b); err != nil {
			return nil, fmt.Errorf("存储桶不存在：%s", b)
		}
		seen[b] = true
		out = append(out, b)
	}
	if len(out) > 1 {
		return nil, fmt.Errorf("一个访问密钥只能绑定一个存储桶；需要访问全部桶时请不要选择。")
	}
	return out, nil
}

func (a *Admin) handlePatchKey(w http.ResponseWriter, r *http.Request, access string) {
	var body struct {
		Enabled  *bool     `json:"enabled"`
		Buckets  *[]string `json:"buckets"`
		ReadOnly *bool     `json:"readOnly"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Enabled != nil {
		if err := a.Store.SetKeyEnabled(access, *body.Enabled); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "访问密钥不存在。"})
			return
		}
	}
	if body.Buckets != nil || body.ReadOnly != nil {
		k, err := a.Store.GetKey(access)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "访问密钥不存在。"})
			return
		}
		buckets := k.Buckets
		readOnly := k.ReadOnly
		if body.Buckets != nil {
			buckets, err = a.validateKeyBuckets(*body.Buckets)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
		}
		if body.ReadOnly != nil {
			readOnly = *body.ReadOnly
		}
		if err := a.Store.SetKeyScope(access, buckets, readOnly); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "访问密钥不存在。"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *Admin) handleDeleteKey(w http.ResponseWriter, r *http.Request, access string) {
	if err := a.Store.DeleteKey(access); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
