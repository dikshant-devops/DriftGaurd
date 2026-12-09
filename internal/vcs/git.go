// Package vcs is the minimal git wrapper the `ci` command uses to put a drift
// fix on a branch: create branch, stage the edited files, commit, push. Every
// invocation is allowlisted; history is never rewritten (no force-push, reset,
// rebase, or branch deletion).
package vcs

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Git runs git in a working tree.
type Git struct {
	Dir string
	Env []string // extra env (e.g. GIT_AUTHOR_NAME); appended to the process env
}

var allowedGit = map[string]bool{
	"rev-parse": true, "status": true, "switch": true, "add": true, "commit": true,
	"push": true, "remote": true, "diff": true, "config": true, "log": true,
}

// CheckGitArgs validates a git invocation against the allowlist.
func CheckGitArgs(args []string) error {
	if len(args) == 0 || !allowedGit[args[0]] {
		return fmt.Errorf("git %s is not allowlisted", strings.Join(args, " "))
	}
	for _, a := range args {
		switch {
		case a == "--force" || a == "-f" || a == "--force-with-lease" || strings.HasPrefix(a, "--force-with-lease=") || a == "--mirror" || a == "--delete" || a == "-d" || a == "-D":
			return fmt.Errorf("git %s: destructive flag %q is not allowed", args[0], a)
		case args[0] == "push" && strings.HasPrefix(a, "+"):
			return fmt.Errorf("git push: forced refspec %q is not allowed", a)
		case args[0] == "push" && strings.HasPrefix(a, ":"):
			return fmt.Errorf("git push: deleting refspec %q is not allowed", a)
		}
	}
	if args[0] == "remote" && (len(args) < 2 || args[1] != "get-url") {
		return fmt.Errorf("git remote: only get-url is allowed")
	}
	if args[0] == "config" && (len(args) < 2 || args[1] != "--get") {
		return fmt.Errorf("git config: only --get is allowed")
	}
	if args[0] == "switch" && (len(args) < 3 || args[1] != "-c") {
		return fmt.Errorf("git switch: only 'switch -c NEW' is allowed")
	}
	return nil
}

func (g *Git) run(ctx context.Context, args ...string) (string, error) {
	if err := CheckGitArgs(args); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = g.Dir
	if len(g.Env) > 0 {
		cmd.Env = append(cmd.Environ(), g.Env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	// Trim only trailing whitespace: porcelain status lines start with a
	// significant space (" M file"), so a leading trim would corrupt paths.
	return strings.TrimRight(stdout.String(), " \t\r\n"), nil
}

// Root returns the repository top-level dir.
func (g *Git) Root(ctx context.Context) (string, error) {
	return g.run(ctx, "rev-parse", "--show-toplevel")
}

// Branch returns the current branch name.
func (g *Git) Branch(ctx context.Context) (string, error) {
	return g.run(ctx, "rev-parse", "--abbrev-ref", "HEAD")
}

// RemoteURL returns the URL of a remote.
func (g *Git) RemoteURL(ctx context.Context, remote string) (string, error) {
	return g.run(ctx, "remote", "get-url", remote)
}

// Changed lists modified/added/untracked paths (repo-relative), excluding
// DriftGuard's own state dir.
func (g *Git) Changed(ctx context.Context) ([]string, error) {
	out, err := g.run(ctx, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		p := strings.TrimSpace(line[3:])
		if i := strings.Index(p, " -> "); i >= 0 {
			p = p[i+4:]
		}
		p = strings.Trim(p, `"`)
		if p == "" || strings.HasPrefix(p, ".driftguard/") || p == ".driftguard" {
			continue
		}
		files = append(files, p)
	}
	sort.Strings(files)
	return files, nil
}

// CreateBranch creates and switches to a new branch.
func (g *Git) CreateBranch(ctx context.Context, name string) error {
	if !ValidBranch(name) {
		return fmt.Errorf("invalid branch name %q", name)
	}
	_, err := g.run(ctx, "switch", "-c", name)
	return err
}

// CommitFiles stages exactly files and commits them.
func (g *Git) CommitFiles(ctx context.Context, files []string, message string) error {
	if len(files) == 0 {
		return fmt.Errorf("nothing to commit")
	}
	args := append([]string{"add", "--"}, files...)
	if _, err := g.run(ctx, args...); err != nil {
		return err
	}
	_, err := g.run(ctx, "commit", "-m", message, "--")
	return err
}

// Push pushes branch to remote (never forced).
func (g *Git) Push(ctx context.Context, remote, branch string) error {
	_, err := g.run(ctx, "push", "--set-upstream", remote, branch)
	return err
}

var reBranch = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,200}$`)

// ValidBranch reports whether name is a safe branch name.
func ValidBranch(name string) bool {
	return reBranch.MatchString(name) && !strings.Contains(name, "..") && !strings.HasSuffix(name, "/") &&
		!strings.HasSuffix(name, ".lock") && !strings.Contains(name, "//")
}

// SanitizeRef turns an env/component into a branch-safe segment.
func SanitizeRef(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	for strings.Contains(out, "--") {
		out = strings.ReplaceAll(out, "--", "-")
	}
	if out == "" {
		out = "all"
	}
	return out
}

// ConfigGet reads a git config value ("" if unset).
func (g *Git) ConfigGet(ctx context.Context, key string) (string, error) {
	return g.run(ctx, "config", "--get", key)
}

// ChangedSince lists files (repo-relative to dir) changed between ref and the
// working tree: committed changes in ref...HEAD plus uncommitted ones.
func (g *Git) ChangedSince(ctx context.Context, ref string) ([]string, error) {
	if strings.HasPrefix(ref, "-") {
		return nil, fmt.Errorf("invalid ref %q", ref)
	}
	top, err := g.Root(ctx)
	if err != nil {
		return nil, err
	}
	out, err := g.run(ctx, "diff", "--name-only", ref+"...HEAD", "--")
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			set[l] = true
		}
	}
	work, err := g.Changed(ctx)
	if err != nil {
		return nil, err
	}
	// Changed() is relative to the git top level too (porcelain paths).
	for _, f := range work {
		set[f] = true
	}
	// Re-base from the git top level onto g.Dir.
	prefix, err := filepath.Rel(top, g.Dir)
	if err != nil {
		return nil, err
	}
	prefix = filepath.ToSlash(prefix)
	var files []string
	for f := range set {
		switch {
		case prefix == ".":
			files = append(files, f)
		case strings.HasPrefix(f, prefix+"/"):
			files = append(files, strings.TrimPrefix(f, prefix+"/"))
		}
	}
	sort.Strings(files)
	return files, nil
}
