package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"fnososs/internal/store"
)

func (a *Admin) handleIAMPolicies(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := a.Store.ListIAMPolicies()
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var body struct {
			Name     string `json:"name"`
			Tenant   string `json:"tenant"`
			Document string `json:"document"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		p, err := a.Store.CreateIAMPolicy(store.IAMPolicy{Name: strings.TrimSpace(body.Name), Tenant: strings.TrimSpace(body.Tenant), Document: body.Document})
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"policy": p})
	default:
		methodNotAllowed(w)
	}
}

func (a *Admin) handleIAMPoliciesItem(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodDelete {
		methodNotAllowed(w)
		return
	}
	if err := a.Store.DeleteIAMPolicy(name); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *Admin) handleIAMUsers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := a.Store.ListIAMUsers()
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var body struct {
			Name     string   `json:"name"`
			Tenant   string   `json:"tenant"`
			Enabled  *bool    `json:"enabled"`
			Policies []string `json:"policies"`
			Groups   []string `json:"groups"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		enabled := true
		if body.Enabled != nil {
			enabled = *body.Enabled
		}
		u, err := a.Store.CreateIAMUser(store.IAMUser{Name: strings.TrimSpace(body.Name), Tenant: strings.TrimSpace(body.Tenant), Enabled: enabled, Policies: body.Policies, Groups: body.Groups})
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"user": u})
	default:
		methodNotAllowed(w)
	}
}

func (a *Admin) handleIAMUsersItem(w http.ResponseWriter, r *http.Request, name string) {
	switch r.Method {
	case http.MethodDelete:
		if err := a.Store.DeleteIAMUser(name); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodPatch:
		var body struct {
			Enabled  *bool     `json:"enabled"`
			Policies *[]string `json:"policies"`
			Groups   *[]string `json:"groups"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		u, err := a.Store.UpdateIAMUser(name, body.Enabled, body.Policies, body.Groups)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"user": u})
	default:
		methodNotAllowed(w)
	}
}

func (a *Admin) handleIAMGroups(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := a.Store.ListIAMGroups()
		if err != nil {
			writeErr(w, err)
			return
		}
		if items == nil {
			items = []store.IAMGroup{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var body struct {
			Name        string   `json:"name"`
			Tenant      string   `json:"tenant"`
			Description string   `json:"description"`
			Policies    []string `json:"policies"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		g, err := a.Store.CreateIAMGroup(store.IAMGroup{Name: strings.TrimSpace(body.Name), Tenant: strings.TrimSpace(body.Tenant), Description: body.Description, Policies: body.Policies})
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"group": g})
	default:
		methodNotAllowed(w)
	}
}

func (a *Admin) handleIAMGroupsItem(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodDelete {
		methodNotAllowed(w)
		return
	}
	if err := a.Store.DeleteIAMGroup(name); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *Admin) handleIAMRoles(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := a.Store.ListIAMRoles()
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var body struct {
			Name        string   `json:"name"`
			Tenant      string   `json:"tenant"`
			Description string   `json:"description"`
			Policies    []string `json:"policies"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		role, err := a.Store.CreateIAMRole(store.IAMRole{Name: strings.TrimSpace(body.Name), Tenant: strings.TrimSpace(body.Tenant), Description: body.Description, Policies: body.Policies})
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"role": role})
	default:
		methodNotAllowed(w)
	}
}

func (a *Admin) handleIAMRolesItem(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodDelete {
		methodNotAllowed(w)
		return
	}
	if err := a.Store.DeleteIAMRole(name); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *Admin) handleAssumeRole(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var body struct {
		RoleName        string `json:"roleName"`
		SessionName     string `json:"sessionName"`
		DurationSeconds int    `json:"durationSeconds"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	dur := time.Hour
	if body.DurationSeconds > 0 {
		dur = time.Duration(body.DurationSeconds) * time.Second
	}
	if body.SessionName == "" {
		body.SessionName = "console-session"
	}
	k, err := a.Store.AssumeRole(strings.TrimSpace(body.RoleName), body.SessionName, dur)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": k})
}

func (a *Admin) handleKMSKeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		items, err := a.Store.ListKMSKeys()
		if err != nil {
			writeErr(w, err)
			return
		}
		if items == nil {
			items = []store.KMSKey{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	case http.MethodPost:
		var body struct {
			ID          string `json:"id"`
			Description string `json:"description"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		k, err := a.Store.CreateKMSKey(strings.TrimSpace(body.ID), body.Description)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"key": k})
	default:
		methodNotAllowed(w)
	}
}

func (a *Admin) handleKMSKeysItem(w http.ResponseWriter, r *http.Request, id string) {
	switch r.Method {
	case http.MethodPatch:
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		if !decodeJSON(w, r, &body) {
			return
		}
		if body.Enabled == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 enabled 字段。"})
			return
		}
		k, err := a.Store.SetKMSKeyEnabled(id, *body.Enabled)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"key": k})
	case http.MethodDelete:
		if err := a.Store.DeleteKMSKey(id); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		methodNotAllowed(w)
	}
}

func (a *Admin) handleTenants(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w)
		return
	}
	seen := map[string]bool{"default": true}
	if buckets, err := a.Store.ListBuckets(); err == nil {
		for _, b := range buckets {
			if b.Tenant != "" {
				seen[b.Tenant] = true
			}
		}
	}
	if keys, err := a.Store.ListKeys(); err == nil {
		for _, k := range keys {
			if k.Tenant != "" {
				seen[k.Tenant] = true
			}
		}
	}
	if users, err := a.Store.ListIAMUsers(); err == nil {
		for _, u := range users {
			if u.Tenant != "" {
				seen[u.Tenant] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	sort.Strings(out)
	buckets, _ := a.Store.ListBuckets()
	bucketTenants := map[string]string{}
	for _, b := range buckets {
		t := b.Tenant
		if t == "" {
			t = "default"
		}
		bucketTenants[b.Name] = t
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "bucketTenants": bucketTenants})
}

// handleCreateKeyImpl is used by handleCreateKey with IAM extensions.
func (a *Admin) parseCreateKeyExtras(r *http.Request) (label string, buckets []string, readOnly bool, tenant, policy, owner string, ok bool) {
	var body struct {
		Label    string   `json:"label"`
		Buckets  []string `json:"buckets"`
		ReadOnly bool     `json:"readOnly"`
		Tenant   string   `json:"tenant"`
		Policy   string   `json:"policy"`
		Owner    string   `json:"owner"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		return "", nil, false, "", "", "", false
	}
	bs, err := a.validateKeyBuckets(body.Buckets)
	if err != nil {
		return "", nil, false, "", "", "", false
	}
	if p := strings.TrimSpace(body.Policy); p != "" {
		if _, err := a.Store.GetIAMPolicy(p); err != nil {
			return "", nil, false, "", "", "", false
		}
	}
	return strings.TrimSpace(body.Label), bs, body.ReadOnly, strings.TrimSpace(body.Tenant), strings.TrimSpace(body.Policy), strings.TrimSpace(body.Owner), true
}
