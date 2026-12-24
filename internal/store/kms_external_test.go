package store

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestExternalKMSEnvelopeEncryption(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hsm-token" {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		var req map[string]string
		json.NewDecoder(r.Body).Decode(&req)
		switch r.URL.Path {
		case "/encrypt":
			plain, _ := base64.StdEncoding.DecodeString(req["plaintext"])
			wrapped := append([]byte("hsm:"), plain...)
			json.NewEncoder(w).Encode(map[string]string{"ciphertextBlob": base64.StdEncoding.EncodeToString(wrapped)})
		case "/decrypt":
			wrapped, _ := base64.StdEncoding.DecodeString(req["ciphertextBlob"])
			if !bytes.HasPrefix(wrapped, []byte("hsm:")) {
				http.Error(w, "bad blob", http.StatusBadRequest)
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"plaintext": base64.StdEncoding.EncodeToString(wrapped[4:])})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	st := newTestStore(t)
	st.SaveSettings(Settings{
		ExternalKMSEndpoint: srv.URL, ExternalKMSToken: "hsm-token", ExternalKMSKeyID: "hsm-key-1",
	})
	if _, err := st.CreateBucket("kmsb"); err != nil {
		t.Fatal(err)
	}
	payload := []byte("top secret envelope encrypted payload-0123456789")
	tmp, _ := st.TempFile()
	tmp.Write(payload)
	tmp.Close()
	meta := Object{Key: "secret.txt", Size: int64(len(payload)), ETag: "e", ModTime: time.Now().UTC(), SSE: "aws:kms", SSEKeyID: "hsm-key-1"}
	if err := st.SaveObjectFile("kmsb", meta, tmp.Name()); err != nil {
		t.Fatalf("save: %v", err)
	}
	saved, err := st.GetObject("kmsb", "secret.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.WrappedKey) == 0 || !bytes.HasPrefix(saved.WrappedKey, []byte("hsm:")) {
		t.Fatalf("expected externally wrapped DEK, got %q", saved.WrappedKey)
	}
	onDisk, _ := os.ReadFile(st.blobPath("kmsb", "secret.txt"))
	if bytes.Contains(onDisk, []byte("top secret")) {
		t.Fatal("plaintext leaked to disk")
	}
	f, _, err := st.OpenObject("kmsb", "secret.txt")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	data, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(data, payload) {
		t.Fatalf("round-trip mismatch: %q", data)
	}
	if !strings.Contains(saved.ErasureID+"", "") && len(saved.ErasureID) > 0 {
		t.Log("unexpected erasure id")
	}
}
