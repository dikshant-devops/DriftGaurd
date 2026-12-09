package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"driftguard/internal/forge"
	"driftguard/internal/resolve"
	"driftguard/internal/vcs"
)

func init() {
	register(&Command{
		Name:    "ci",
		Summary: "CI mode: drift-fix one component and open a GitHub/GitLab PR whose plan shows 0 changes",
		Run:     runCI,
	})
}

// newForge builds the code-host client; tests swap in an in-memory one.
var newForge = forge.New

// now is the clock for branch names; tests pin it.
var now = func() time.Time { return time.Now().UTC() }

func runCI(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("ci")
	var o CommonOpts
	bindCommon(fs, &o)
	opts := driftOpts{}
	bindSelector(fs, &opts.Sel)
	bindRunnerFlags(fs, &opts.RF)
	var importIDs stringSliceFlag
	bindDriftFlags(fs, &opts, &importIDs)
	var (
		openPR         bool
		base, remote   string
		forgeKind      string
		branchPrefix   string
		draftOnPartial bool
		authorName     string
		authorEmail    string
		repoOverride   string
	)
	fs.BoolVar(&openPR, "pr", false, "commit the fix to a new branch, push it, and open a pull/merge request")
	fs.StringVar(&base, "base", "", "target branch for the PR (default: the current branch)")
	fs.StringVar(&remote, "remote", "origin", "git remote to push to")
	fs.StringVar(&forgeKind, "forge", "auto", "code host: auto|github|gitlab")
	fs.StringVar(&branchPrefix, "branch-prefix", "driftguard", "prefix for the fix branch")
	fs.BoolVar(&draftOnPartial, "draft-on-partial", false, "open a DRAFT PR even if some drift could not be codified (default: no PR unless plan shows 0 changes)")
	fs.StringVar(&repoOverride, "repo", "", "OWNER/NAME (or GitLab group/project) when it cannot be derived from the remote URL")
	fs.StringVar(&authorName, "author-name", "", "commit author name (default: git config, else 'DriftGuard')")
	fs.StringVar(&authorEmail, "author-email", "", "commit author email (default: git config, else driftguard@users.noreply.github.com)")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard ci --component C [--env E] [--pr] [--base BRANCH] [--forge auto|github|gitlab] [--draft-on-partial] [--import-id ADDR=ID]\n\n"+
			"Runs 'drift' for one component (after 'driftguard init' and with a verified\n"+
			"read-only identity), then — with --pr — commits exactly the edited files to\n"+
			"a new branch, pushes it (never forced) and opens a PR/MR. A PR is opened only\n"+
			"when the final plan shows 0 changes, so merging it makes code match reality.\n"+
			"Tokens: GITHUB_TOKEN (contents+pull-requests write) or GITLAB_TOKEN (api).\n"+
			"Exit: 0 = no drift or PR opened for a converged fix, 2 = drift remains, 1 = error.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := validateOutput(o.Output); err != nil {
		return err
	}
	if opts.Sel.Component == "" && opts.Sel.Unit == "" {
		return fmt.Errorf("ci needs --component (or --unit) so each PR covers one component")
	}
	ids, err := parseImportIDs(importIDs)
	if err != nil {
		return err
	}
	opts.Path, opts.ImportIDs, opts.Preview = o.Path, ids, false

	root, err := filepath.Abs(o.Path)
	if err != nil {
		return err
	}
	git := &vcs.Git{Dir: root}
	if openPR {
		dirty, err := git.Changed(ctx)
		if err != nil {
			return fmt.Errorf("ci --pr must run inside a git checkout: %w", err)
		}
		if len(dirty) > 0 {
			return fmt.Errorf("working tree has uncommitted changes (%s); ci --pr only commits its own edits", strings.Join(dirty, ", "))
		}
	}

	rep, err := executeDrift(ctx, opts)
	if err != nil {
		return err
	}
	exit := printDrift(rep, opts, o.Output)
	if !rep.Edited() || rep.HadError || rep.GateFailed {
		if !rep.Edited() && !rep.HadError {
			fmt.Fprintln(defaultApp.out, "ci: nothing to codify; no PR needed.")
		}
		return exit
	}
	converged := rep.Converged()
	if !converged && !draftOnPartial {
		fmt.Fprintln(defaultApp.out, "ci: not opening a PR — the plan does not reach 0 changes (re-run with --draft-on-partial to open a draft for review).")
		return exit
	}
	if !openPR {
		fmt.Fprintln(defaultApp.out, "ci: fix ready in the working tree (pass --pr to commit, push and open a pull request).")
		return exit
	}

	// Commit exactly the files the harness changed.
	files, err := git.Changed(ctx)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("ci: drift reported edits but git sees no changed files")
	}
	if base == "" {
		if base, err = git.Branch(ctx); err != nil {
			return err
		}
	}
	scope := opts.Sel.Component
	if scope == "" {
		scope = opts.Sel.Unit
	}
	env := opts.Sel.Env
	if env == "" {
		env = "all"
	}
	branch := fmt.Sprintf("%s/%s/%s/%s", branchPrefix, vcs.SanitizeRef(env), vcs.SanitizeRef(scope), now().Format("20060102-150405"))
	git.Env = commitIdentity(ctx, git, authorName, authorEmail)
	if err := git.CreateBranch(ctx, branch); err != nil {
		return err
	}
	title := fmt.Sprintf("driftguard: codify live drift in %s/%s", env, scope)
	if err := git.CommitFiles(ctx, files, title+"\n\nCode updated to match live infrastructure so plan shows 0 changes.\nGenerated by 'driftguard ci'; nothing was applied."); err != nil {
		return err
	}
	if err := git.Push(ctx, remote, branch); err != nil {
		return err
	}
	remoteURL, err := git.RemoteURL(ctx, remote)
	if err != nil {
		return err
	}
	repo, perr := forge.ParseRemote(remoteURL)
	if repoOverride != "" {
		repo.Path = repoOverride
		if repo.Host == "" {
			repo.Host = map[string]string{"gitlab": "gitlab.com"}[forgeKind]
			if repo.Host == "" {
				repo.Host = "github.com"
			}
		}
	} else if perr != nil {
		return fmt.Errorf("%w (pass --repo OWNER/NAME)", perr)
	}
	kind, err := forge.Detect(forgeKind, repo)
	if err != nil {
		return err
	}
	fg, err := newForge(kind, repo)
	if err != nil {
		return err
	}
	res, err := fg.Open(ctx, forge.PR{Title: title, Body: prBody(rep, env, scope, files, converged), Head: branch, Base: base, Draft: !converged})
	if err != nil {
		return fmt.Errorf("branch %s pushed, but opening the %s PR failed: %w", branch, kind, err)
	}
	verb := "opened"
	if res.Updated {
		verb = "updated"
	}
	fmt.Fprintf(defaultApp.out, "ci: %s %s PR #%d: %s\n", verb, kind, res.Number, res.URL)
	return exit
}

// commitIdentity keeps the repo's configured identity, falling back to a
// neutral DriftGuard identity in bare CI environments.
func commitIdentity(ctx context.Context, git *vcs.Git, name, email string) []string {
	if name == "" {
		name, _ = git.ConfigGet(ctx, "user.name")
	}
	if email == "" {
		email, _ = git.ConfigGet(ctx, "user.email")
	}
	if name == "" {
		name = "DriftGuard"
	}
	if email == "" {
		email = "driftguard@users.noreply.github.com"
	}
	return []string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}
}

// prBody renders the PR description: what changed and where, what still needs
// a human, and the validation evidence. It names attributes and source
// locations but never attribute values.
func prBody(rep *driftReport, env, scope string, files []string, converged bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## DriftGuard: code updated to match live infrastructure (%s / %s)\n\n", env, scope)
	if converged {
		b.WriteString("Live infrastructure had drifted from the code. This PR changes the **code** to match what is deployed, so `plan` shows **0 to add, 0 to change, 0 to destroy**. Nothing was applied.\n\n")
	} else {
		b.WriteString("**Draft:** some drift could not be codified safely (see below); the plan is not yet at 0 changes. Nothing was applied.\n\n")
	}
	b.WriteString("| Unit | Result | What changed |\n|---|---|---|\n")
	var manual []string
	for _, r := range rep.Results {
		oc := r.Outcome
		status := "converged — plan shows 0 changes"
		if !oc.Converged {
			status = "needs review"
		}
		var changed []string
		for _, res := range oc.Resolutions {
			switch res.Action {
			case resolve.ActionCodified:
				changed = append(changed, "`"+res.Finding.Address+"`: "+res.Reason)
			case resolve.ActionSuggestedPatch, resolve.ActionNeedsHuman:
				manual = append(manual, "`"+res.Finding.Address+"` ("+string(res.Finding.Kind)+"): "+res.Reason)
			}
		}
		for _, im := range r.Imports {
			if im.Action == resolve.ActionImportBlock {
				changed = append(changed, "`"+im.Finding.Address+"`: "+im.Reason)
			}
		}
		if len(changed) == 0 {
			changed = []string{"—"}
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", oc.Unit, status, strings.ReplaceAll(strings.Join(changed, "<br>"), "|", `\|`))
	}
	if len(manual) > 0 {
		b.WriteString("\n### Needs a human\n")
		for _, m := range manual {
			fmt.Fprintf(&b, "- %s\n", m)
		}
	}
	b.WriteString("\n### Files\n")
	for _, f := range files {
		fmt.Fprintf(&b, "- `%s`\n", f)
	}
	e, w, _ := rep.Before.Counts()
	fmt.Fprintf(&b, "\n### Validation\n- fmt / validate / plan loop: %s\n- lint gate: no new errors introduced (%d pre-existing error(s), %d warning(s) in scope)\n- identity: verified read-only %s `%s`\n",
		map[bool]string{true: "converged", false: "partial"}[converged], e, w, rep.Identity.Cloud, rep.Identity.Principal)
	b.WriteString("\n_Review the diff, then merge. Undo locally with `driftguard revert`._\n")
	return b.String()
}
