package store

import (
	"testing"
)

func TestPolicyConditionKeys(t *testing.T) {
	doc := `{"Version":"2012-10-17","Statement":[
	 {"Effect":"Allow","Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::docs"],"Condition":{"StringLike":{"s3:prefix":["public/*","shared/*"]},"IpAddress":{"aws:SourceIp":["10.0.0.0/8"]}}},
	 {"Effect":"Deny","Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::docs"],"Condition":{"StringEquals":{"s3:prefix":["public/secret/"]}}}
	]}`
	cases := []struct {
		name, action, res string
		ctx               map[string]string
		want              bool
	}{
		{"allowed prefix+ip", "s3:ListBucket", "arn:aws:s3:::docs", map[string]string{"s3:prefix": "public/a", "aws:SourceIp": "10.1.2.3"}, true},
		{"wrong ip", "s3:ListBucket", "arn:aws:s3:::docs", map[string]string{"s3:prefix": "public/a", "aws:SourceIp": "192.168.1.1"}, false},
		{"prefix not listed", "s3:ListBucket", "arn:aws:s3:::docs", map[string]string{"s3:prefix": "private/a", "aws:SourceIp": "10.1.2.3"}, false},
		{"missing prefix", "s3:ListBucket", "arn:aws:s3:::docs", map[string]string{"aws:SourceIp": "10.1.2.3"}, false},
		{"explicit deny", "s3:ListBucket", "arn:aws:s3:::docs", map[string]string{"s3:prefix": "public/secret/", "aws:SourceIp": "10.1.2.3"}, false},
		{"other action unaffected", "s3:GetObject", "arn:aws:s3:::docs", nil, false},
	}
	for _, c := range cases {
		got, err := PolicyAllowsWithContext(doc, c.action, c.res, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	if ok, err := PolicyAllows(doc, "s3:ListBucket", "arn:aws:s3:::docs"); err != nil || ok {
		t.Fatalf("legacy no-context evaluation should not satisfy conditions: ok=%v err=%v", ok, err)
	}
	notIP := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::docs"],"Condition":{"NotIpAddress":{"aws:SourceIp":["10.0.0.0/8"]}}}]}`
	if ok, _ := PolicyAllowsWithContext(notIP, "s3:ListBucket", "arn:aws:s3:::docs", map[string]string{"aws:SourceIp": "10.1.1.1"}); ok {
		t.Error("NotIpAddress should block 10/8")
	}
	if ok, _ := PolicyAllowsWithContext(notIP, "s3:ListBucket", "arn:aws:s3:::docs", map[string]string{"aws:SourceIp": "192.168.0.5"}); !ok {
		t.Error("NotIpAddress should allow outside 10/8")
	}
}
