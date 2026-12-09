package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"driftguard/internal/baseline"
	"driftguard/internal/cfn"
	"driftguard/internal/config"
	"driftguard/internal/detect"
	"driftguard/internal/drift"
	"driftguard/internal/engine"
	"driftguard/internal/inventory"
	"driftguard/internal/pulumi"
	"driftguard/internal/report"
)

func init() {
	register(&Command{
		Name:    "detect",
		Summary: "Detect drift between cloud reality and committed IaC",
		Run:     runDetect,
	})
}

func runDetect(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("detect")
	var o CommonOpts
	bindCommon(fs, &o)
	var rf runnerFlags
	bindRunnerFlags(fs, &rf)
	var unitFilter string
	fs.StringVar(&unitFilter, "unit", "", "limit to a single unit dir (relative to --path)")
	var newOnly bool
	fs.BoolVar(&newOnly, "new-only", false, "exit non-zero only for NEW drift (not already in the baseline)")
	var notifyFlag bool
	fs.BoolVar(&notifyFlag, "notify", false, "send a redacted summary of NEW drift to configured sinks (opt-in egress)")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard detect [--path DIR] [--unit DIR] [--output table|json|markdown] [--new-only] [--notify] [--var-file F] [--backend-config C]\n\n"+
			"Runs read-only refresh + plan per unit and reports drift, annotated against\n"+
			"the baseline (new/known/acked/ignored). Never applies; never mutates the\n"+
			"baseline (use 'driftguard baseline' for that). With --notify, a redacted\n"+
			"summary of NEW drift is sent to the sinks enabled in config.\n"+
			"Exit codes: 0 = clean, 2 = drift found, 1 = error.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if !report.Supports(o.Output) {
		return fmt.Errorf("invalid --output %q (want table|json|markdown|sarif|junit|html)", o.Output)
	}

	inv, err := loadOrBuildInventory(o.Path)
	if err != nil {
		return err
	}
	if len(inv.Units) == 0 {
		return fmt.Errorf("no units found under %s (run 'driftguard init' first)", o.Path)
	}

	root, err := filepath.Abs(o.Path)
	if err != nil {
		return err
	}

	results, hadError := detectAllUnits(ctx, inv, root, unitFilter, rf)

	// Consult the baseline: annotate each finding as new/known/acked/ignored and
	// scope the drift exit code accordingly. A missing baseline classifies every
	// finding as "new" (first-run behavior unchanged). detect NEVER mutates the
	// baseline — only `baseline`/`ack`/`ignore` do.
	bl, err := baseline.Load(baseline.Path(root))
	if err != nil {
		return err
	}
	actionable := false
	for i := range results {
		cs := bl.Classify(results[i].Findings)
		for j := range cs {
			results[i].Findings[j].Status = string(cs[j].Status)
		}
		if baseline.Actionable(cs, newOnly) {
			actionable = true
		}
	}

	if err := report.Render(defaultApp.out, o.Output, results); err != nil {
		return err
	}

	// Opt-in egress: deliver a redacted summary of NEW drift to configured sinks.
	if notifyFlag {
		cfg, cerr := config.Load(o.Path)
		if cerr != nil {
			return cerr
		}
		maybeNotify(ctx, cfg.Notify, root, results)
	}

	// Exit-code precedence: error (1) > actionable drift (2) > ok (0). An error
	// means the report is incomplete, so it outranks a clean/dirty signal.
	switch {
	case hadError:
		return Exit(ExitError, nil)
	case actionable:
		return Exit(ExitDrift, nil)
	default:
		return nil
	}
}

// detectAllUnits runs read-only detection across every unit (honoring a
// --unit filter), recording per-unit failures without aborting the run. Shared
// by `detect` and `baseline`.
func detectAllUnits(ctx context.Context, inv inventory.Inventory, root, unitFilter string, rf runnerFlags) (results []drift.Result, hadError bool) {
	for _, u := range inv.OrderedUnits() {
		if unitFilter != "" && u.Dir != unitFilter {
			continue
		}
		// Remote-execution backends (Terraform Cloud/HCP `cloud {}`, `backend
		// "remote"`) run plans server-side and reject the plan-to-file flow local
		// detection relies on. Degrade gracefully: skip with a clear note rather
		// than erroring, and don't count it as a failure.
		if u.Backend == "cloud" || u.Backend == "remote" {
			fmt.Fprintf(defaultApp.errOut, "unit %s: skipped (%s backend — run drift checks in your remote runner)\n", u.Dir, u.Backend)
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
	return results, hadError
}

// newDetector builds the right drift.Detector for a tool: the tfjson-backed
// detector for Terraform/OpenTofu/Terragrunt, or the Pulumi detector. This is
// where multi-tool support is dispatched.
func newDetector(ctx context.Context, tool, root, unitDir string, opts engine.RunnerOpts) (drift.Detector, error) {
	dir := filepath.Join(root, filepath.FromSlash(unitDir))
	switch tool {
	case "pulumi":
		r, err := pulumi.NewRunner(dir)
		if err != nil {
			return nil, err
		}
		return pulumi.NewDetector(r, unitDir), nil
	case "cloudformation":
		r, err := cfn.NewRunner(cfn.ResolveStack(dir), os.Getenv("AWS_REGION"))
		if err != nil {
			return nil, err
		}
		return cfn.NewDetector(r, unitDir), nil
	}
	r, err := engine.NewRunner(ctx, tool, dir, opts)
	if err != nil {
		return nil, err
	}
	return drift.NewTerraformDetector(r, unitDir), nil
}

// detectUnit builds a detector, runs a read-only preflight, and detects drift
// for a single unit. It is the shared per-unit path for detect and resolve.
// opts carries per-unit -var-file / -backend-config inputs (ignored by the
// non-HCL Pulumi/CloudFormation detectors).
func detectUnit(ctx context.Context, tool, root, unitDir string, opts engine.RunnerOpts) (drift.Result, error) {
	d, err := newDetector(ctx, tool, root, unitDir, opts)
	if err != nil {
		return drift.Result{Unit: unitDir}, err
	}
	if err := d.Preflight(ctx); err != nil {
		return drift.Result{Unit: unitDir}, err
	}
	return d.Detect(ctx)
}

// runnerFlags are the run-wide engine inputs shared by detect/resolve/verify.
type runnerFlags struct {
	varFiles      stringSliceFlag
	backendConfig stringSliceFlag
}

// forUnit merges a unit's recorded var-files/backend-config with the run-wide
// CLI flags into engine.RunnerOpts (per-unit values first, then CLI values).
func (rf runnerFlags) forUnit(u inventory.Unit) engine.RunnerOpts {
	return engine.RunnerOpts{
		VarFiles:      concatStrings(u.VarFiles, rf.varFiles),
		BackendConfig: concatStrings(u.BackendConfig, rf.backendConfig),
	}
}

func concatStrings(a []string, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)
	return out
}

// loadOrBuildInventory returns the persisted inventory if present, otherwise
// builds one on the fly from a filesystem scan.
func loadOrBuildInventory(path string) (inventory.Inventory, error) {
	inv, err := inventory.Load(inventory.Path(path))
	switch {
	case err == nil:
		return inv, nil
	case !errors.Is(err, os.ErrNotExist):
		// A present-but-unreadable/corrupt inventory is a real error. Surfacing it
		// (rather than silently re-scanning) stops a user from unknowingly running
		// against a different unit set than the one they persisted.
		return inventory.Inventory{}, fmt.Errorf("reading %s: %w", inventory.Path(path), err)
	}
	// No inventory on disk yet: build one on the fly from a filesystem scan.
	root, err := filepath.Abs(path)
	if err != nil {
		return inventory.Inventory{}, err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return inventory.Inventory{}, err
	}
	res, err := detect.Detect(root, cfg.ExcludeDirs)
	if err != nil {
		return inventory.Inventory{}, err
	}
	if res.Tool == detect.Unknown {
		return inventory.Inventory{}, fmt.Errorf("no IaC files found under %s", root)
	}
	return inventory.Build(root, res), nil
}
