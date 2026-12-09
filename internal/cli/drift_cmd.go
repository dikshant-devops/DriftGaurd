package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"driftguard/internal/backup"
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

func runDrift(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("drift")
	var o CommonOpts
	bindCommon(fs, &o)
	var sel inventory.Selector
	bindSelector(fs, &sel)
	var rf runnerFlags
	bindRunnerFlags(fs, &rf)
	var (
		maxAttempts int
		preview     bool
		useLLM      bool
		skipLint    bool
		importIDs   stringSliceFlag
	)
	fs.IntVar(&maxAttempts, "max-attempts", 3, "max codify -> fmt/validate/plan iterations per unit")
	fs.BoolVar(&preview, "preview", false, "show the exact edits as a unified diff; write nothing")
	fs.BoolVar(&useLLM, "llm", false, "consult the configured model for drift the deterministic codifier cannot place (redacted)")
	fs.BoolVar(&skipLint, "skip-lint", false, "skip the lint gate (NOT recommended; the gate blocks edits that introduce errors)")
	fs.Var(&importIDs, "import-id", "ADDRESS=ID: write an import{} block for a resource the plan would create but that already exists (repeatable)")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard drift [--path DIR] [--env E] [--component C] [--preview] [--max-attempts N] [--import-id ADDR=ID] [--llm] [--var-file F] [--backend-config C]\n\n"+
			"For each selected unit (dependency order): runs a normal plan against the\n"+
			"current code, takes the LIVE value of every drifted attribute, and writes it\n"+
			"where the repo graph says it is defined (resource literal, local, tfvars,\n"+
			"module argument, Terragrunt input) — only when nothing else reads that value.\n"+
			"Then fmt + validate + lint + plan again, until the plan shows 0 changes.\n"+
			"Imports are written as import{} blocks into dg-imports.tf, never into state.\n"+
			"NEVER applies. Requires 'driftguard init'. Review with 'git diff'; undo with 'driftguard revert'.\n"+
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
	root, err := filepath.Abs(o.Path)
	if err != nil {
		return err
	}
	g, err := repograph.Require(o.Path)
	if err != nil {
		return err
	}
	if stale := g.Stale(root); len(stale) > 0 {
		return fmt.Errorf("repository graph is stale (%d file(s) changed since init, e.g. %s); re-run 'driftguard init' so drift is codified in the right place", len(stale), stale[0])
	}
	switch g.Tool {
	case "terraform", "opentofu", "terragrunt", "mixed":
	default:
		return fmt.Errorf("drift codify supports Terraform/OpenTofu/Terragrunt; this repo is %q (use 'driftguard resolve')", g.Tool)
	}
	inv, err := loadOrBuildInventory(o.Path)
	if err != nil {
		return err
	}
	invUnits := map[string]inventory.Unit{}
	for _, u := range inv.Units {
		invUnits[u.Dir] = u
	}
	units := g.Select(sel)
	if len(units) == 0 {
		return fmt.Errorf("no units match the selection")
	}

	// Mandatory: prove the cloud identity is read-only and make it the only
	// credentials terraform/terragrunt can see. No verified identity, no plan.
	idRes, err := requireReadOnly(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(defaultApp.errOut, "using verified read-only %s identity %s\n", idRes.Cloud, idRes.Principal)
	for _, w := range idRes.Warnings {
		fmt.Fprintf(defaultApp.errOut, "warning: %s\n", w)
	}

	// Lint gate, before: pre-existing problems are reported but do not block.
	gateOpt := lint.GateOptions{Tool: g.Tool}
	if x, xerr := newToolExec(); xerr == nil {
		gateOpt.Exec = x
	}
	var before findings.Report
	if !skipLint {
		before = lint.Gate(ctx, g, root, units, gateOpt)
	}

	var assist loop.Assist
	if useLLM {
		cfg, cerr := config.Load(o.Path)
		if cerr != nil {
			return cerr
		}
		if p, perr := llm.NewProvider(cfg.LLM); perr != nil {
			fmt.Fprintf(defaultApp.errOut, "note: --llm requested but disabled: %v\n", perr)
		} else {
			assist = llm.NewAdvisory(p)
		}
	}

	var bk *backup.Set
	if !preview {
		if bk, err = backup.NewSet(root); err != nil {
			return err
		}
	}

	var results []driftResult
	hadError := false
	fail := func(unit string, err error) {
		hadError = true
		fmt.Fprintf(defaultApp.errOut, "unit %s: %v\n", unit, err)
		results = append(results, driftResult{Outcome: loop.Outcome{Unit: unit, Escalated: true, Reason: err.Error()}})
	}
	for _, u := range units {
		dir := filepath.Join(root, filepath.FromSlash(u.Dir))
		r, err := newRunner(ctx, g.Tool, dir, rf.forUnit(invUnits[u.Dir]))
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
		if creates := withKind(det.Findings, drift.KindCreate); len(ids) > 0 && len(creates) > 0 {
			if preview {
				for _, f := range creates {
					if id := ids[f.Address]; id != "" {
						res.Imports = append(res.Imports, resolve.Resolution{Finding: f, Action: resolve.ActionImportBlock, Reason: "would write import { to = " + f.Address + ", id = \"" + id + "\" } to dg-imports.tf"})
					}
				}
			} else {
				res.Imports = resolve.GenerateImportsWithIDs(dir, creates, ids, bk)
			}
		}
		unit := u.Dir
		resolver := func(fs []drift.Finding) []resolve.Resolution {
			return resolve.ResolveGraph(g, root, unit, fs, resolve.GraphOpts{Backup: bk, Preview: preview})
		}
		if !det.HasDrift {
			res.Outcome = loop.Outcome{Unit: u.Dir, Converged: true}
		} else if preview {
			res.Outcome = loop.Outcome{Unit: u.Dir, Attempts: 0, Resolutions: resolver(det.Findings)}
		} else {
			oc, err := loop.Run(ctx, r, g.Tool, dir, u.Dir, det.Findings,
				loop.Options{MaxAttempts: maxAttempts, UseLLM: useLLM, Backup: bk, Resolve: resolver}, assist)
			if err != nil {
				fail(u.Dir, err)
				continue
			}
			res.Outcome = oc
		}
		results = append(results, res)
	}

	// Lint gate, after: an edit that introduces a NEW error is rolled back.
	gateFailed := false
	if !skipLint && !preview && anyEdits(results) {
		after := lint.Gate(ctx, g, root, units, gateOpt)
		if introduced := newErrors(before, after); len(introduced) > 0 {
			gateFailed = true
			restored, rerr := backup.Revert(root)
			fmt.Fprintf(defaultApp.errOut, "lint gate FAILED: the edits introduced %d new error(s); rolled back %d file(s)\n", len(introduced), len(restored))
			if rerr != nil {
				fmt.Fprintf(defaultApp.errOut, "rollback error: %v\n", rerr)
			}
			_ = findings.Render(defaultApp.errOut, "table", findings.Report{Findings: introduced})
		}
	}

	// Keep the saved graph current after accepted edits (hashes changed).
	if !preview && !gateFailed && anyEdits(results) {
		if ng, gerr := repograph.Build(root, inv); gerr == nil {
			if serr := repograph.Save(repograph.Path(o.Path), ng); serr != nil {
				fmt.Fprintf(defaultApp.errOut, "warning: could not refresh graph: %v\n", serr)
			}
		}
	}

	var outcomes []loop.Outcome
	for _, r := range results {
		outcomes = append(outcomes, r.Outcome)
	}
	if preview && o.Output != "json" {
		printPreviewDiffs(defaultApp.out, outcomes)
	}
	unresolved, err := printResolveSummary(defaultApp.out, o.Output, outcomes)
	if err != nil {
		return err
	}
	if o.Output != "json" {
		for _, r := range results {
			for _, im := range r.Imports {
				fmt.Fprintf(defaultApp.out, "import: %s — %s\n", im.Finding.Address, im.Reason)
			}
		}
		if e, _, _ := before.Counts(); e > 0 {
			fmt.Fprintf(defaultApp.out, "note: %d pre-existing lint error(s) in the selected units (run 'driftguard lint')\n", e)
		}
		if !preview && !gateFailed {
			for _, oc := range outcomes {
				if oc.Converged && len(oc.Resolutions) > 0 {
					fmt.Fprintf(defaultApp.out, "%s: plan now shows 0 to add, 0 to change, 0 to destroy (code matches live infrastructure)\n", oc.Unit)
				}
			}
			if anyEdits(results) {
				fmt.Fprintln(defaultApp.out, "Review with 'git diff'; undo with 'driftguard revert'. Nothing was applied.")
			}
		}
	}

	switch {
	case hadError || gateFailed:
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
