package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"driftguard/internal/config"
	"driftguard/internal/inventory"
	"driftguard/internal/scaffold"
)

func init() {
	register(&Command{
		Name:    "build",
		Summary: "Scaffold a new Terraform or Terragrunt platform",
		Run:     runBuild,
	})
}

func runBuild(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("build")
	var (
		tool    string
		name    string
		cloud   string
		dir     string
		envs    string
		regions string
		modules string
		spec    string
		dryRun  bool
		add     bool
		force   bool
	)
	fs.StringVar(&tool, "tool", "", "terraform | terragrunt")
	fs.StringVar(&name, "name", "", "platform/project name")
	fs.StringVar(&cloud, "cloud", "", "aws | gcp | azure | none")
	fs.StringVar(&dir, "dir", ".", "output directory")
	fs.StringVar(&envs, "envs", "dev,stage,prod", "comma-separated environments")
	fs.StringVar(&regions, "regions", "us-east-1", "comma-separated regions")
	fs.StringVar(&modules, "modules", "", "comma-separated starter modules (e.g. network)")
	fs.StringVar(&spec, "spec", "", "generate from a JSON spec file (reproducible; skips prompts)")
	fs.BoolVar(&dryRun, "dry-run", false, "print the files that would be generated, without writing")
	fs.BoolVar(&add, "add", false, "write only files that do not already exist (idempotent add)")
	fs.BoolVar(&force, "force", false, "overwrite existing files")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard build --tool terraform|terragrunt [--cloud aws|gcp|azure] [--name N] [--dir DIR]\n"+
			"                        [--envs a,b] [--regions x,y] [--modules network] [--spec f.json] [--dry-run] [--add] [--force]\n\n"+
			"Scaffolds a canonical project layout with pinned providers, the matching\n"+
			"remote-state backend, a state-backend bootstrap module, and governance files.\n"+
			"Missing --tool/--name/--cloud are prompted interactively (skipped with --spec).\n"+
			"--dry-run prints the file tree without writing; --add writes only new files.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	if spec != "" {
		sp, err := loadBuildSpec(spec)
		if err != nil {
			return err
		}
		tool, name, cloud = sp.Tool, sp.Name, sp.Cloud
		if len(sp.Envs) > 0 {
			envs = strings.Join(sp.Envs, ",")
		}
		if len(sp.Regions) > 0 {
			regions = strings.Join(sp.Regions, ",")
		}
		if len(sp.Modules) > 0 {
			modules = strings.Join(sp.Modules, ",")
		}
	} else {
		reader := bufio.NewReader(os.Stdin)
		if tool == "" {
			tool = prompt(reader, "Tool (terraform/terragrunt)", "terraform")
		}
		if name == "" {
			name = prompt(reader, "Platform name", "platform")
		}
		if cloud == "" {
			cloud = prompt(reader, "Cloud (aws/gcp/azure/none)", "aws")
		}
	}
	if tool != "terraform" && tool != "terragrunt" {
		return fmt.Errorf("invalid --tool %q (want terraform|terragrunt)", tool)
	}

	opts := scaffold.Options{
		Tool:         tool,
		Name:         name,
		Cloud:        cloud,
		Dir:          dir,
		Envs:         splitCSV(envs),
		Regions:      splitCSV(regions),
		Modules:      splitCSV(modules),
		Force:        force,
		SkipExisting: add,
		DryRun:       dryRun,
	}
	written, err := scaffold.Generate(opts)
	if err != nil {
		return err
	}

	out := defaultApp.out
	if dryRun {
		fmt.Fprintf(out, "Dry run: %s platform %q would write %d file(s) to %s:\n", tool, name, len(written), dir)
		for _, f := range written {
			fmt.Fprintf(out, "  + %s\n", f)
		}
		return nil
	}

	fmt.Fprintf(out, "Scaffolded %s platform %q in %s (%d files):\n", tool, name, dir, len(written))
	for _, f := range written {
		fmt.Fprintf(out, "  + %s\n", f)
	}

	if add {
		fmt.Fprintf(out, "\nAdded new files (existing left untouched). Run 'cd %s && driftguard init' to refresh the inventory.\n", dir)
		return nil
	}

	// Close the loop: because we know exactly which units, backends, and layout
	// we generated, write an authoritative inventory + config so `driftguard
	// detect` runs with no re-scan and none of the regex-detector's guesswork.
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	inv := scaffoldInventory(tool, cloud, absDir, opts.Envs, opts.Regions)
	if err := inventory.Save(inventory.Path(dir), inv); err != nil {
		return fmt.Errorf("writing inventory: %w", err)
	}
	cfg := config.Default()
	cfg.Tool = tool
	if cloud != "" {
		cfg.Cloud = cloud
	}
	cfg.Path = "."
	if err := config.Save(config.ProjectConfigPath(dir), cfg); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}
	fmt.Fprintf(out, "  + .driftguard/config.json\n  + .driftguard/inventory.json\n")

	fmt.Fprintf(out, "\nNext: cd %s && driftguard detect   (inventory already written — no 'init' needed)\n", dir)
	return nil
}

// scaffoldInventory builds the authoritative inventory for a freshly-generated
// project from what we know we emitted (units + their backend).
func scaffoldInventory(tool, cloud, root string, envs, regions []string) inventory.Inventory {
	if len(envs) == 0 {
		envs = []string{"dev", "stage", "prod"}
	}
	if len(regions) == 0 {
		regions = []string{"us-east-1"}
	}
	inv := inventory.Inventory{Version: inventory.SchemaVersion, Tool: tool, Root: root}
	switch tool {
	case "terraform":
		b := backendType(cloud)
		for _, e := range envs {
			inv.Units = append(inv.Units, inventory.Unit{Dir: "environments/" + e, Backend: b})
		}
	case "terragrunt":
		b := backendType(cloud)
		for _, e := range envs {
			for _, r := range regions {
				inv.Units = append(inv.Units, inventory.Unit{Dir: e + "/" + r + "/app", Backend: b})
			}
		}
	}
	return inv
}

// backendType maps a cloud to its Terraform backend name.
func backendType(cloud string) string {
	switch cloud {
	case "aws":
		return "s3"
	case "gcp":
		return "gcs"
	case "azure":
		return "azurerm"
	default:
		return "local"
	}
}

// buildSpec is the JSON shape accepted by `build --spec`.
type buildSpec struct {
	Tool    string   `json:"tool"`
	Name    string   `json:"name"`
	Cloud   string   `json:"cloud"`
	Envs    []string `json:"envs"`
	Regions []string `json:"regions"`
	Modules []string `json:"modules"`
}

func loadBuildSpec(path string) (buildSpec, error) {
	var s buildSpec
	data, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("spec %s: %w", path, err)
	}
	return s, nil
}

func prompt(r *bufio.Reader, label, def string) string {
	fmt.Fprintf(defaultApp.errOut, "%s [%s]: ", label, def)
	line, _ := r.ReadString('\n')
	line = strings.TrimSpace(line)
	if line == "" {
		return def
	}
	return line
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
