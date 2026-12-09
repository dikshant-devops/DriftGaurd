package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"strings"
	"testing"
)

func TestGitHubPostsComment(t *testing.T) {
	var gotPath, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	sink := NewGitHub(srv.URL, "acme/infra", "42", "ghp_token")
	if err := sink.Send(context.Background(), sampleEvent()); err != nil {
		t.Fatalf("send: %v", err)
	}
	if gotPath != "/repos/acme/infra/issues/42/comments" {
		t.Errorf("path = %q", gotPath)
	}
	if gotAuth != "Bearer ghp_token" {
		t.Errorf("auth = %q", gotAuth)
	}
	if !strings.Contains(gotBody, "aws_instance.web") {
		t.Errorf("body missing summary: %q", gotBody)
	}
}

func TestGitHubNon2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	if err := NewGitHub(srv.URL, "a/b", "1", "t").Send(context.Background(), sampleEvent()); err == nil {
		t.Error("expected error on 401")
	}
}

func TestEmailBuildsAndSends(t *testing.T) {
	var gotAddr, gotFrom string
	var gotTo []string
	var gotMsg []byte
	e := &email{
		addr: "smtp.example.com:587",
		from: "drift@example.com",
		to:   []string{"team@example.com"},
		send: func(addr string, a smtp.Auth, from string, to []string, msg []byte) error {
			gotAddr, gotFrom, gotTo, gotMsg = addr, from, to, msg
			return nil
		},
	}
	if err := e.Send(context.Background(), sampleEvent()); err != nil {
		t.Fatalf("send: %v", err)
	}
	if gotAddr != "smtp.example.com:587" || gotFrom != "drift@example.com" || len(gotTo) != 1 {
		t.Errorf("send args wrong: addr=%q from=%q to=%v", gotAddr, gotFrom, gotTo)
	}
	msg := string(gotMsg)
	for _, want := range []string{"Subject: DriftGuard", "team@example.com", "aws_instance.web"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}
}
