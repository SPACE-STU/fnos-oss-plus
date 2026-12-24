package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	ErrIAMNotFound = errors.New("iam entity not found")
	ErrIAMExists   = errors.New("iam entity already exists")
	ErrIAMInvalid  = errors.New("invalid iam entity")
	ErrIAMDenied   = errors.New("iam policy denied")
)

// PolicyDocument is the JSON shape accepted by IAM policies.
type PolicyDocument struct {
	Version   string            `json:"Version"`
	Statement []PolicyStatement `json:"Statement"`
}

// PolicyStatement is one Allow/Deny statement. Action and Resource accept * and ?
// wildcards.
type PolicyStatement struct {
	Effect    string                    `json:"Effect"`
	Action    []string                  `json:"Action"`
	Resource  []string                  `json:"Resource"`
	Condition map[string]map[string]any `json:"Condition,omitempty"`
}

// ParsePolicy validates and decodes a policy document.
func ParsePolicy(doc string) (PolicyDocument, error) {
	var p PolicyDocument
	if strings.TrimSpace(doc) == "" {
		return p, ErrIAMInvalid
	}
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		return p, fmt.Errorf("%w: %v", ErrIAMInvalid, err)
	}
	if len(p.Statement) == 0 {
		return p, fmt.Errorf("%w: empty statement", ErrIAMInvalid)
	}
	for _, st := range p.Statement {
		if st.Effect != "Allow" && st.Effect != "Deny" {
			return p, fmt.Errorf("%w: effect must be Allow or Deny", ErrIAMInvalid)
		}
		if len(st.Action) == 0 || len(st.Resource) == 0 {
			return p, fmt.Errorf("%w: action and resource are required", ErrIAMInvalid)
		}
	}
	return p, nil
}

func wildcardMatch(pattern, value string) bool {
	// Iterative * / ? matcher.
	pi, vi := 0, 0
	star, match := -1, 0
	for vi < len(value) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == value[vi]) {
			pi++
			vi++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			star = pi
			match = vi
			pi++
		} else if star >= 0 {
			pi = star + 1
			match++
			vi = match
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func matchAny(patterns []string, value string) bool {
	for _, p := range patterns {
		if wildcardMatch(p, value) {
			return true
		}
	}
	return false
}

// PolicyAllows evaluates policy JSON against action and resource ARN. An empty
// policy allows everything (legacy keys); explicit Deny always wins.
func PolicyAllows(doc, action, resource string) (bool, error) {
	if strings.TrimSpace(doc) == "" {
		return true, nil
	}
	p, err := ParsePolicy(doc)
	if err != nil {
		return false, err
	}
	allowed := false
	for _, st := range p.Statement {
		if !matchAny(st.Action, action) || !matchAny(st.Resource, resource) {
			continue
		}
		if st.Effect == "Deny" {
			return false, nil
		}
		allowed = true
	}
	return allowed, nil
}

func iamKey(kind, name string) []byte { return []byte(kind + ":" + name) }

func (s *Store) putIAM(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktIAM).Put([]byte(name), raw)
	})
}

func (s *Store) getIAM(name string, out any) error {
	return s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bktIAM).Get([]byte(name))
		if raw == nil {
			return ErrIAMNotFound
		}
		return json.Unmarshal(raw, out)
	})
}

func (s *Store) deleteIAM(name string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktIAM)
		if b.Get([]byte(name)) == nil {
			return ErrIAMNotFound
		}
		return b.Delete([]byte(name))
	})
}

func validIAMName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

// ---- policies ----

func (s *Store) CreateIAMPolicy(p IAMPolicy) (IAMPolicy, error) {
	if !validIAMName(p.Name) {
		return p, ErrIAMInvalid
	}
	if _, err := ParsePolicy(p.Document); err != nil {
		return p, err
	}
	if _, err := s.GetIAMPolicy(p.Name); err == nil {
		return p, ErrIAMExists
	}
	p.Created = time.Now().UTC()
	if err := s.putIAM(string(iamKey("policy", p.Name)), p); err != nil {
		return p, ErrIAMExists
	}
	return p, nil
}

func (s *Store) GetIAMPolicy(name string) (IAMPolicy, error) {
	var p IAMPolicy
	err := s.getIAM(string(iamKey("policy", name)), &p)
	return p, err
}

func (s *Store) ListIAMPolicies() ([]IAMPolicy, error) {
	var out []IAMPolicy
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bktIAM).ForEach(func(k, v []byte) error {
			if strings.HasPrefix(string(k), "policy:") {
				var p IAMPolicy
				if json.Unmarshal(v, &p) == nil {
					out = append(out, p)
				}
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (s *Store) DeleteIAMPolicy(name string) error {
	return s.deleteIAM(string(iamKey("policy", name)))
}

// ---- users ----

func (s *Store) CreateIAMUser(u IAMUser) (IAMUser, error) {
	if !validIAMName(u.Name) {
		return u, ErrIAMInvalid
	}
	if _, err := s.GetIAMUser(u.Name); err == nil {
		return u, ErrIAMExists
	}
	for _, p := range u.Policies {
		if _, err := s.GetIAMPolicy(p); err != nil {
			return u, err
		}
	}
	for _, g := range u.Groups {
		if _, err := s.GetIAMGroup(g); err != nil {
			return u, err
		}
	}
	u.Created = time.Now().UTC()
	if err := s.putIAM(string(iamKey("user", u.Name)), u); err != nil {
		return u, err
	}
	return u, nil
}

func (s *Store) GetIAMUser(name string) (IAMUser, error) {
	var u IAMUser
	err := s.getIAM(string(iamKey("user", name)), &u)
	return u, err
}

func (s *Store) ListIAMUsers() ([]IAMUser, error) {
	var out []IAMUser
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bktIAM).ForEach(func(k, v []byte) error {
			if strings.HasPrefix(string(k), "user:") {
				var u IAMUser
				if json.Unmarshal(v, &u) == nil {
					out = append(out, u)
				}
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (s *Store) DeleteIAMUser(name string) error {
	return s.deleteIAM(string(iamKey("user", name)))
}

func (s *Store) mergePolicyDocs(names []string) (string, error) {
	var stmts []PolicyStatement
	for _, n := range names {
		p, err := s.GetIAMPolicy(n)
		if err != nil {
			return "", err
		}
		doc, err := ParsePolicy(p.Document)
		if err != nil {
			return "", err
		}
		stmts = append(stmts, doc.Statement...)
	}
	if len(stmts) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(PolicyDocument{Version: "2012-10-17", Statement: stmts})
	return string(raw), err
}

// ---- roles & STS ----

func (s *Store) CreateIAMRole(r IAMRole) (IAMRole, error) {
	if !validIAMName(r.Name) {
		return r, ErrIAMInvalid
	}
	if _, err := s.GetIAMRole(r.Name); err == nil {
		return r, ErrIAMExists
	}
	for _, p := range r.Policies {
		if _, err := s.GetIAMPolicy(p); err != nil {
			return r, err
		}
	}
	r.Created = time.Now().UTC()
	if err := s.putIAM(string(iamKey("role", r.Name)), r); err != nil {
		return r, err
	}
	return r, nil
}

func (s *Store) GetIAMRole(name string) (IAMRole, error) {
	var r IAMRole
	err := s.getIAM(string(iamKey("role", name)), &r)
	return r, err
}

func (s *Store) ListIAMRoles() ([]IAMRole, error) {
	var out []IAMRole
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bktIAM).ForEach(func(k, v []byte) error {
			if strings.HasPrefix(string(k), "role:") {
				var r IAMRole
				if json.Unmarshal(v, &r) == nil {
					out = append(out, r)
				}
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (s *Store) DeleteIAMRole(name string) error {
	return s.deleteIAM(string(iamKey("role", name)))
}

// AssumeRole creates temporary credentials for a role. Duration is clamped to
// 15 minutes .. 12 hours (default 1 hour).
func (s *Store) AssumeRole(roleName, sessionName string, duration time.Duration) (APIKey, error) {
	role, err := s.GetIAMRole(roleName)
	if err != nil {
		return APIKey{}, err
	}
	policy, err := s.mergePolicyDocs(role.Policies)
	if err != nil {
		return APIKey{}, err
	}
	if duration < 15*time.Minute {
		duration = time.Hour
	}
	if duration > 12*time.Hour {
		duration = 12 * time.Hour
	}
	if sessionName == "" {
		sessionName = "session"
	}
	now := time.Now().UTC()
	exp := now.Add(duration)
	k := APIKey{
		AccessKey:    "ASIA" + strings.ToUpper(randomID(8)),
		SecretKey:    randomID(20),
		Label:        "sts:" + roleName,
		Created:      now,
		Enabled:      true,
		Tenant:       role.Tenant,
		Policy:       policy,
		Owner:        sessionName,
		RoleName:     roleName,
		SessionToken: randomID(32),
		ExpiresAt:    &exp,
	}
	raw, _ := json.Marshal(k)
	err = s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bktKeys).Put([]byte(k.AccessKey), raw)
	})
	return k, err
}

// CreateKeyEx creates a key with tenant/policy/owner metadata.
func (s *Store) CreateKeyEx(label, tenant, policy, owner string, buckets []string, readOnly bool) (APIKey, error) {
	if tenant == "" {
		tenant = "default"
	}
	if policy != "" {
		if _, err := ParsePolicy(policy); err != nil {
			return APIKey{}, err
		}
	}
	k, err := s.CreateKeyScoped(label, buckets, readOnly)
	if err != nil {
		return k, err
	}
	if err := s.UpdateKeyMeta(k.AccessKey, tenant, policy, owner, "", "", nil); err != nil {
		return k, err
	}
	return s.GetKey(k.AccessKey)
}

// UpdateKeyMeta patches optional fields of a stored key.
func (s *Store) UpdateKeyMeta(access, tenant, policy, owner, roleName, sessionToken string, expires *time.Time) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bktKeys)
		raw := b.Get([]byte(access))
		if raw == nil {
			return ErrKeyNotFound
		}
		k, err := decode[APIKey](raw)
		if err != nil {
			return err
		}
		if tenant != "" {
			k.Tenant = tenant
		}
		if policy != "" {
			k.Policy = policy
		}
		if owner != "" {
			k.Owner = owner
		}
		if roleName != "" {
			k.RoleName = roleName
		}
		if sessionToken != "" {
			k.SessionToken = sessionToken
		}
		if expires != nil {
			k.ExpiresAt = expires
		}
		out, err := json.Marshal(k)
		if err != nil {
			return err
		}
		return b.Put([]byte(access), out)
	})
}
