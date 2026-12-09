package memhttp

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"driftguard/internal/sandbox"
)

func TestMain(m *testing.M) { sandbox.Main(m) }

func TestServesInMemory(t *testing.T) {
	s := New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Path", r.URL.Path)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("echo:" + string(b)))
	}))
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, s.URL+"/v1/x?q=1", strings.NewReader("hi"))
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated || string(body) != "echo:hi" || resp.Header.Get("X-Path") != "/v1/x" {
		t.Fatalf("got %d %q %q", resp.StatusCode, body, resp.Header.Get("X-Path"))
	}
}

func TestRefusesRealHosts(t *testing.T) {
	s := New(http.NotFoundHandler())
	for _, u := range []string{"https://api.github.com/x", "https://api.anthropic.com/v1/messages", "http://169.254.169.254/latest/meta-data/"} {
		if _, err := s.Client().Get(u); err == nil {
			t.Errorf("request to %s was not refused", u)
		}
	}
}
