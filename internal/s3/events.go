package s3

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"fnososs/internal/audit"
	"io"
	"net/http"
	"time"
)

// emitWebhooks sends asynchronous JSON event notifications to all configured
// webhook URLs. Failures are logged by the HTTP server and never block S3.
func (s *Server) emitWebhooks(e audit.Entry) {
	settings, err := s.Store.Settings()
	if err != nil || len(settings.EventWebhookURLs) == 0 {
		return
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return
	}
	sig := ""
	if settings.EventWebhookSecret != "" {
		mac := hmac.New(sha256.New, []byte(settings.EventWebhookSecret))
		mac.Write(payload)
		sig = "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	for _, target := range settings.EventWebhookURLs {
		url := target
		go func() {
			req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "fnos-oss-events/1.0")
			req.Header.Set("X-OSS-Event", e.Action)
			if sig != "" {
				req.Header.Set("X-OSS-Signature", sig)
			}
			client := &http.Client{Timeout: 5 * time.Second}
			resp, err := client.Do(req)
			if err != nil {
				if s.Logger != nil {
					s.Logger.Warn("event webhook failed", "url", url, "error", err)
				}
				return
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode >= 300 && s.Logger != nil {
				s.Logger.Warn("event webhook non-2xx", "url", url, "status", resp.StatusCode)
			}
		}()
	}
}

var _ = fmt.Sprintf
