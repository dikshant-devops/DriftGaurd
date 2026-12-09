package cli

import (
	"context"
	"driftguard/internal/inventory"
	"fmt"
	"path/filepath"
	"time"

	"driftguard/internal/baseline"
	"driftguard/internal/config"
	"driftguard/internal/report"
)

func init() {
	register(&Command{
		Name:    "guard",
		Summary: "Continuously watch for drift and notify on NEW findings",
		Run:     runGuard,
	})
}

func runGuard(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("guard")
	var o CommonOpts
	bindPath(fs, &o)
	var rf runnerFlags
	bindRunnerFlags(fs, &rf)
	var unitFilter inventory.Selector
	bindSelector(fs, &unitFilter)
	var interval time.Duration
	fs.DurationVar(&interval, "interval", 0, "repeat every duration (e.g. 15m); 0 = one-shot")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard guard [--path DIR] [--unit DIR] [--interval 15m] [--var-file F] [--backend-config C]\n\n"+
			"Sweeps the inventory for drift, classifies each finding against the baseline,\n"+
			"and delivers a redacted summary of NEW drift to the sinks enabled in config.\n"+
			"With --interval it runs as a daemon until SIGTERM/Ctrl-C; without it, one sweep\n"+
			"then exit (compose with cron/systemd/k8s CronJob). Never applies; read-only wrt\n"+
			"the baseline. One-shot exit codes: 0 = no new drift, 2 = new drift, 1 = error.\n\nFlags:\n")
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
	cfg, err := config.Load(o.Path)
	if err != nil {
		return err
	}

	// sweep runs one detection pass, classifies against the baseline, notifies on
	// NEW drift, and reports counts. It never crashes on a per-unit or sink error.
	sweep := func() (newCount int, hadError bool) {
		results, hadError := detectAllUnits(ctx, inv, root, unitFilter, rf)
		bl, berr := baseline.Load(baseline.Path(root))
		if berr != nil {
			fmt.Fprintf(defaultApp.errOut, "guard: %v\n", berr)
			return 0, true
		}
		for i := range results {
			cs := bl.Classify(results[i].Findings)
			for j := range cs {
				results[i].Findings[j].Status = string(cs[j].Status)
			}
		}
		nf := newFindings(results)
		if len(nf) > 0 {
			maybeNotify(ctx, cfg.Notify, root, results)
		}
		s := report.Summarize(results)
		fmt.Fprintf(defaultApp.out, "guard: %d unit(s), %d finding(s), %d new\n", s.Units, s.Findings, len(nf))
		return len(nf), hadError
	}

	if interval <= 0 {
		newCount, hadError := sweep()
		switch {
		case hadError:
			return Exit(ExitError, nil)
		case newCount > 0:
			return Exit(ExitDrift, nil)
		default:
			return nil
		}
	}

	fmt.Fprintf(defaultApp.errOut, "guard: sweeping every %s (SIGTERM/Ctrl-C to stop)\n", interval)
	sweep() // an immediate first sweep, then on the ticker
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			fmt.Fprintln(defaultApp.errOut, "guard: shutting down")
			return nil
		case <-t.C:
			sweep()
		}
	}
}
