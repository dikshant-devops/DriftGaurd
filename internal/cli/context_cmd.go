package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"

	"driftguard/internal/inventory"
	"driftguard/internal/repograph"
)

func init() {
	register(&Command{
		Name:    "context",
		Summary: "Show the saved repository graph (tree, json, or mermaid) and trace attribute provenance",
		Run:     runContext,
	})
}

func runContext(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("context")
	var o CommonOpts
	bindPath(fs, &o)
	var sel inventory.Selector
	bindSelector(fs, &sel)
	var format, trace string
	fs.StringVar(&format, "format", "tree", "tree|json|mermaid")
	fs.StringVar(&trace, "trace", "", "trace where an attribute is defined: ADDRESS.ATTR (requires --unit), e.g. module.app.aws_instance.this.instance_type")
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard context [--path DIR] [--env E] [--component C] [--format tree|json|mermaid] [--unit DIR --trace ADDR.ATTR]\n\n"+
			"Prints the repository context saved by 'driftguard init'. With --trace, shows\n"+
			"the provenance chain of one resource attribute and the single source literal\n"+
			"(if any) that drift would be codified into.\n\nFlags:\n")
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

	if trace != "" {
		if sel.Unit == "" {
			return fmt.Errorf("--trace requires --unit")
		}
		addr, attr, ok := splitTrace(trace)
		if !ok {
			return fmt.Errorf("--trace must be ADDRESS.ATTRIBUTE, got %q", trace)
		}
		t := g.Trace(sel.Unit, addr, attr)
		if format == "json" {
			enc := json.NewEncoder(defaultApp.out)
			enc.SetIndent("", "  ")
			return enc.Encode(t)
		}
		out := defaultApp.out
		for i, h := range t.Hops {
			fmt.Fprintf(out, "%d. %-16s %s", i+1, h.Kind, h.Name)
			if h.Owner != "" {
				fmt.Fprintf(out, "  (%s)", h.Owner)
			}
			fmt.Fprintf(out, "  %s:%d", h.Ref.File, h.Ref.Line)
			if h.Consumers > 1 {
				fmt.Fprintf(out, "  read x%d", h.Consumers)
			}
			if h.Instances > 1 {
				fmt.Fprintf(out, "  module instances x%d", h.Instances)
			}
			fmt.Fprintln(out)
		}
		if t.Target != nil {
			fmt.Fprintf(out, "=> codify target: %s %q at %s:%d (currently %s)\n", t.Target.Kind, t.Target.Name, t.Target.Ref.File, t.Target.Ref.Line, t.Target.Ref.Text)
		} else {
			fmt.Fprintf(out, "=> no safe codify target: %s\n", t.Reason)
		}
		return nil
	}

	units := g.Select(sel)
	switch format {
	case "json":
		enc := json.NewEncoder(defaultApp.out)
		enc.SetIndent("", " ")
		if sel.Empty() {
			return enc.Encode(g)
		}
		return enc.Encode(units)
	case "mermaid":
		return repograph.RenderMermaid(defaultApp.out, g, units)
	case "tree", "":
		return repograph.RenderTree(defaultApp.out, g, units)
	default:
		return fmt.Errorf("unsupported --format %q (tree|json|mermaid)", format)
	}
}

// splitTrace splits "module.app.aws_instance.this.instance_type" into the
// resource address and the attribute (the last dot-separated part).
func splitTrace(s string) (addr, attr string, ok bool) {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '.' {
			return s[:i], s[i+1:], i > 0 && i < len(s)-1
		}
		if s[i] == ']' {
			return "", "", false
		}
	}
	return "", "", false
}
