package forge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"driftguard/internal/sandbox/memhttp"
)

func TestParseRemoteAndDetect(t *testing.T) {
	cases := map[string]Repo{
		"git@github.com:dikshant-devops/DriftGaurd.git":       {"github.com", "dikshant-devops/DriftGaurd"},
		"https://github.com/acme/infra":                       {"github.com", "acme/infra"},
		"ssh://git@gitlab.example.com:2222/grp/sub/infra.git": {"gitlab.example.com", "grp/sub/infra"},
		"git@github-personal:acme/infra.git":                  {"github-personal", "acme/infra"},
	}
	for in, want := range cases {
		got, err := ParseRemote(in)
		if err != nil || got != want {
			t.Errorf("ParseRemote(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	if k, _ := Detect("auto", Repo{Host: "gitlab.example.com"}); k != "gitlab" {
		t.Error("gitlab host not detected")
	}
	if k, _ := Detect("auto", Repo{Host: "github-personal"}); k != "github" {
		t.Error("github ssh alias not detected")
	}
	if _, err := Detect("auto", Repo{Host: "git.internal"}); err == nil {
		t.Error("unknown host must require --forge")
	}
	if _, err := New("github", Repo{}); err != ErrOffline {
		t.Errorf("New must refuse offline, got %v", err)
	}
}

func TestGitHubCreatesThenUpdates(t *testing.T) {
	var created map[string]any
	open := false
	srv := memhttp.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/infra/pulls":
			if r.URL.Query().Get("head") != "acme:driftguard/prod/vpc/1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if open {
				_, _ = io.WriteString(w, `[{"number":7,"html_url":"https://github.com/acme/infra/pull/7"}]`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/infra/pulls":
			_ = json.NewDecoder(r.Body).Decode(&created)
			open = true
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"number":7,"html_url":"https://github.com/acme/infra/pull/7"}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/infra/pulls/7":
			_, _ = io.WriteString(w, `{"html_url":"https://github.com/acme/infra/pull/7"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	g := &GitHub{API: srv.URL, Repo: "acme/infra", Token: "ghs_test", HTTP: srv.Client()}
	pr := PR{Title: "t", Body: "b", Head: "driftguard/prod/vpc/1", Base: "master"}
	res, err := g.Open(context.Background(), pr)
	if err != nil || res.Number != 7 || res.Updated {
		t.Fatalf("create: %+v %v", res, err)
	}
	if created["base"] != "master" || created["head"] != "driftguard/prod/vpc/1" {
		t.Errorf("create payload = %v", created)
	}
	res, err = g.Open(context.Background(), pr)
	if err != nil || !res.Updated {
		t.Fatalf("second Open should update the existing PR: %+v %v", res, err)
	}
}

func TestGitLabDraftMR(t *testing.T) {
	var body map[string]any
	srv := memhttp.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "glpat-x" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !strings.Contains(r.URL.EscapedPath(), "/projects/grp%2Finfra/merge_requests") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"iid":3,"web_url":"https://gitlab.com/grp/infra/-/merge_requests/3"}`)
	}))
	g := &GitLab{API: srv.URL, Project: "grp/infra", Token: "glpat-x", HTTP: srv.Client()}
	res, err := g.Open(context.Background(), PR{Title: "fix", Head: "b", Base: "main", Draft: true})
	if err != nil || res.Number != 3 {
		t.Fatalf("%+v %v", res, err)
	}
	if body["title"] != "Draft: fix" || body["target_branch"] != "main" {
		t.Errorf("payload = %v", body)
	}
}
