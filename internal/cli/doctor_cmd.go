package cli

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"text/tabwriter"

	"driftguard/internal/cloudauth"
	"driftguard/internal/llm"
	"driftguard/internal/repograph"
)

func init() {
	register(&Command{
		Name:    "doctor",
		Summary: "Check the local setup: tools on PATH, repo graph freshness, read-only identity, model profile",
		Run:     runDoctor,
	})
}

// doctorTools are looked up on PATH only — never executed — so doctor can't
// touch a cloud or run an IaC command.
var doctorTools = []struct {
	name, role string
	needed     bool
}{
	{"terraform", "plan/validate (or tofu)", true},
	{"tofu", "OpenTofu alternative to terraform", false},
	{"terragrunt", "Terragrunt repos", false},
	{"tflint", "lint gate", false},
	{"checkov", "security scan (or trivy)", false},
	{"trivy", "security scan (or checkov)", false},
	{"aws", "AWS read-only auth check", false},
	{"gcloud", "GCP read-only auth check", false},
	{"git", "ci --pr", false},
	{"infracost", "cost delta in reports", false},
}

func runDoctor(_ context.Context, args []string) error {
	fs := defaultApp.flagSet("doctor")
	var o CommonOpts
	bindPath(fs, &o)
	fs.Usage = func() {
		fmt.Fprint(defaultApp.errOut, "Usage: driftguard doctor [--path DIR]\n\nReports what is installed and configured. Never runs a tool or contacts a cloud.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	out := defaultApp.out
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TOOL\tSTATUS\tUSED FOR")
	problems := 0
	haveTF := false
	for _, t := range doctorTools {
		p, err := exec.LookPath(t.name)
		status := "found " + p
		if err != nil {
			status = "missing"
		} else if t.name == "terraform" || t.name == "tofu" {
			haveTF = true
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", t.name, status, t.role)
	}
	_ = tw.Flush()
	if !haveTF {
		problems++
		fmt.Fprintln(out, "PROBLEM: neither terraform nor tofu is on PATH (needed for drift/plan).")
	}

	root, _ := filepath.Abs(o.Path)
	if g, err := repograph.Require(o.Path); err != nil {
		problems++
		fmt.Fprintf(out, "graph:   %v\n", err)
	} else if stale := g.Stale(root); len(stale) > 0 {
		problems++
		fmt.Fprintf(out, "graph:   STALE (%d file(s) changed since init) — run 'driftguard init'\n", len(stale))
	} else {
		fmt.Fprintf(out, "graph:   ok (%s, %d units, envs: %v)\n", g.Tool, len(g.Units), g.Envs)
	}

	if st, err := cloudauth.Load(); err != nil {
		problems++
		fmt.Fprintf(out, "auth:    %v\n", err)
	} else if p, ok := st.ActiveProfile(); !ok {
		problems++
		fmt.Fprintln(out, "auth:    no read-only identity configured — run 'driftguard auth aws|gcp ...'")
	} else if p.VerifiedAt.IsZero() {
		fmt.Fprintf(out, "auth:    %s profile %q configured, not yet verified — run 'driftguard auth check'\n", p.Cloud, p.Name)
	} else {
		fmt.Fprintf(out, "auth:    %s %s verified read-only at %s\n", p.Cloud, p.Principal, p.VerifiedAt.Format("2006-01-02 15:04Z"))
	}

	if ks, err := llm.LoadKeys(); err != nil {
		fmt.Fprintf(out, "models:  %v\n", err)
	} else if p, ok := ks.Profiles[ks.Active]; ok {
		fmt.Fprintf(out, "models:  active %q (%s, model %s, key %s) — optional\n", ks.Active, p.Kind, orNone(p.Model), llm.MaskKey(p.APIKey))
	} else {
		fmt.Fprintln(out, "models:  none configured (optional; 'driftguard models add <kind>' enables --llm)")
	}
	if problems > 0 {
		fmt.Fprintf(out, "\n%d problem(s) found.\n", problems)
		return Exit(ExitError, nil)
	}
	fmt.Fprintln(out, "\nAll set.")
	return nil
}
