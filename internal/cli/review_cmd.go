package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"

	"driftguard/internal/config"
	"driftguard/internal/inventory"
	"driftguard/internal/llm"
	"driftguard/internal/repograph"
	"driftguard/internal/review"
)

func init() {
	register(&Command{
		Name:    "review",
		Summary: "Evaluate the repo against IaC best practices and print prioritized improvements (optionally with a model)",
		Run:     runReview,
	})
}

func runReview(ctx context.Context, args []string) error {
	fs := defaultApp.flagSet("review")
	var o CommonOpts
	bindPath(fs, &o)
	var sel inventory.Selector
	bindSelector(fs, &sel)
	var format string
	var useLLM bool
	var budget int
	var changedSince string
	fs.StringVar(&changedSince, "changed-since", "", "only units affected by changes since this git ref")
	fs.StringVar(&format, "output", "text", "text|markdown|json")
	fs.BoolVar(&useLLM, "llm", false, "add up to 6 model suggestions based on a compact summary (no source files are sent)")
	fs.IntVar(&budget, "token-budget", 8000, "max estimated model tokens for --llm")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard review [--path DIR] [--env E] [--component C] [--llm] [--output text|markdown|json]\n\n"+
			"Reviews the repo (after 'driftguard init') with zero-token deterministic checks:\n"+
			"lint rules plus environment parity, module version skew, copy-pasted resources,\n"+
			"lock files and Terragrunt root includes. Prints Critical / Should fix / Consider\n"+
			"with why + how to fix. --llm adds advisory model suggestions.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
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
	if stale := g.Stale(root); len(stale) > 0 {
		fmt.Fprintf(defaultApp.errOut, "warning: graph is stale (%d file(s) changed since init); re-run 'driftguard init'\n", len(stale))
	}
	units, err := selectGraphUnits(ctx, g, root, sel, changedSince)
	if err != nil {
		return err
	}
	opt := review.Options{}
	if useLLM {
		cfg, cerr := config.Load(o.Path)
		if cerr != nil {
			return cerr
		}
		if p, perr := newLLMProvider(cfg.LLM); perr != nil {
			fmt.Fprintf(defaultApp.errOut, "note: --llm requested but disabled: %v\n", perr)
		} else {
			opt.Client = &llm.Client{P: p, Budget: &llm.Budget{Limit: budget}, CacheDir: filepath.Join(root, ".driftguard", "cache", "llm")}
		}
	}
	rep := review.Run(ctx, g, root, units, opt)
	switch format {
	case "json":
		enc := json.NewEncoder(defaultApp.out)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	case "markdown":
		review.RenderMarkdown(defaultApp.out, rep)
	case "text", "", "table":
		review.RenderText(defaultApp.out, rep)
	default:
		return fmt.Errorf("unsupported --output %q (text|markdown|json)", format)
	}
	return nil
}
