package llm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// ollama talks to a local Ollama server over its HTTP API. No third-party
// dependency and no API key — ideal for air-gapped/offline use.
type ollama struct {
	model   string
	baseURL string
	hc      *http.Client
}

func newOllama(model, baseURL string) *ollama {
	if baseURL == "" {
		baseURL = "http://localhost:11434"
	}
	if model == "" {
		model = "llama3.1"
	}
	return &ollama{
		model:   model,
		baseURL: baseURL,
		hc:      newHTTPClient(),
	}
}

func (o *ollama) Name() string { return "ollama" }

func (o *ollama) Suggest(ctx context.Context, req Request) (Suggestion, error) {
	text, err := o.Complete(ctx, req)
	if err != nil {
		return Suggestion{}, err
	}
	return parseSuggestion(text), nil
}

func (o *ollama) Complete(ctx context.Context, req Request) (string, error) {
	payload := map[string]any{
		"model":  o.model,
		"stream": false,
		"format": "json",
		"messages": []map[string]string{
			{"role": "system", "content": req.System},
			{"role": "user", "content": req.Prompt},
		},
	}
	body, _ := json.Marshal(payload)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := o.hc.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("ollama request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ollama returned status %d", resp.StatusCode)
	}

	var out struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("decoding ollama response: %w", err)
	}
	return out.Message.Content, nil
}

// newHTTPClient returns an HTTP client with a TLS floor and sane timeout,
// shared by the net/http-based providers. It is a variable so tests can
// substitute an in-memory transport (internal/sandbox/memhttp).
var newHTTPClient = defaultHTTPClient

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 120 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		},
	}
}
