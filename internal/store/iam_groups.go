package store

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

func (s *Store) CreateIAMGroup(g IAMGroup) (IAMGroup, error) {
	if !validIAMName(g.Name) {
		return g, ErrIAMInvalid
	}
	if _, err := s.GetIAMGroup(g.Name); err == nil {
		return g, ErrIAMExists
	}
	for _, p := range g.Policies {
		if _, err := s.GetIAMPolicy(p); err != nil {
			return g, err
		}
	}
	g.Created = time.Now().UTC()
	if err := s.putIAM(string(iamKey("group", g.Name)), g); err != nil {
		return g, err
	}
	return g, nil
}

func (s *Store) GetIAMGroup(name string) (IAMGroup, error) {
	var g IAMGroup
	err := s.getIAM(string(iamKey("group", name)), &g)
	return g, err
}

func (s *Store) ListIAMGroups() ([]IAMGroup, error) {
	var out []IAMGroup
	err := s.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bktIAM).ForEach(func(k, v []byte) error {
			if strings.HasPrefix(string(k), "group:") {
				var g IAMGroup
				if json.Unmarshal(v, &g) == nil {
					out = append(out, g)
				}
			}
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

// DeleteIAMGroup refuses removal while any IAM user still references it.
func (s *Store) DeleteIAMGroup(name string) error {
	if _, err := s.GetIAMGroup(name); err != nil {
		return err
	}
	users, err := s.ListIAMUsers()
	if err != nil {
		return err
	}
	for _, u := range users {
		for _, g := range u.Groups {
			if g == name {
				return ErrIAMInvalid
			}
		}
	}
	return s.deleteIAM(string(iamKey("group", name)))
}

// UpdateIAMUser patches a user's enabled flag, policies and groups.
func (s *Store) UpdateIAMUser(name string, enabled *bool, policies, groups *[]string) (IAMUser, error) {
	u, err := s.GetIAMUser(name)
	if err != nil {
		return u, err
	}
	if policies != nil {
		for _, p := range *policies {
			if _, err := s.GetIAMPolicy(p); err != nil {
				return u, err
			}
		}
		u.Policies = *policies
	}
	if groups != nil {
		for _, g := range *groups {
			if _, err := s.GetIAMGroup(g); err != nil {
				return u, err
			}
		}
		u.Groups = *groups
	}
	if enabled != nil {
		u.Enabled = *enabled
	}
	if err := s.putIAM(string(iamKey("user", name)), u); err != nil {
		return u, err
	}
	return u, nil
}

// EffectiveUserPolicy merges a user's own policies with those of its groups.
func (s *Store) EffectiveUserPolicy(name string) (string, error) {
	u, err := s.GetIAMUser(name)
	if err != nil {
		return "", err
	}
	names := append([]string{}, u.Policies...)
	for _, gname := range u.Groups {
		g, err := s.GetIAMGroup(gname)
		if err != nil {
			return "", err
		}
		names = append(names, g.Policies...)
	}
	return s.mergePolicyDocs(names)
}

// MergePolicyNames combines the named IAM policies into one JSON document.
func (s *Store) MergePolicyNames(names []string) (string, error) {
	return s.mergePolicyDocs(names)
}

// CreateKeyForIAMUser issues a scoped access key governed by the user's merged
// policies. Disabled users cannot receive credentials.
func (s *Store) CreateKeyForIAMUser(label, userName string, buckets []string, readOnly bool) (APIKey, error) {
	u, err := s.GetIAMUser(userName)
	if err != nil {
		return APIKey{}, err
	}
	if !u.Enabled {
		return APIKey{}, ErrIAMDenied
	}
	policy, err := s.EffectiveUserPolicy(userName)
	if err != nil {
		return APIKey{}, err
	}
	tenant := u.Tenant
	if tenant == "" {
		tenant = "default"
	}
	return s.CreateKeyEx(label, tenant, policy, userName, buckets, readOnly)
}
