package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"driftguard/internal/forge"
	"driftguard/internal/sandbox/memhttp"
)

var ciIdentity = []string{"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com"}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), ciIdentity...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ciRepo: fixture committed to a git repo with a local bare "origin".
func ciRepo(t *testing.T) (root, bare string) {
	t.Helper()
	root = copyFixture(t, "tf-multienv")
	bare = filepath.Join(t.TempDir(), "remote.git")
	gitT(t, root, "init", "--bare", "-b", "master", bare)
	gitT(t, root, "init", "-b", "master")
	gitT(t, root, "add", ".")
	gitT(t, root, "commit", "-m", "init")
	gitT(t, root, "remote", "add", "origin", bare)
	gitT(t, root, "push", "origin", "master")
	return root, bare
}

func TestCIOpensPRForConvergedFix(t *testing.T) {
	root, bare := ciRepo(t)
	out, errOut := captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	useFakeRunner(t, fakeDriftRunner(t))
	prevNow := now
	now = func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = prevNow })

	var prReq map[string]any
	srv := memhttp.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, `[]`)
		case http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&prReq)
			_, _ = io.WriteString(w, `{"number":12,"html_url":"https://github.com/acme/infra/pull/12"}`)
		}
	}))
	prevForge := newForge
	newForge = func(kind string, r forge.Repo) (forge.Forge, error) {
		return &forge.GitHub{API: srv.URL, Repo: r.Path, Token: "t", HTTP: srv.Client()}, nil
	}
	t.Cleanup(func() { newForge = prevForge })
	out.Reset()

	err := runCI(context.Background(), []string{"--path", root, "--env", "dev", "--component", ".", "--pr",
		"--forge", "github", "--repo", "acme/infra", "--author-name", "Infra Bot", "--author-email", "bot@example.com"})
	if err != nil {
		t.Fatalf("ci: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "opened github PR #12") {
		t.Errorf("stdout:\n%s", out.String())
	}
	branch := "driftguard/dev/all/20261210-120000"
	if prReq["head"] != branch || prReq["base"] != "master" || prReq["draft"] != false {
		t.Errorf("PR request = %v", prReq)
	}
	body, _ := prReq["body"].(string)
	if !strings.Contains(body, "0 to add, 0 to change, 0 to destroy") || !strings.Contains(body, "environments/dev/terraform.tfvars") {
		t.Errorf("PR body:\n%s", body)
	}
	if strings.Contains(body, "t3.large") || strings.Contains(body, "t3.micro") {
		t.Errorf("PR body must not carry attribute values:\n%s", body)
	}
	// The pushed branch contains exactly the codified file, authored by the given identity, without AI attribution.
	files := gitT(t, root, "--git-dir", bare, "show", "--name-only", "--format=%an <%ae>%n%B", branch)
	if !strings.Contains(files, "Infra Bot <bot@example.com>") || !strings.Contains(files, "environments/dev/terraform.tfvars") ||
		strings.Contains(files, ".driftguard") || strings.Contains(strings.ToLower(files), "claude") {
		t.Errorf("pushed commit:\n%s", files)
	}
}

func TestCIRefusesDirtyTreeAndNeedsComponent(t *testing.T) {
	root, _ := ciRepo(t)
	captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	if err := runCI(context.Background(), []string{"--path", root, "--pr"}); err == nil || !strings.Contains(err.Error(), "--component") {
		t.Fatalf("want --component required, got %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "environments", "dev", "notes.tf"), []byte("# wip\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runCI(context.Background(), []string{"--path", root, "--component", ".", "--pr"}); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("want dirty-tree refusal, got %v", err)
	}
}
