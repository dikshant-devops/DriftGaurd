package cli

import (
	"context"
	"fmt"
	"path/filepath"

	"driftguard/internal/config"
	"driftguard/internal/detect"
	"driftguard/internal/inventory"
)

func init() {
	register(&Command{
		Name:    "init",
		Summary: "Scan a folder, detect the IaC tool, and build the inventory",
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
			"Detects the IaC tool, discovers units, and writes .driftguard/{config,inventory}.json\n\nFlags:\n")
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

	// Summary.
	out := defaultApp.out
	fmt.Fprintf(out, "Detected tool: %s\n", inv.Tool)
	fmt.Fprintf(out, "Units found:   %d\n", len(inv.Units))
	for _, u := range inv.Units {
		line := "  - " + u.Dir
		if u.Backend != "" {
			line += fmt.Sprintf("  [backend: %s]", u.Backend)
		}
		if len(u.DependsOn) > 0 {
			line += fmt.Sprintf("  [deps: %v]", u.DependsOn)
		}
		fmt.Fprintln(out, line)
	}
	for _, n := range inv.Notes {
		fmt.Fprintf(out, "note: %s\n", n)
	}
	fmt.Fprintf(out, "\nWrote %s and %s\n", config.ProjectConfigPath(o.Path), inventory.Path(o.Path))
	return nil
}
