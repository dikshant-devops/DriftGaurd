package cli

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"strings"

	"driftguard/internal/backup"
	"driftguard/internal/cloudauth"
	"driftguard/internal/config"
	"driftguard/internal/drift"
	"driftguard/internal/engine"
	"driftguard/internal/findings"
	"driftguard/internal/inventory"
	"driftguard/internal/lint"
	"driftguard/internal/llm"
	"driftguard/internal/loop"
	"driftguard/internal/repograph"
	"driftguard/internal/resolve"
)

func init() {
	register(&Command{
		Name:    "drift",
		Summary: "Pull live infrastructure values into code until plan shows 0 changes (uses the init graph; never applies)",
		Run:     runDrift,
	})
}

// newRunner is the engine runner factory; tests swap in a FakeRunner.
var newRunner = engine.NewRunner

// driftResult is one unit's outcome for `drift`.
type driftResult struct {
	Outcome loop.Outcome
	Imports []resolve.Resolution
}

// driftOpts are the inputs to one drift run (shared by `drift` and `ci`).
type driftOpts struct {
	Path        string
	Sel         inventory.Selector
	RF          runnerFlags
	MaxAttempts int
	Preview     bool
	UseLLM      bool
	SkipLint    bool
	ImportIDs   map[string]string
}

// driftReport is the structured outcome of a drift run.
type driftReport struct {
	Root       string
	Graph      *repograph.Graph
	Identity   cloudauth.Result
	Results    []driftResult
	Before     findings.Report
	Introduced []findings.Finding
	HadError   bool
	GateFailed bool
}

func (r *driftReport) outcomes() []loop.Outcome {
	out := make([]loop.Outcome, 0, len(r.Results))
	for _, res := range r.Results {
		out = append(out, res.Outcome)
	}
	return out
}

// Edited reports whether any file was (or, in preview, would be) changed.
func (r *driftReport) Edited() bool { return anyEdits(r.Results) }

// Converged reports whether every unit ended with a plan showing 0 changes.
func (r *driftReport) Converged() bool {
	return !r.HadError && !r.GateFailed && !anyUnresolved(r.outcomes())
}

func runDrift(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("drift")
	var o CommonOpts
	bindCommon(fs, &o)
	opts := driftOpts{}
	bindSelector(fs, &opts.Sel)
	bindRunnerFlags(fs, &opts.RF)
	var importIDs stringSliceFlag
	bindDriftFlags(fs, &opts, &importIDs)
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard drift [--path DIR] [--env E] [--component C] [--preview] [--max-attempts N] [--import-id ADDR=ID] [--llm] [--var-file F] [--backend-config C]\n\n"+
			"For each selected unit (dependency order): runs a normal plan against the\n"+
			"current code, takes the LIVE value of every drifted attribute, and writes it\n"+
			"where the repo graph says it is defined (resource literal, local, tfvars,\n"+
			"module argument, Terragrunt input) — only when nothing else reads that value.\n"+
			"Then fmt + validate + lint + plan again, until the plan shows 0 changes.\n"+
			"Imports are written as import{} blocks into dg-imports.tf, never into state.\n"+
			"NEVER applies. Requires 'driftguard init' and a verified read-only identity\n"+
			"('driftguard auth'). Review with 'git diff'; undo with 'driftguard revert'.\n"+
			"Exit: 0 = converged (plan shows 0 changes), 2 = drift remains, 1 = error.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := validateOutput(o.Output); err != nil {
		return err
	}
	ids, err := parseImportIDs(importIDs)
	if err != nil {
		return err
	}
	opts.Path, opts.ImportIDs = o.Path, ids

	rep, err := executeDrift(ctx, opts)
	if err != nil {
		return err
	}
	return printDrift(rep, opts, o.Output)
}

func bindDriftFlags(fs *flag.FlagSet, opts *driftOpts, importIDs *stringSliceFlag) {
	fs.IntVar(&opts.MaxAttempts, "max-attempts", 3, "max codify -> fmt/validate/plan iterations per unit")
	fs.BoolVar(&opts.Preview, "preview", false, "show the exact edits as a unified diff; write nothing")
	fs.BoolVar(&opts.UseLLM, "llm", false, "consult the configured model for drift the deterministic codifier cannot place (redacted)")
	fs.BoolVar(&opts.SkipLint, "skip-lint", false, "skip the lint gate (NOT recommended; the gate blocks edits that introduce errors)")
	fs.Var(importIDs, "import-id", "ADDRESS=ID: write an import{} block for a resource the plan would create but that already exists (repeatable)")
}

// executeDrift runs the full harness loop for the selected units and returns a
// structured report; it never prints the summary (callers do).
func executeDrift(ctx context.Context, opts driftOpts) (*driftReport, error) {
	root, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, err
	}
	g, err := repograph.Require(opts.Path)
	if err != nil {
		return nil, err
	}
	if stale := g.Stale(root); len(stale) > 0 {
		return nil, fmt.Errorf("repository graph is stale (%d file(s) changed since init, e.g. %s); re-run 'driftguard init' so drift is codified in the right place", len(stale), stale[0])
	}
	switch g.Tool {
	case "terraform", "opentofu", "terragrunt", "mixed":
	default:
		return nil, fmt.Errorf("drift codify supports Terraform/OpenTofu/Terragrunt; this repo is %q (use 'driftguard resolve')", g.Tool)
	}
	inv, err := loadOrBuildInventory(opts.Path)
	if err != nil {
		return nil, err
	}
	invUnits := map[string]inventory.Unit{}
	for _, u := range inv.Units {
		invUnits[u.Dir] = u
	}
	units := g.Select(opts.Sel)
	if len(units) == 0 {
		return nil, fmt.Errorf("no units match the selection")
	}
	rep := &driftReport{Root: root, Graph: g}

	// Mandatory: prove the cloud identity is read-only and make it the only
	// credentials terraform/terragrunt can see. No verified identity, no plan.
	if rep.Identity, err = requireReadOnly(ctx); err != nil {
		return nil, err
	}
	fmt.Fprintf(defaultApp.errOut, "using verified read-only %s identity %s\n", rep.Identity.Cloud, rep.Identity.Principal)
	for _, w := range rep.Identity.Warnings {
		fmt.Fprintf(defaultApp.errOut, "warning: %s\n", w)
	}

	// Lint gate, before: pre-existing problems are reported but do not block.
	gateOpt := lint.GateOptions{Tool: g.Tool}
	if x, xerr := newToolExec(); xerr == nil {
		gateOpt.Exec = x
	}
	if !opts.SkipLint {
		rep.Before = lint.Gate(ctx, g, root, units, gateOpt)
	}

	var assist loop.Assist
	if opts.UseLLM {
		cfg, cerr := config.Load(opts.Path)
		if cerr != nil {
			return nil, cerr
		}
		if p, perr := llm.NewProvider(cfg.LLM); perr != nil {
			fmt.Fprintf(defaultApp.errOut, "note: --llm requested but disabled: %v\n", perr)
		} else {
			assist = llm.NewAdvisory(p)
		}
	}

	var bk *backup.Set
	if !opts.Preview {
		if bk, err = backup.NewSet(root); err != nil {
			return nil, err
		}
	}

	fail := func(unit string, err error) {
		rep.HadError = true
		fmt.Fprintf(defaultApp.errOut, "unit %s: %v\n", unit, err)
		rep.Results = append(rep.Results, driftResult{Outcome: loop.Outcome{Unit: unit, Escalated: true, Reason: err.Error()}})
	}
	for _, u := range units {
		dir := filepath.Join(root, filepath.FromSlash(u.Dir))
		r, err := newRunner(ctx, g.Tool, dir, opts.RF.forUnit(invUnits[u.Dir]))
		if err != nil {
			fail(u.Dir, err)
			continue
		}
		if err := engine.Preflight(ctx, r); err != nil {
			fail(u.Dir, err)
			continue
		}
		det, err := drift.Detect(ctx, r, u.Dir)
		if err != nil {
			fail(u.Dir, err)
			continue
		}
		res := driftResult{}
		if creates := withKind(det.Findings, drift.KindCreate); len(opts.ImportIDs) > 0 && len(creates) > 0 {
			if opts.Preview {
				for _, f := range creates {
					if id := opts.ImportIDs[f.Address]; id != "" {
						res.Imports = append(res.Imports, resolve.Resolution{Finding: f, Action: resolve.ActionImportBlock, Reason: "would write import { to = " + f.Address + ", id = \"" + id + "\" } to dg-imports.tf"})
					}
				}
			} else {
				res.Imports = resolve.GenerateImportsWithIDs(dir, creates, opts.ImportIDs, bk)
			}
		}
		unit := u.Dir
		resolver := func(fs []drift.Finding) []resolve.Resolution {
			return resolve.ResolveGraph(g, root, unit, fs, resolve.GraphOpts{Backup: bk, Preview: opts.Preview})
		}
		switch {
		case !det.HasDrift:
			res.Outcome = loop.Outcome{Unit: u.Dir, Converged: true}
		case opts.Preview:
			res.Outcome = loop.Outcome{Unit: u.Dir, Resolutions: resolver(det.Findings)}
		default:
			oc, err := loop.Run(ctx, r, g.Tool, dir, u.Dir, det.Findings,
				loop.Options{MaxAttempts: opts.MaxAttempts, UseLLM: opts.UseLLM, Backup: bk, Resolve: resolver}, assist)
			if err != nil {
				fail(u.Dir, err)
				continue
			}
			res.Outcome = oc
		}
		rep.Results = append(rep.Results, res)
	}

	// Lint gate, after: an edit that introduces a NEW error is rolled back.
	if !opts.SkipLint && !opts.Preview && rep.Edited() {
		after := lint.Gate(ctx, g, root, units, gateOpt)
		if rep.Introduced = newErrors(rep.Before, after); len(rep.Introduced) > 0 {
			rep.GateFailed = true
			restored, rerr := backup.Revert(root)
			fmt.Fprintf(defaultApp.errOut, "lint gate FAILED: the edits introduced %d new error(s); rolled back %d file(s)\n", len(rep.Introduced), len(restored))
			if rerr != nil {
				fmt.Fprintf(defaultApp.errOut, "rollback error: %v\n", rerr)
			}
			_ = findings.Render(defaultApp.errOut, "table", findings.Report{Findings: rep.Introduced})
		}
	}

	// Keep the saved graph current after accepted edits (hashes changed).
	if !opts.Preview && !rep.GateFailed && rep.Edited() {
		if ng, gerr := repograph.Build(root, inv); gerr == nil {
			if serr := repograph.Save(repograph.Path(opts.Path), ng); serr != nil {
				fmt.Fprintf(defaultApp.errOut, "warning: could not refresh graph: %v\n", serr)
			}
			rep.Graph = ng
		}
	}
	return rep, nil
}

// printDrift renders a drift report and maps it to the exit code.
func printDrift(rep *driftReport, opts driftOpts, output string) error {
	outcomes := rep.outcomes()
	if opts.Preview && output != "json" {
		printPreviewDiffs(defaultApp.out, outcomes)
	}
	unresolved, err := printResolveSummary(defaultApp.out, output, outcomes)
	if err != nil {
		return err
	}
	if output != "json" {
		for _, r := range rep.Results {
			for _, im := range r.Imports {
				fmt.Fprintf(defaultApp.out, "import: %s — %s\n", im.Finding.Address, im.Reason)
			}
		}
		if e, _, _ := rep.Before.Counts(); e > 0 {
			fmt.Fprintf(defaultApp.out, "note: %d pre-existing lint error(s) in the selected units (run 'driftguard lint')\n", e)
		}
		if !opts.Preview && !rep.GateFailed {
			for _, oc := range outcomes {
				if oc.Converged && len(oc.Resolutions) > 0 {
					fmt.Fprintf(defaultApp.out, "%s: plan now shows 0 to add, 0 to change, 0 to destroy (code matches live infrastructure)\n", oc.Unit)
				}
			}
			if rep.Edited() {
				fmt.Fprintln(defaultApp.out, "Review with 'git diff'; undo with 'driftguard revert'. Nothing was applied.")
			}
		}
	}
	switch {
	case rep.HadError || rep.GateFailed:
		return Exit(ExitError, nil)
	case unresolved:
		return Exit(ExitDrift, nil)
	default:
		return nil
	}
}

func withKind(fs []drift.Finding, k drift.Kind) []drift.Finding {
	var out []drift.Finding
	for _, f := range fs {
		if f.Kind == k {
			out = append(out, f)
		}
	}
	return out
}

func anyEdits(rs []driftResult) bool {
	for _, r := range rs {
		for _, res := range r.Outcome.Resolutions {
			if res.Action == resolve.ActionCodified {
				return true
			}
		}
		for _, im := range r.Imports {
			if im.Action == resolve.ActionImportBlock {
				return true
			}
		}
	}
	return false
}

// newErrors returns error findings present after but not before.
func newErrors(before, after findings.Report) []findings.Finding {
	key := func(f findings.Finding) string { return f.Rule + "|" + f.File + "|" + f.Message }
	seen := map[string]bool{}
	for _, f := range before.Findings {
		if f.Severity == findings.Error {
			seen[key(f)] = true
		}
	}
	var out []findings.Finding
	for _, f := range after.Findings {
		if f.Severity == findings.Error && !seen[key(f)] {
			out = append(out, f)
		}
	}
	return out
}

func parseImportIDs(vals []string) (map[string]string, error) {
	ids := map[string]string{}
	for _, v := range vals {
		addr, id, ok := strings.Cut(v, "=")
		addr, id = strings.TrimSpace(addr), strings.TrimSpace(id)
		if !ok || addr == "" || id == "" {
			return nil, fmt.Errorf("--import-id must be ADDRESS=ID, got %q", v)
		}
		ids[addr] = id
	}
	return ids, nil
}
