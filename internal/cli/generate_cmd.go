package cli

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"driftguard/internal/config"
	"driftguard/internal/detect"
	"driftguard/internal/findings"
	"driftguard/internal/generate"
	"driftguard/internal/inventory"
	"driftguard/internal/lint"
	"driftguard/internal/llm"
	"driftguard/internal/repograph"
)

func init() {
	register(&Command{
		Name:    "generate",
		Summary: "Create a module (optionally from the registry) or add one to an environment",
		Run:     runGenerate,
	})
}

// newRegistry builds the Terraform Registry client; tests swap in a fake.
var newRegistry = generate.NewRegistry

const generateUsage = `Usage:
  driftguard generate module NAME [--from registry:NS/NAME/PROVIDER[@VERSION]] [--describe "..."] [--llm] [--dry-run]
  driftguard generate add MODULE --env ENV --component NAME [--dry-run]

Requires 'driftguard init'. New modules go under the repo's modules root with
versions/variables/main/outputs/README; --from uses the public Terraform
Registry module's real inputs/outputs as the reference and pins it. 'add' wires
an existing local module into an environment the way that environment is laid
out (Terragrunt unit or Terraform module block), reusing input values from a
sibling environment. Output is formatted, linted, and never overwrites files.
`

func runGenerate(ctx context.Context, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprint(defaultApp.errOut, generateUsage)
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			return Exit(ExitOK, nil)
		}
		return Exit(ExitError, nil)
	}
	sub, rest := args[0], args[1:]
	fs := defaultApp.flagSet("generate " + sub)
	var o CommonOpts
	bindPath(fs, &o)
	var from, describe, env, component string
	var useLLM, dryRun bool
	fs.StringVar(&from, "from", "", "module: reference registry module NS/NAME/PROVIDER[@VERSION]")
	fs.StringVar(&describe, "describe", "", "module: what the module should do (README; with --llm, drafts main.tf)")
	fs.BoolVar(&useLLM, "llm", false, "module: let the configured model draft main.tf from --describe (kept only if it parses and lints)")
	fs.StringVar(&env, "env", "", "add: target environment")
	fs.StringVar(&component, "component", "", "add: name of the new unit / module call")
	fs.BoolVar(&dryRun, "dry-run", false, "print the files instead of writing them")
	fs.Usage = func() { fmt.Fprint(defaultApp.errOut, generateUsage+"\nFlags:\n"); fs.PrintDefaults() }
	pos, err := parseInterleaved(fs, rest)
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

	var plan generate.Plan
	switch sub {
	case "module":
		if len(pos) != 1 {
			return fmt.Errorf("usage: driftguard generate module NAME [--from ...]")
		}
		mo := generate.ModuleOptions{Name: pos[0], Describe: describe}
		if from != "" {
			ns, name, prov, ver, err := generate.ParseRef(from)
			if err != nil {
				return err
			}
			reg, err := newRegistry()
			if err != nil {
				return err
			}
			ref, err := reg.Fetch(ctx, ns, name, prov, ver)
			if err != nil {
				return err
			}
			mo.Ref = &ref
		}
		if useLLM {
			cfg, cerr := config.Load(o.Path)
			if cerr != nil {
				return cerr
			}
			if p, perr := newLLMProvider(cfg.LLM); perr != nil {
				fmt.Fprintf(defaultApp.errOut, "note: --llm requested but disabled: %v\n", perr)
			} else {
				mo.Client = &llm.Client{P: p, Budget: &llm.Budget{Limit: 12000}, CacheDir: filepath.Join(root, ".driftguard", "cache", "llm")}
			}
		}
		if plan, err = generate.Module(ctx, g, root, mo); err != nil {
			return err
		}
	case "add":
		if len(pos) != 1 || env == "" || component == "" {
			return fmt.Errorf("usage: driftguard generate add MODULE --env ENV --component NAME")
		}
		if plan, err = generate.Add(g, root, generate.AddOptions{Module: pos[0], Env: env, Component: component}); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unknown generate subcommand %q\n\n%s", sub, generateUsage)
	}

	if dryRun {
		for _, f := range plan.Files {
			fmt.Fprintf(defaultApp.out, "--- %s\n%s\n", f.Path, f.Content)
		}
		for _, n := range plan.Notes {
			fmt.Fprintf(defaultApp.out, "note: %s\n", n)
		}
		return nil
	}

	// Validate before keeping: write, rebuild the graph, lint what changed;
	// any error-level finding removes the new files again.
	before := lint.Check(g, g.Units, lint.Options{})
	written, err := generate.Write(root, plan)
	if err != nil {
		removeFiles(root, written)
		return err
	}
	inv, err := buildInventory(o.Path)
	if err != nil {
		removeFiles(root, written)
		return err
	}
	ng, err := repograph.Build(root, inv)
	if err != nil {
		removeFiles(root, written)
		return err
	}
	after := lint.Check(ng, ng.Units, lint.Options{})
	if sub == "module" {
		// A new module is not called by anything yet, so lint it directly.
		dir := path.Dir(plan.Files[0].Path)
		cfg, notes := repograph.ParseModule(root, dir)
		if len(notes) > 0 {
			removeFiles(root, written)
			return fmt.Errorf("generated module does not parse: %s", strings.Join(notes, "; "))
		}
		after.Merge(lint.CheckModule(cfg, dir))
	}
	if introduced := newErrors(before, after); len(introduced) > 0 {
		removeFiles(root, written)
		_ = findings.Render(defaultApp.errOut, "table", findings.Report{Findings: introduced})
		return fmt.Errorf("generated code failed the lint gate; nothing was kept")
	}
	if err := repograph.Save(repograph.Path(o.Path), ng); err != nil {
		return err
	}
	if err := inventorySave(o.Path, inv); err != nil {
		return err
	}
	for _, f := range written {
		fmt.Fprintf(defaultApp.out, "created %s\n", f)
	}
	for _, n := range plan.Notes {
		fmt.Fprintf(defaultApp.out, "note: %s\n", n)
	}
	fmt.Fprintln(defaultApp.out, "Passed the lint gate; graph updated. Run 'driftguard lint --validate' for a full terraform validate.")
	return nil
}

func removeFiles(root string, files []string) {
	for _, f := range files {
		_ = os.Remove(filepath.Join(root, filepath.FromSlash(f)))
	}
}

// buildInventory rescans the repo (new units may have been generated).
func buildInventory(p string) (inventory.Inventory, error) {
	root, err := filepath.Abs(p)
	if err != nil {
		return inventory.Inventory{}, err
	}
	cfg, err := config.Load(p)
	if err != nil {
		return inventory.Inventory{}, err
	}
	res, err := detect.Detect(root, cfg.ExcludeDirs)
	if err != nil {
		return inventory.Inventory{}, err
	}
	return inventory.Build(root, res), nil
}

func inventorySave(p string, inv inventory.Inventory) error {
	return inventory.Save(inventory.Path(p), inv)
}
