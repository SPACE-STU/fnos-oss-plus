package s3

import (
	"crypto/md5"
	"encoding/base64"
	"net/http"
)

// parseCustomerKey validates the SSE-C headers. It returns a nil key when no
// SSE-C header was supplied. The derived MD5 is the canonical response value.
func parseCustomerKey(alg, keyB64, md5B64 string) ([]byte, string, error) {
	if alg == "" && keyB64 == "" && md5B64 == "" {
		return nil, "", nil
	}
	if alg != "AES256" {
		return nil, "", errInvalidArgument.withMessage("The customer-provided encryption algorithm must be AES256.")
	}
	if keyB64 == "" {
		return nil, "", errInvalidArgument.withMessage("The x-amz-server-side-encryption-customer-key header is required.")
	}
	key, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil || len(key) != 32 {
		return nil, "", errInvalidArgument.withMessage("The customer-provided encryption key must be a base64-encoded 256-bit key.")
	}
	sum := md5.Sum(key)
	want := base64.StdEncoding.EncodeToString(sum[:])
	if md5B64 == "" {
		return nil, "", errInvalidArgument.withMessage("The x-amz-server-side-encryption-customer-key-MD5 header is required.")
	}
	if md5B64 != want {
		return nil, "", errInvalidArgument.withMessage("The calculated MD5 hash of the key did not match the hash that was provided.")
	}
	return key, want, nil
}

func customerKeyFromRequest(r *http.Request) ([]byte, string, error) {
	return parseCustomerKey(
		r.Header.Get("x-amz-server-side-encryption-customer-algorithm"),
		r.Header.Get("x-amz-server-side-encryption-customer-key"),
		r.Header.Get("x-amz-server-side-encryption-customer-key-MD5"),
	)
}

func copySourceCustomerKey(r *http.Request) ([]byte, string, error) {
	return parseCustomerKey(
		r.Header.Get("x-amz-copy-source-server-side-encryption-customer-algorithm"),
		r.Header.Get("x-amz-copy-source-server-side-encryption-customer-key"),
		r.Header.Get("x-amz-copy-source-server-side-encryption-customer-key-MD5"),
	)
}
