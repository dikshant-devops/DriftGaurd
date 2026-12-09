package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"driftguard/internal/config"
	"driftguard/internal/detect"
	"driftguard/internal/inventory"
	"driftguard/internal/repograph"
)

func init() {
	register(&Command{
		Name:    "init",
		Summary: "Scan a repo, detect the IaC tool, and save its context graph (units, envs, modules, provenance)",
		Run:     runInit,
	})
}

func runInit(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("init")
	var o CommonOpts
	bindPath(fs, &o)
	var toolOverride string
	fs.StringVar(&toolOverride, "tool", "", "force tool: terraform|opentofu|terragrunt (default: auto-detect)")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard init [--path DIR] [--tool terraform|terragrunt]\n\n"+
			"Detects the IaC tool, discovers units/environments/modules, parses every\n"+
			"Terraform/Terragrunt file (no tools run, no cloud access) and writes\n"+
			".driftguard/{config,inventory,graph}.json. Re-run after structural changes;\n"+
			"other commands warn when the graph is stale.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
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

	res, err := detect.Detect(root, cfg.ExcludeDirs)
	if err != nil {
		return fmt.Errorf("scanning %s: %w", root, err)
	}
	if toolOverride != "" {
		res.Tool = detect.Tool(toolOverride)
	}
	if res.Tool == detect.Unknown {
		return fmt.Errorf("no Terraform (.tf) or Terragrunt (terragrunt.hcl) files found under %s", root)
	}

	inv := inventory.Build(root, res)

	// Persist config (tool + path) and inventory.
	cfg.Tool = inv.Tool
	cfg.Path = o.Path
	if err := config.Save(config.ProjectConfigPath(o.Path), cfg); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	if err := inventory.Save(inventory.Path(o.Path), inv); err != nil {
		return fmt.Errorf("writing inventory: %w", err)
	}
	g, err := repograph.Build(root, inv)
	if err != nil {
		return fmt.Errorf("building repository graph: %w", err)
	}
	if err := repograph.Save(repograph.Path(o.Path), g); err != nil {
		return fmt.Errorf("writing graph: %w", err)
	}

	// Summary.
	out := defaultApp.out
	fmt.Fprintf(out, "Detected tool: %s\n", inv.Tool)
	fmt.Fprintf(out, "Units found:   %d\n", len(inv.Units))
	if envs := inv.Envs(); len(envs) > 0 {
		fmt.Fprintf(out, "Environments:  %s\n", strings.Join(envs, ", "))
	}
	fmt.Fprintf(out, "Local modules: %d\n", len(g.Modules))
	for _, u := range inv.Units {
		line := "  - " + u.Dir
		if u.Env != "" {
			line += fmt.Sprintf("  [env: %s]", u.Env)
		}
		if u.Backend != "" {
			line += fmt.Sprintf("  [backend: %s]", u.Backend)
		}
		if len(u.DependsOn) > 0 {
			line += fmt.Sprintf("  [deps: %v]", u.DependsOn)
		}
		fmt.Fprintln(out, line)
	}
	for _, n := range g.Notes {
		fmt.Fprintf(out, "note: %s\n", n)
	}
	fmt.Fprintf(out, "\nWrote %s, %s and %s\n", config.ProjectConfigPath(o.Path), inventory.Path(o.Path), repograph.Path(o.Path))
	fmt.Fprintln(out, "Next: 'driftguard context' to view the graph, 'driftguard lint' to check modules.")
	return nil
}
