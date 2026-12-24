package store

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// ErrExternalKMS indicates an external KMS/HSM operation failed.
var ErrExternalKMS = errors.New("external KMS request failed")

type externalKMSRequest struct {
	KeyID       string `json:"keyId"`
	Plaintext   string `json:"plaintext,omitempty"`
	Ciphertext  string `json:"ciphertext,omitempty"`
	CiphertextB string `json:"ciphertextBlob,omitempty"`
}

type externalKMSResponse struct {
	CiphertextBlob string `json:"ciphertextBlob"`
	Ciphertext     string `json:"ciphertext"`
	Plaintext      string `json:"plaintext"`
	DataKeyClear   string `json:"dataKeyPlaintext"`
}

// ExternalKMSAvailable reports whether an external KMS endpoint is configured.
// When it is, SSE-KMS requests that name ExternalKMSKeyID use envelope
// encryption: a per-object DEK is generated locally, wrapped by the external
// service (POST /encrypt) and only the wrapped key is stored with the object.
func (s *Store) externalKMS() (Settings, bool) {
	st, err := s.Settings()
	if err != nil || strings.TrimSpace(st.ExternalKMSEndpoint) == "" {
		return st, false
	}
	return st, true
}

func externalKeyID(st Settings, requested string) (string, bool) {
	ext := strings.TrimSpace(st.ExternalKMSKeyID)
	if ext == "" || strings.TrimSpace(st.ExternalKMSEndpoint) == "" {
		return "", false
	}
	if requested == "" || requested == ext || strings.EqualFold(requested, "external") {
		return ext, true
	}
	return requested, false
}

func (s *Store) externalKMSCall(st Settings, action string, payload externalKMSRequest) (externalKMSResponse, error) {
	var out externalKMSResponse
	body, _ := json.Marshal(payload)
	u := strings.TrimRight(strings.TrimSpace(st.ExternalKMSEndpoint), "/") + "/" + action
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return out, ErrExternalKMS
	}
	req.Header.Set("Content-Type", "application/json")
	if st.ExternalKMSToken != "" {
		req.Header.Set("Authorization", "Bearer "+st.ExternalKMSToken)
		req.Header.Set("X-OSS-KMS-Token", st.ExternalKMSToken)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrExternalKMS, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
		return out, fmt.Errorf("%w: HTTP %d", ErrExternalKMS, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("%w: %v", ErrExternalKMS, err)
	}
	return out, nil
}

// encryptFileExternal generates a DEK, wraps it with the external KMS and
// encrypts path with keys derived from the plaintext DEK.
func (s *Store) encryptFileExternal(path, keyID string) ([]byte, error) {
	st, ok := s.externalKMS()
	if !ok {
		return nil, ErrExternalKMS
	}
	dek := make([]byte, 32)
	if _, err := rand.Read(dek); err != nil {
		return nil, err
	}
	resp, err := s.externalKMSCall(st, "encrypt", externalKMSRequest{
		KeyID: keyID, Plaintext: base64.StdEncoding.EncodeToString(dek),
	})
	if err != nil {
		return nil, err
	}
	wrapped := resp.CiphertextBlob
	if wrapped == "" {
		wrapped = resp.Ciphertext
	}
	if wrapped == "" {
		return nil, fmt.Errorf("%w: empty ciphertext", ErrExternalKMS)
	}
	encKey, macKey := sseKeys(dek, "")
	if err := s.encryptFileWithKeys(path, encKey, macKey); err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(wrapped)
	if err != nil {
		return nil, fmt.Errorf("%w: bad ciphertext encoding", ErrExternalKMS)
	}
	return raw, nil
}

func (s *Store) decryptExternal(f *os.File, keyID string, wrapped []byte) (*os.File, error) {
	st, ok := s.externalKMS()
	if !ok {
		return nil, ErrExternalKMS
	}
	resp, err := s.externalKMSCall(st, "decrypt", externalKMSRequest{
		KeyID: keyID, CiphertextB: base64.StdEncoding.EncodeToString(wrapped),
	})
	if err != nil {
		return nil, err
	}
	plain := resp.Plaintext
	if plain == "" {
		plain = resp.DataKeyClear
	}
	if plain == "" {
		return nil, fmt.Errorf("%w: empty plaintext", ErrExternalKMS)
	}
	dek, err := base64.StdEncoding.DecodeString(plain)
	if err != nil || len(dek) != 32 {
		return nil, fmt.Errorf("%w: bad plaintext key", ErrExternalKMS)
	}
	encKey, macKey := sseKeys(dek, "")
	return s.decryptFileWithKeys(f, encKey, macKey)
}
