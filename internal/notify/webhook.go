package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
)

// SignatureHeader carries the HMAC-SHA256 signature of a webhook body so the
// receiver can verify authenticity.
const SignatureHeader = "X-DriftGuard-Signature"

// webhook POSTs the event as JSON to a generic endpoint, optionally signing the
// body with an HMAC-SHA256 secret.
type webhook struct {
	url    string
	secret string
	c      *http.Client
}

// NewWebhook returns a generic webhook sink. When secret is non-empty the body
// is signed and the signature sent in SignatureHeader as "sha256=<hex>".
func NewWebhook(url, secret string) Sink {
	return &webhook{url: url, secret: secret, c: httpClient()}
}

func (w *webhook) Name() string { return "webhook" }

func (w *webhook) Send(ctx context.Context, ev Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if w.secret != "" {
		mac := hmac.New(sha256.New, []byte(w.secret))
		mac.Write(body)
		req.Header.Set(SignatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := w.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned status %d", resp.StatusCode)
	}
	return nil
}
