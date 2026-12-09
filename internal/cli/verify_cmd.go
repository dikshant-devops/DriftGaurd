package cli

import (
	"context"
	"driftguard/internal/inventory"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"

	"driftguard/internal/engine"
	"driftguard/internal/verify"
)

func init() {
	register(&Command{
		Name:    "verify",
		Summary: "Run fmt + validate + plan and report whether the working tree is clean",
		Run:     runVerify,
	})
}

func runVerify(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("verify")
	var o CommonOpts
	bindCommon(fs, &o)
	var rf runnerFlags
	bindRunnerFlags(fs, &rf)
	var unitFilter inventory.Selector
	bindSelector(fs, &unitFilter)
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard verify [--path DIR] [--unit DIR] [--output table|json|markdown] [--var-file F] [--backend-config C]\n\n"+
			"Formats, validates, and plans each unit; reports whether config matches reality.\n"+
			"Exit: 0 = all clean, 2 = drift/validation issues, 1 = error.\n\nFlags:\n")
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

	var rows []verifyRow
	clean, hadError := true, false
	// Dependencies first (Terragrunt), and a per-unit failure is recorded and
	// reported rather than aborting the whole run — same contract as detect.
	for _, u := range inv.OrderedUnits() {
		if !unitFilter.Match(u) {
			continue
		}
		r, err := engine.NewRunner(ctx, inv.Tool, filepath.Join(root, filepath.FromSlash(u.Dir)), rf.forUnit(u))
		if err == nil {
			var rep verify.Report
			if rep, err = verify.Verify(ctx, r); err == nil {
				if !rep.Converged() {
					clean = false
				}
				rows = append(rows, verifyRow{
					Unit:      u.Dir,
					Formatted: len(rep.FmtChanged) == 0,
					Valid:     rep.Valid,
					PlanClean: rep.PlanClean,
					Converged: rep.Converged(),
				})
				continue
			}
		}
		hadError = true
		fmt.Fprintf(defaultApp.errOut, "unit %s: %v\n", u.Dir, err)
		rows = append(rows, verifyRow{Unit: u.Dir, Error: err.Error()})
	}
	if err := renderVerify(defaultApp.out, o.Output, rows); err != nil {
		return err
	}

	// Exit-code precedence: error (1) > drift (2) > ok (0).
	if hadError {
		return Exit(ExitError, nil)
	}
	if !clean {
		return Exit(ExitDrift, nil)
	}
	return nil
}

// verifyRow is one unit's verification outcome, in a shape suitable for
// table/json/markdown rendering.
type verifyRow struct {
	Unit      string `json:"unit"`
	Formatted bool   `json:"formatted"`
	Valid     bool   `json:"valid"`
	PlanClean bool   `json:"plan_clean"`
	Converged bool   `json:"converged"`
	Error     string `json:"error,omitempty"`
}

func renderVerify(w io.Writer, format string, rows []verifyRow) error {
	switch format {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Units []verifyRow `json:"units"`
		}{rows})
	case "markdown":
		fmt.Fprintln(w, "| Unit | Formatted | Valid | Plan | Converged |")
		fmt.Fprintln(w, "|------|-----------|-------|------|-----------|")
		for _, r := range rows {
			if r.Error != "" {
				fmt.Fprintf(w, "| %s | error: %s | | | |\n", r.Unit, r.Error)
				continue
			}
			fmt.Fprintf(w, "| %s | %v | %v | %s | %v |\n",
				r.Unit, r.Formatted, r.Valid, planState(r.PlanClean), r.Converged)
		}
		return nil
	default: // table
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "UNIT\tFORMATTED\tVALID\tPLAN\tCONVERGED")
		for _, r := range rows {
			if r.Error != "" {
				fmt.Fprintf(tw, "%s\terror\t-\t-\t-\n", r.Unit)
				continue
			}
			fmt.Fprintf(tw, "%s\t%v\t%v\t%s\t%v\n",
				r.Unit, r.Formatted, r.Valid, planState(r.PlanClean), r.Converged)
		}
		return tw.Flush()
	}
}

func planState(clean bool) string {
	if clean {
		return "no-op"
	}
	return "changes"
}
