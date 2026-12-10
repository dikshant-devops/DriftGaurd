package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"

	"driftguard/internal/backup"
	"driftguard/internal/config"
	"driftguard/internal/drift"
	"driftguard/internal/engine"
	"driftguard/internal/inventory"
	"driftguard/internal/llm"
	"driftguard/internal/loop"
	"driftguard/internal/report"
	"driftguard/internal/resolve"
)

func init() {
	register(&Command{
		Name:    "resolve",
		Summary: "Codify drift into local files and verify (never applies to the cloud)",
		Run:     runResolve,
	})
}

func runResolve(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("resolve")
	var o CommonOpts
	bindCommon(fs, &o)
	var rf runnerFlags
	bindRunnerFlags(fs, &rf)
	var (
		unitFilter  inventory.Selector
		maxAttempts int
		dryRun      bool
		preview     bool
		importMode  bool
		useLLM      bool
	)
	bindSelector(fs, &unitFilter)
	fs.IntVar(&maxAttempts, "max-attempts", 3, "max codify/verify iterations per unit")
	fs.BoolVar(&dryRun, "dry-run", false, "detect and report only; do not edit files")
	fs.BoolVar(&preview, "preview", false, "show the exact codify edits as a unified diff without writing (HCL tools)")
	fs.BoolVar(&importMode, "import", false, "generate import{} blocks (dg-imports.tf) for resources that may already exist")
	fs.BoolVar(&useLLM, "llm", false, "consult the configured LLM for unresolved drift (sends data to the provider)")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard resolve [--path DIR] [--unit DIR] [--max-attempts N] [--dry-run] [--preview] [--import] [--llm] [--var-file F] [--backend-config C]\n\n"+
			"Detects drift, edits local .tf files to codify observed values, and verifies\n"+
			"(fmt/validate/plan) until the plan is a no-op. NEVER applies to the cloud.\n"+
			"Review changes with 'git diff' and apply them yourself.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if err := validateOutput(o.Output); err != nil {
		return err
	}

	inv, err := loadOrBuildInventory(o.Path)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(o.Path)
	if err != nil {
		return err
	}

	if preview {
		return runResolvePreview(ctx, inv, root, unitFilter, o.Output, rf)
	}
	if importMode {
		return runResolveImports(ctx, inv, root, unitFilter, o.Output, rf)
	}

	// LLM is advisory and opt-in. When enabled we send REDACTED drift context
	// to the provider and surface its suggestions; we never auto-apply them.
	var assist loop.Assist
	var advisory *llm.Advisory
	if useLLM {
		cfg, cerr := config.Load(o.Path)
		if cerr != nil {
			return cerr
		}
		p, perr := llm.NewProvider(cfg.LLM)
		if perr != nil {
			fmt.Fprintf(defaultApp.errOut, "note: --llm requested but disabled: %v\n", perr)
		} else {
			fmt.Fprintf(defaultApp.errOut, "LLM assist enabled via %s; redacted drift context may be sent to the provider\n", p.Name())
			advisory = llm.NewAdvisory(p)
			assist = advisory
		}
	}

	if dryRun {
		var results []drift.Result
		hadError := false
		for _, u := range inv.OrderedUnits() {
			if !unitFilter.Match(u) {
				continue
			}
			res, err := detectUnit(ctx, inv.Tool, root, u.Dir, rf.forUnit(u))
			if err != nil {
				hadError = true
				fmt.Fprintf(defaultApp.errOut, "unit %s: %v\n", u.Dir, err)
				results = append(results, drift.Result{Unit: u.Dir, Error: err.Error()})
				continue
			}
			results = append(results, res)
		}
		if err := report.Render(defaultApp.out, o.Output, results); err != nil {
			return err
		}
		fmt.Fprintln(defaultApp.out, "\n(dry-run: no files edited; re-run without --dry-run to codify locally)")
		if hadError {
			return Exit(ExitError, nil)
		}
		for _, r := range results {
			if r.HasDrift {
				return Exit(ExitDrift, nil)
			}
		}
		return nil
	}

	// Non-HCL tools (Pulumi, CloudFormation) have no fmt/validate/plan loop;
	// they use a simpler resolve path (edit-or-suggest, then re-detect).
	if inv.Tool == "pulumi" || inv.Tool == "cloudformation" {
		return runResolveNoLoop(ctx, inv, root, unitFilter, o.Output, rf)
	}

	// Snapshot originals before editing so the run can be undone with `revert`.
	bk, err := backup.NewSet(root)
	if err != nil {
		return err
	}

	var outcomes []loop.Outcome
	hadError := false
	fail := func(unit string, err error) {
		hadError = true
		fmt.Fprintf(defaultApp.errOut, "unit %s: %v\n", unit, err)
		outcomes = append(outcomes, loop.Outcome{Unit: unit, Escalated: true, Reason: err.Error()})
	}
	for _, u := range inv.OrderedUnits() {
		if !unitFilter.Match(u) {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(u.Dir))
		r, err := engine.NewRunner(ctx, inv.Tool, dir, rf.forUnit(u))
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
		if !det.HasDrift {
			outcomes = append(outcomes, loop.Outcome{Unit: u.Dir, Converged: true})
			continue
		}
		oc, err := loop.Run(ctx, r, inv.Tool, dir, u.Dir, det.Findings, loop.Options{MaxAttempts: maxAttempts, UseLLM: useLLM, Backup: bk}, assist)
		if err != nil {
			fail(u.Dir, err)
			continue
		}
		outcomes = append(outcomes, oc)
	}

	// LLM suggestions are advisory human text; only surface them in the
	// human-readable formats (they are omitted from machine JSON output).
	if advisory != nil && o.Output != "json" {
		printLLMSuggestions(advisory.Suggestions())
		if n := advisory.Skipped(); n > 0 {
			fmt.Fprintf(defaultApp.errOut, "note: %d finding(s) not sent to the LLM (per-run call cap reached)\n", n)
		}
	}
	unresolved, err := printResolveSummary(defaultApp.out, o.Output, outcomes)
	if err != nil {
		return err
	}
	if o.Output != "json" && anyCodified(outcomes) {
		fmt.Fprintln(defaultApp.out, "Backups saved under .driftguard/backups — run 'driftguard revert' to undo these edits.")
	}

	// Exit-code precedence: error (1) > unresolved drift (2) > ok (0).
	switch {
	case hadError:
		return Exit(ExitError, nil)
	case unresolved:
		return Exit(ExitDrift, nil)
	default:
		return nil
	}
}

// anyCodified reports whether any outcome actually edited source (so a revert
// hint is worth printing).
func anyCodified(outcomes []loop.Outcome) bool {
	for _, oc := range outcomes {
		for _, r := range oc.Resolutions {
			if r.Action == resolve.ActionCodified {
				return true
			}
		}
	}
	return false
}

// runResolveNoLoop resolves drift for tools without the HCL fmt/validate/plan
// loop (Pulumi, CloudFormation). It detects, attempts codify-or-suggest, and —
// when something was codified — re-detects to confirm convergence. It never
// applies to the cloud; resolution only edits local source (or suggests).
func runResolveNoLoop(ctx context.Context, inv inventory.Inventory, root string, unitFilter inventory.Selector, output string, rf runnerFlags) error {
	bk, err := backup.NewSet(root)
	if err != nil {
		return err
	}
	var outcomes []loop.Outcome
	hadError := false
	for _, u := range inv.OrderedUnits() {
		if !unitFilter.Match(u) {
			continue
		}
		det, err := detectUnit(ctx, inv.Tool, root, u.Dir, rf.forUnit(u))
		if err != nil {
			hadError = true
			fmt.Fprintf(defaultApp.errOut, "unit %s: %v\n", u.Dir, err)
			outcomes = append(outcomes, loop.Outcome{Unit: u.Dir, Escalated: true, Reason: err.Error()})
			continue
		}
		if !det.HasDrift {
			outcomes = append(outcomes, loop.Outcome{Unit: u.Dir, Converged: true})
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(u.Dir))
		res := resolve.ResolveUnitOpts(inv.Tool, dir, det.Findings, bk)
		oc := loop.Outcome{Unit: u.Dir, Attempts: 1, Resolutions: res}
		if !resolve.AnyCodified(res) {
			oc.Escalated = true
			oc.Reason = "no auto-codifiable changes; review the suggested patches"
		} else if after, aerr := detectUnit(ctx, inv.Tool, root, u.Dir, rf.forUnit(u)); aerr == nil && !after.HasDrift {
			oc.Converged = true
		}
		outcomes = append(outcomes, oc)
	}

	unresolved, err := printResolveSummary(defaultApp.out, output, outcomes)
	if err != nil {
		return err
	}
	if output != "json" && anyCodified(outcomes) {
		fmt.Fprintln(defaultApp.out, "Backups saved under .driftguard/backups — run 'driftguard revert' to undo these edits.")
	}
	switch {
	case hadError:
		return Exit(ExitError, nil)
	case unresolved:
		return Exit(ExitDrift, nil)
	default:
		return nil
	}
}

func printLLMSuggestions(items []llm.Annotated) {
	if len(items) == 0 {
		return
	}
	out := defaultApp.out
	fmt.Fprintln(out, "\nLLM suggestions (advisory — not applied):")
	for _, it := range items {
		fmt.Fprintf(out, "  • %s [confidence %.2f, needs_human=%v]\n", it.Finding.Address, it.Suggestion.Confidence, it.Suggestion.NeedsHuman)
		fmt.Fprintf(out, "    diagnosis: %s\n", it.Suggestion.Diagnosis)
		if it.Suggestion.SuggestedPatch != "" {
			fmt.Fprintf(out, "    suggestion: %s\n", it.Suggestion.SuggestedPatch)
		}
	}
}

// printResolveSummary renders the per-unit outcomes in the requested format and
// reports whether any unit is unresolved (escalated or not converged); the
// caller maps that to an exit code.
func printResolveSummary(out io.Writer, format string, outcomes []loop.Outcome) (bool, error) {
	unresolved := anyUnresolved(outcomes)

	switch format {
	case "json":
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return unresolved, enc.Encode(struct {
			Outcomes   []loop.Outcome `json:"outcomes"`
			Unresolved bool           `json:"unresolved"`
		}{outcomes, unresolved})

	case "markdown":
		fmt.Fprintln(out, "| Unit | Address | Action | Detail |")
		fmt.Fprintln(out, "|------|---------|--------|--------|")
		for _, oc := range outcomes {
			for _, r := range oc.Resolutions {
				fmt.Fprintf(out, "| %s | `%s` | %s | %s |\n", oc.Unit, r.Finding.Address, r.Action, r.Reason)
			}
		}
		fmt.Fprintln(out)
		for _, oc := range outcomes {
			fmt.Fprintf(out, "- **%s**: %s (attempts: %d)\n", oc.Unit, resolveStatus(oc), oc.Attempts)
		}
		fmt.Fprintln(out, "\n_Review edits with `git diff` and apply them yourself — DriftGuard never applies._")
		return unresolved, nil

	default: // table
		tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "UNIT\tADDRESS\tACTION\tDETAIL")
		for _, oc := range outcomes {
			for _, r := range oc.Resolutions {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", oc.Unit, r.Finding.Address, r.Action, r.Reason)
			}
		}
		tw.Flush()

		fmt.Fprintln(out)
		for _, oc := range outcomes {
			fmt.Fprintf(out, "unit %-24s %s (attempts: %d)\n", oc.Unit, resolveStatus(oc), oc.Attempts)
		}
		fmt.Fprintln(out, "\nReview edits with 'git diff' and apply them yourself — DriftGuard never applies.")
		return unresolved, nil
	}
}

// anyUnresolved reports whether any unit escalated or failed to converge.
func anyUnresolved(outcomes []loop.Outcome) bool {
	for _, oc := range outcomes {
		if oc.Escalated || !oc.Converged {
			return true
		}
	}
	return false
}

// resolveStatus renders one unit's terminal state for the summary.
func resolveStatus(oc loop.Outcome) string {
	if oc.Preview {
		n := 0
		for _, r := range oc.Resolutions {
			if r.Action == resolve.ActionCodified {
				n++
			}
		}
		return fmt.Sprintf("preview: %d edit(s) proposed, nothing written", n)
	}
	switch {
	case oc.Escalated:
		return "ESCALATED: " + oc.Reason
	case !oc.Converged:
		return "unresolved"
	default:
		return "converged"
	}
}

// runResolvePreview detects drift and shows the EXACT codify edits as unified
// diffs, writing nothing. It is the safe way to see what resolve would change
// before letting it edit source.
func runResolvePreview(ctx context.Context, inv inventory.Inventory, root string, unitFilter inventory.Selector, output string, rf runnerFlags) error {
	var outcomes []loop.Outcome
	hadError := false
	anyDrift := false
	for _, u := range inv.OrderedUnits() {
		if !unitFilter.Match(u) {
			continue
		}
		res, err := detectUnit(ctx, inv.Tool, root, u.Dir, rf.forUnit(u))
		if err != nil {
			hadError = true
			fmt.Fprintf(defaultApp.errOut, "unit %s: %v\n", u.Dir, err)
			outcomes = append(outcomes, loop.Outcome{Unit: u.Dir, Escalated: true, Reason: err.Error()})
			continue
		}
		if !res.HasDrift {
			outcomes = append(outcomes, loop.Outcome{Unit: u.Dir, Converged: true})
			continue
		}
		anyDrift = true
		dir := filepath.Join(root, filepath.FromSlash(u.Dir))
		outcomes = append(outcomes, loop.Outcome{Unit: u.Dir, Resolutions: resolve.PreviewUnit(inv.Tool, dir, res.Findings)})
	}

	if _, err := printResolveSummary(defaultApp.out, output, outcomes); err != nil {
		return err
	}
	if output != "json" {
		printPreviewDiffs(defaultApp.out, outcomes)
		fmt.Fprintln(defaultApp.out, "\n(preview: no files were edited; re-run without --preview to apply locally)")
	}

	switch {
	case hadError:
		return Exit(ExitError, nil)
	case anyDrift:
		return Exit(ExitDrift, nil)
	default:
		return nil
	}
}

// runResolveImports generates import{} blocks (dg-imports.tf) for resources the
// config would create that may already exist in the cloud. Notify-only: it
// writes reviewable blocks with a placeholder id; the user sets the id and
// applies. Backed up so `revert` can undo it.
func runResolveImports(ctx context.Context, inv inventory.Inventory, root string, unitFilter inventory.Selector, output string, rf runnerFlags) error {
	bk, err := backup.NewSet(root)
	if err != nil {
		return err
	}
	var outcomes []loop.Outcome
	hadError := false
	anyImport := false
	for _, u := range inv.OrderedUnits() {
		if !unitFilter.Match(u) {
			continue
		}
		res, err := detectUnit(ctx, inv.Tool, root, u.Dir, rf.forUnit(u))
		if err != nil {
			hadError = true
			fmt.Fprintf(defaultApp.errOut, "unit %s: %v\n", u.Dir, err)
			outcomes = append(outcomes, loop.Outcome{Unit: u.Dir, Escalated: true, Reason: err.Error()})
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(u.Dir))
		resns := resolve.GenerateImports(dir, res.Findings, bk)
		for _, r := range resns {
			if r.Action == resolve.ActionImportBlock {
				anyImport = true
			}
		}
		outcomes = append(outcomes, loop.Outcome{Unit: u.Dir, Resolutions: resns})
	}

	if _, err := printResolveSummary(defaultApp.out, output, outcomes); err != nil {
		return err
	}
	if output != "json" && anyImport {
		fmt.Fprintln(defaultApp.out, "\nWrote import blocks to dg-imports.tf — set the id(s), review with 'git diff', then apply. 'driftguard revert' undoes this.")
	}

	switch {
	case hadError:
		return Exit(ExitError, nil)
	case anyImport:
		return Exit(ExitDrift, nil)
	default:
		return nil
	}
}

// printPreviewDiffs prints the unified diff of each previewed edit.
func printPreviewDiffs(out io.Writer, outcomes []loop.Outcome) {
	printed := false
	for _, oc := range outcomes {
		for _, r := range oc.Resolutions {
			if r.Diff == "" {
				continue
			}
			if !printed {
				fmt.Fprintln(out, "\nProposed edits:")
				printed = true
			}
			fmt.Fprintf(out, "\n# %s — %s\n%s", oc.Unit, r.Finding.Address, r.Diff)
		}
	}
}
