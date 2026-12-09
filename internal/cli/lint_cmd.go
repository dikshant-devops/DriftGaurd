package cli

import (
	"context"
	"fmt"
	"path/filepath"

	"driftguard/internal/engine"
	"driftguard/internal/findings"
	"driftguard/internal/inventory"
	"driftguard/internal/lint"
	"driftguard/internal/repograph"
)

func init() {
	register(&Command{
		Name:    "lint",
		Summary: "Check units and modules: built-in best-practice rules + terraform/terragrunt fmt, tflint, checkov/trivy",
		Run:     runLint,
	})
}

// newToolExec is swapped in tests for an engine.FakeToolExec.
var newToolExec = engine.NewToolExec

func runLint(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("lint")
	var o CommonOpts
	bindCommon(fs, &o)
	var sel inventory.Selector
	bindSelector(fs, &sel)
	var strict, validate, builtinOnly bool
	var changedSince string
	fs.StringVar(&changedSince, "changed-since", "", "only units affected by changes since this git ref (e.g. origin/main)")
	fs.BoolVar(&strict, "strict", false, "fail when an external linter (terraform/tflint/terragrunt) is not installed")
	fs.BoolVar(&validate, "validate", false, "also run 'init -backend=false' + 'validate' (downloads providers; needs network)")
	fs.BoolVar(&builtinOnly, "builtin-only", false, "run only DriftGuard's built-in rules (no external tools)")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard lint [--path DIR] [--env E] [--component C] [--output table|json|markdown|sarif|junit] [--strict] [--validate] [--builtin-only]\n\n"+
			"Lints every selected unit and the local modules it uses. Built-in rules\n"+
			"(DG001..) run offline over the repo graph; installed external tools run\n"+
			"read-only (fmt -check, tflint, terragrunt hcl format --check/validate,\n"+
			"checkov or trivy). Requires 'driftguard init'.\n"+
			"Exit: 0 = no errors, 1 = errors found (or failure).\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if !findings.Supports(o.Output) {
		return fmt.Errorf("unsupported --output %q (table|json|markdown|sarif|junit)", o.Output)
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
		fmt.Fprintf(defaultApp.errOut, "warning: graph is stale (%d file(s) changed since init); re-run 'driftguard init' for accurate results\n", len(stale))
	}
	units, err := selectGraphUnits(ctx, g, root, sel, changedSince)
	if err != nil {
		return err
	}
	if len(units) == 0 {
		if changedSince != "" {
			fmt.Fprintln(defaultApp.out, "No units affected by the changes; nothing to lint.")
			return nil
		}
		return fmt.Errorf("no units match the selection")
	}

	opt := lint.GateOptions{Strict: strict, Validate: validate, Tool: g.Tool}
	if !builtinOnly {
		x, xerr := newToolExec()
		if xerr != nil {
			fmt.Fprintf(defaultApp.errOut, "note: external linters disabled: %v\n", xerr)
		} else {
			opt.Exec = x
		}
	}
	rep := lint.Gate(ctx, g, root, units, opt)
	if err := findings.Render(defaultApp.out, o.Output, rep); err != nil {
		return err
	}
	if !rep.Passed() {
		return Exit(ExitError, nil)
	}
	return nil
}
