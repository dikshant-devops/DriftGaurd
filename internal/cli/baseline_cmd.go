package cli

import (
	"context"
	"driftguard/internal/inventory"
	"fmt"
	"path/filepath"
	"sort"
	"text/tabwriter"
	"time"

	"driftguard/internal/baseline"
	"driftguard/internal/drift"
)

func init() {
	register(&Command{
		Name:    "baseline",
		Summary: "Record current drift as the accepted baseline (new drift is flagged later)",
		Run:     runBaseline,
	})
	register(&Command{
		Name:    "status",
		Summary: "Show the drift baseline (tracked, acknowledged, and ignored findings)",
		Run:     runStatus,
	})
	register(&Command{
		Name:    "ack",
		Summary: "Acknowledge a resource's drift so it stops counting until it changes",
		Run:     runAck,
	})
	register(&Command{
		Name:    "ignore",
		Summary: "Add an ignore rule for a resource or attribute",
		Run:     runIgnore,
	})
}

// runBaseline runs read-only detection and records the current findings as the
// accepted baseline. It never applies and only writes .driftguard/state.json.
func runBaseline(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("baseline")
	var o CommonOpts
	bindPath(fs, &o)
	var rf runnerFlags
	bindRunnerFlags(fs, &rf)
	var unitFilter inventory.Selector
	bindSelector(fs, &unitFilter)
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard baseline [--path DIR] [--unit DIR] [--var-file F] [--backend-config C]\n\n"+
			"Runs read-only detection and records the current findings as the accepted\n"+
			"baseline in .driftguard/state.json. Afterward 'driftguard detect --new-only'\n"+
			"flags only drift that is new relative to this baseline. Never applies.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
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

	results, hadError := detectAllUnits(ctx, inv, root, unitFilter, rf)

	p := baseline.Path(root)
	bl, err := baseline.Load(p)
	if err != nil {
		return err
	}
	var all []drift.Finding
	for _, r := range results {
		all = append(all, r.Findings...)
	}
	bl.Record(all, time.Now())
	if err := baseline.Save(p, bl); err != nil {
		return err
	}

	fmt.Fprintf(defaultApp.out, "Recorded %d finding(s) across %d unit(s) as the baseline in %s\n", len(all), len(results), p)
	if hadError {
		// Some units could not be detected, so the baseline is incomplete.
		return Exit(ExitError, nil)
	}
	return nil
}

// runStatus prints the persisted baseline without running detection.
func runStatus(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("status")
	var o CommonOpts
	bindPath(fs, &o)
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard status [--path DIR]\n\n"+
			"Shows the drift baseline: tracked findings, acknowledgements, and ignore\n"+
			"rules from .driftguard/state.json.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	root, err := filepath.Abs(o.Path)
	if err != nil {
		return err
	}
	p := baseline.Path(root)
	bl, err := baseline.Load(p)
	if err != nil {
		return err
	}

	out := defaultApp.out
	if len(bl.Entries) == 0 && len(bl.Ignores) == 0 {
		fmt.Fprintf(out, "No baseline recorded yet (%s). Run 'driftguard baseline' to establish one.\n", p)
		return nil
	}

	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "UNIT\tADDRESS\tKIND\tACKED\tFIRST SEEN\tLAST SEEN")
	keys := make([]string, 0, len(bl.Entries))
	for k := range bl.Entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e := bl.Entries[k]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%s\t%s\n", e.Unit, e.Address, e.Kind, e.Acked, e.FirstSeen, e.LastSeen)
	}
	tw.Flush()

	if len(bl.Ignores) > 0 {
		fmt.Fprintln(out, "\nIgnore rules:")
		for _, r := range bl.Ignores {
			if r.Attr != "" {
				fmt.Fprintf(out, "  - %s (attr: %s)\n", r.Address, r.Attr)
			} else {
				fmt.Fprintf(out, "  - %s\n", r.Address)
			}
		}
	}
	return nil
}

// runAck acknowledges a resource's drift in the baseline.
func runAck(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("ack")
	var o CommonOpts
	bindPath(fs, &o)
	var unit string
	fs.StringVar(&unit, "unit", "", "scope the ack to a single unit dir")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard ack [--path DIR] [--unit DIR] <address>\n\n"+
			"Acknowledges a resource's drift so it stops counting toward the drift exit\n"+
			"code until its values materially change.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return fmt.Errorf("usage: driftguard ack [--unit DIR] <address>")
	}
	address := rest[0]

	root, err := filepath.Abs(o.Path)
	if err != nil {
		return err
	}
	p := baseline.Path(root)
	bl, err := baseline.Load(p)
	if err != nil {
		return err
	}
	n := bl.Ack(unit, address)
	if n == 0 {
		scope := ""
		if unit != "" {
			scope = fmt.Sprintf(" in unit %q", unit)
		}
		return fmt.Errorf("no baseline entry matches %q%s; run 'driftguard baseline' first or check 'driftguard status'", address, scope)
	}
	if err := baseline.Save(p, bl); err != nil {
		return err
	}
	fmt.Fprintf(defaultApp.out, "Acknowledged %d finding(s) for %s\n", n, address)
	return nil
}

// runIgnore adds an ignore rule to the baseline.
func runIgnore(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("ignore")
	var o CommonOpts
	bindPath(fs, &o)
	var attr string
	fs.StringVar(&attr, "attr", "", "restrict the ignore to a drifted attribute name (glob)")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard ignore [--path DIR] [--attr ATTR] <address-glob>\n\n"+
			"Adds an ignore rule to .driftguard/state.json. Matching drift is suppressed\n"+
			"(never counts or alerts). Without --attr the whole resource is ignored; with\n"+
			"--attr only that attribute is (e.g. --attr tags).\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 1 {
		return fmt.Errorf("usage: driftguard ignore [--attr ATTR] <address-glob>")
	}

	root, err := filepath.Abs(o.Path)
	if err != nil {
		return err
	}
	p := baseline.Path(root)
	bl, err := baseline.Load(p)
	if err != nil {
		return err
	}
	bl.AddIgnore(baseline.Rule{Address: rest[0], Attr: attr})
	if err := baseline.Save(p, bl); err != nil {
		return err
	}
	if attr != "" {
		fmt.Fprintf(defaultApp.out, "Ignoring attribute %q on %s\n", attr, rest[0])
	} else {
		fmt.Fprintf(defaultApp.out, "Ignoring resource %s\n", rest[0])
	}
	return nil
}
