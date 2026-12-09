package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sampleEvent() Event {
	return Event{
		Root:  "/repo",
		Units: 2,
		Findings: []Finding{
			{Unit: ".", Address: "aws_instance.web", Kind: "managed-changed", Severity: "medium", Status: "new"},
		},
	}
}

func TestSlackSendPostsText(t *testing.T) {
	var got struct {
		Text string `json:"text"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	if err := NewSlack(srv.URL).Send(context.Background(), sampleEvent()); err != nil {
		t.Fatalf("send: %v", err)
	}
	if !strings.Contains(got.Text, "aws_instance.web") || !strings.Contains(got.Text, "new") {
		t.Errorf("slack text missing summary: %q", got.Text)
	}
}

func TestSlackNon2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	if err := NewSlack(srv.URL).Send(context.Background(), sampleEvent()); err == nil {
		t.Error("expected error on 5xx")
	}
}

func TestWebhookSignsBody(t *testing.T) {
	const secret = "s3cr3t"
	var rawBody []byte
	var sig string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ = io.ReadAll(r.Body)
		sig = r.Header.Get(SignatureHeader)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	if err := NewWebhook(srv.URL, secret).Send(context.Background(), sampleEvent()); err != nil {
		t.Fatalf("send: %v", err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(rawBody)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if sig != want {
		t.Errorf("signature = %q, want %q", sig, want)
	}
}

// TestPayloadCarriesNoValues is the egress guardrail: the serialized webhook
// body must contain only the structural summary keys — never attribute values.
func TestPayloadCarriesNoValues(t *testing.T) {
	body, _ := json.Marshal(sampleEvent())
	for _, forbidden := range []string{"before", "after", "\"value\"", "sensitive"} {
		if strings.Contains(strings.ToLower(string(body)), forbidden) {
			t.Errorf("event payload unexpectedly contains %q: %s", forbidden, body)
		}
	}
}
