package vcs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var testIdentity = []string{"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com"}

// gitSetup runs raw git for TEST SETUP only (init, remote add) — the product
// wrapper deliberately cannot do these.
func gitSetup(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), testIdentity...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// NewTestRepo creates a repo with one commit and a local bare remote "origin".
func newTestRepo(t *testing.T) (work, bare string) {
	t.Helper()
	bare = filepath.Join(t.TempDir(), "remote.git")
	gitSetup(t, t.TempDir(), "init", "--bare", "-b", "master", bare)
	work = t.TempDir()
	gitSetup(t, work, "init", "-b", "master")
	if err := os.WriteFile(filepath.Join(work, "main.tf"), []byte("# v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitSetup(t, work, "add", "main.tf")
	gitSetup(t, work, "commit", "-m", "init")
	gitSetup(t, work, "remote", "add", "origin", bare)
	gitSetup(t, work, "push", "origin", "master")
	return work, bare
}

func TestBranchCommitPushToLocalRemote(t *testing.T) {
	work, bare := newTestRepo(t)
	ctx := context.Background()
	g := &Git{Dir: work, Env: testIdentity}
	if err := os.WriteFile(filepath.Join(work, "main.tf"), []byte("# v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(work, ".driftguard"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(work, ".driftguard", "graph.json"), []byte("{}"), 0o644)
	files, err := g.Changed(ctx)
	if err != nil || len(files) != 1 || files[0] != "main.tf" {
		t.Fatalf("Changed = %v, %v (DriftGuard state must be excluded)", files, err)
	}
	if b, _ := g.Branch(ctx); b != "master" {
		t.Fatalf("branch = %q", b)
	}
	if err := g.CreateBranch(ctx, "driftguard/prod/vpc/20261210-120000"); err != nil {
		t.Fatal(err)
	}
	if err := g.CommitFiles(ctx, files, "fix drift"); err != nil {
		t.Fatal(err)
	}
	if err := g.Push(ctx, "origin", "driftguard/prod/vpc/20261210-120000"); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "--git-dir", bare, "log", "--format=%s %an", "driftguard/prod/vpc/20261210-120000").Output()
	if err != nil || !strings.HasPrefix(string(out), "fix drift Test") {
		t.Fatalf("remote branch log = %q, %v", out, err)
	}
	if u, _ := g.RemoteURL(ctx, "origin"); u != bare {
		t.Errorf("remote url = %q", u)
	}
}

func TestGitAllowlistBlocksHistoryRewrites(t *testing.T) {
	bad := [][]string{
		{"push", "--force", "origin", "x"}, {"push", "-f"}, {"push", "origin", "+x"}, {"push", "origin", ":x"},
		{"push", "--force-with-lease=x"}, {"reset", "--hard"}, {"rebase", "master"}, {"branch", "-D", "x"},
		{"remote", "add", "evil", "url"}, {"config", "user.name", "x"}, {"switch", "master"}, {"clean", "-fdx"},
	}
	for _, a := range bad {
		if err := CheckGitArgs(a); err == nil {
			t.Errorf("git allowlist accepted %v", a)
		}
	}
}

func TestBranchNames(t *testing.T) {
	if !ValidBranch("driftguard/prod/network-vpc/20261210-120000") || ValidBranch("a..b") || ValidBranch("-x") || ValidBranch("x.lock") {
		t.Error("ValidBranch")
	}
	if got := SanitizeRef("Network/VPC (us-east-1)"); got != "network-vpc-us-east-1" {
		t.Errorf("SanitizeRef = %q", got)
	}
}
