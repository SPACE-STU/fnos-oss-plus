package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIAMGroupPoliciesAndKeyIssuance(t *testing.T) {
	st := newTestStore(t)
	doc := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::b/*"]}]}`
	if _, err := st.CreateIAMPolicy(IAMPolicy{Name: "readonly", Document: doc}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateIAMGroup(IAMGroup{Name: "readers", Policies: []string{"readonly"}}); err != nil {
		t.Fatal(err)
	}
	u, err := st.CreateIAMUser(IAMUser{Name: "alice", Enabled: true, Groups: []string{"readers"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteIAMGroup("readers"); err == nil {
		t.Fatal("deleting a referenced group must fail")
	}
	k, err := st.CreateKeyForIAMUser("k", u.Name, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(k.Policy), &parsed); err != nil {
		t.Fatalf("key policy is not JSON: %v", err)
	}
	if !strings.Contains(k.Policy, "s3:GetObject") || k.Owner != "alice" {
		t.Fatalf("unexpected key: %+v", k)
	}
	ok, err := PolicyAllows(k.Policy, "s3:GetObject", "arn:aws:s3:::b/x")
	if err != nil || !ok {
		t.Fatalf("group policy should allow GetObject: ok=%v err=%v", ok, err)
	}
	no, _ := PolicyAllows(k.Policy, "s3:PutObject", "arn:aws:s3:::b/x")
	if no {
		t.Fatal("group policy must not allow PutObject")
	}
	disabled := false
	if _, err := st.UpdateIAMUser("alice", &disabled, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateKeyForIAMUser("k2", "alice", nil, false); err == nil {
		t.Fatal("disabled user must not get keys")
	}
	empty := []string{}
	if _, err := st.UpdateIAMUser("alice", nil, nil, &empty); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteIAMGroup("readers"); err != nil {
		t.Fatalf("unused group delete failed: %v", err)
	}
}
