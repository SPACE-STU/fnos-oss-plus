package auth

import "testing"

func TestHashAndVerifyPassword(t *testing.T) {
	h, err := HashPassword("s3cret-passphrase")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if !VerifyPassword(h, "s3cret-passphrase") {
		t.Fatal("expected password to verify")
	}
	if VerifyPassword(h, "wrong") {
		t.Fatal("wrong password must not verify")
	}
	if VerifyPassword("plain-text", "plain-text") {
		t.Fatal("malformed hash must not verify")
	}
}
