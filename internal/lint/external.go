package lint

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"driftguard/internal/engine"
	"driftguard/internal/findings"
	"driftguard/internal/repograph"
)

// GateOptions configures a full lint/validation gate run.
type GateOptions struct {
	Rules    Options
	Exec     engine.ToolExec // nil = built-in rules only
	Validate bool            // run `init -backend=false` + `validate` (downloads providers: network)
	Strict   bool            // a missing external tool is an error instead of a note
	Tool     string          // terraform | opentofu | terragrunt | mixed
}

// Gate runs the built-in rules plus every available external linter over the
// selected units and the local modules they use. It is the check every drift
// fix, generated module, and LLM edit must pass.
func Gate(ctx context.Context, g *repograph.Graph, root string, units []repograph.Unit, opt GateOptions) findings.Report {
	rep := Check(g, units, opt.Rules)
	if opt.Exec == nil {
		rep.Note("external linters not run (built-in rules only)")
		return rep
	}
	defer opt.Exec.Close()

	tfBin := "terraform"
	if opt.Tool == "opentofu" {
		tfBin = "tofu"
	}
	have := func(tool string) bool {
		if opt.Exec.Available(tool) {
			return true
		}
		if opt.Strict {
			rep.Add(findings.Finding{Rule: "DG100", Severity: findings.Error, Source: "driftguard",
				Message: tool + " is not installed (required by --strict)", Fix: "install " + tool + " or drop --strict"})
		} else {
			rep.Note("%s not installed; skipped", tool)
		}
		return false
	}

	// Terraform code dirs: unit roots with .tf files and every local module.
	tfDirs := tfDirsFor(g, units)
	if len(tfDirs) > 0 && have(tfBin) {
		for _, d := range tfDirs {
			rep.Merge(fmtCheck(ctx, opt.Exec, tfBin, root, d))
			if opt.Validate {
				rep.Merge(validate(ctx, opt.Exec, tfBin, root, d))
			}
		}
	}
	if len(tfDirs) > 0 && have("tflint") {
		for _, d := range tfDirs {
			rep.Merge(tflint(ctx, opt.Exec, root, d))
		}
	}
	var tgUnits []repograph.Unit
	for _, u := range units {
		if u.TG != nil {
			tgUnits = append(tgUnits, u)
		}
	}
	if len(tgUnits) > 0 && have("terragrunt") {
		newCLI := terragruntNewCLI(ctx, opt.Exec, root)
		for _, u := range tgUnits {
			rep.Merge(terragruntCheck(ctx, opt.Exec, root, u, newCLI))
		}
	}
	// Security scanners are optional extras: absence is never an error.
	if opt.Exec.Available("checkov") {
		for _, d := range tfDirs {
			rep.Merge(checkov(ctx, opt.Exec, root, d))
		}
	} else if opt.Exec.Available("trivy") {
		for _, d := range tfDirs {
			rep.Merge(trivy(ctx, opt.Exec, root, d))
		}
	} else {
		rep.Note("no security scanner (checkov or trivy) installed; skipped")
	}
	rep.Sort()
	return rep
}

func tfDirsFor(g *repograph.Graph, units []repograph.Unit) []string {
	seen := map[string]bool{}
	var out []string
	add := func(d string) {
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	mods := map[string]bool{}
	for _, u := range units {
		if u.Config != nil {
			add(u.Dir)
			collectModules(g, u.Config, mods)
		}
		if u.ModuleDir != "" {
			mods[u.ModuleDir] = true
			if c := g.Modules[u.ModuleDir]; c != nil {
				collectModules(g, c, mods)
			}
		}
	}
	for _, d := range sortedKeys(mods) {
		add(d)
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func abs(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }

func relFile(dir, file string) string {
	file = strings.TrimPrefix(filepath.ToSlash(file), "./")
	file = strings.TrimPrefix(file, "/")
	if dir == "." || dir == "" || strings.HasPrefix(file, dir+"/") {
		return file
	}
	return dir + "/" + file
}

func fmtCheck(ctx context.Context, x engine.ToolExec, bin, root, dir string) findings.Report {
	var rep findings.Report
	res, err := x.Run(ctx, abs(root, dir), bin, "fmt", "-check", "-list=true", "-no-color")
	if err != nil {
		rep.Note("%s fmt in %s: %v", bin, dir, err)
		return rep
	}
	if res.ExitCode == 0 {
		return rep
	}
	for _, line := range strings.Split(strings.TrimSpace(string(res.Stdout)), "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		rep.Add(findings.Finding{Rule: bin + ":fmt", Severity: findings.Error, Source: bin, Unit: dir,
			File: relFile(dir, line), Message: "file is not canonically formatted", Fix: bin + " fmt " + dir})
	}
	if len(rep.Findings) == 0 {
		rep.Add(findings.Finding{Rule: bin + ":fmt", Severity: findings.Error, Source: bin, Unit: dir,
			Message: firstLine(res.Stderr, "formatting check failed"), Fix: bin + " fmt " + dir})
	}
	return rep
}

type tfValidate struct {
	Valid       bool `json:"valid"`
	Diagnostics []struct {
		Severity string `json:"severity"`
		Summary  string `json:"summary"`
		Detail   string `json:"detail"`
		Range    *struct {
			Filename string `json:"filename"`
			Start    struct {
				Line int `json:"line"`
			} `json:"start"`
		} `json:"range"`
	} `json:"diagnostics"`
}

func validate(ctx context.Context, x engine.ToolExec, bin, root, dir string) findings.Report {
	var rep findings.Report
	d := abs(root, dir)
	initRes, err := x.Run(ctx, d, bin, "init", "-backend=false", "-lockfile=readonly", "-input=false", "-no-color")
	if err != nil {
		rep.Note("%s init in %s: %v", bin, dir, err)
		return rep
	}
	if initRes.ExitCode != 0 {
		msg := firstLine(initRes.Stderr, "init failed")
		if strings.Contains(strings.ToLower(string(initRes.Stderr)), "lock file") {
			rep.Note("%s validate skipped in %s: dependency lock file missing or out of date (run '%s init' once and commit .terraform.lock.hcl)", bin, dir, bin)
			return rep
		}
		rep.Add(findings.Finding{Rule: bin + ":init", Severity: findings.Error, Source: bin, Unit: dir, Message: msg})
		return rep
	}
	res, err := x.Run(ctx, d, bin, "validate", "-json", "-no-color")
	if err != nil {
		rep.Note("%s validate in %s: %v", bin, dir, err)
		return rep
	}
	var v tfValidate
	if err := json.Unmarshal(res.Stdout, &v); err != nil {
		rep.Note("%s validate in %s: unreadable output", bin, dir)
		return rep
	}
	for _, dg := range v.Diagnostics {
		f := findings.Finding{Rule: bin + ":validate", Source: bin, Unit: dir, Message: strings.TrimSpace(dg.Summary + ": " + dg.Detail)}
		if dg.Severity == "error" {
			f.Severity = findings.Error
		} else {
			f.Severity = findings.Warning
		}
		if dg.Range != nil {
			f.File, f.Line = relFile(dir, dg.Range.Filename), dg.Range.Start.Line
		}
		rep.Add(f)
	}
	return rep
}

type tflintOut struct {
	Issues []struct {
		Rule struct {
			Name     string `json:"name"`
			Severity string `json:"severity"`
			Link     string `json:"link"`
		} `json:"rule"`
		Message string `json:"message"`
		Range   struct {
			Filename string `json:"filename"`
			Start    struct {
				Line int `json:"line"`
			} `json:"start"`
		} `json:"range"`
	} `json:"issues"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func tflint(ctx context.Context, x engine.ToolExec, root, dir string) findings.Report {
	var rep findings.Report
	res, err := x.Run(ctx, abs(root, dir), "tflint", "--format=json", "--no-color")
	if err != nil {
		rep.Note("tflint in %s: %v", dir, err)
		return rep
	}
	var out tflintOut
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		if res.ExitCode != 0 {
			rep.Note("tflint in %s failed: %s", dir, firstLine(res.Stderr, "unreadable output"))
		}
		return rep
	}
	for _, is := range out.Issues {
		sev := findings.Warning
		switch strings.ToLower(is.Rule.Severity) {
		case "error":
			sev = findings.Error
		case "notice", "info":
			sev = findings.Info
		}
		rep.Add(findings.Finding{Rule: "tflint:" + is.Rule.Name, Severity: sev, Source: "tflint", Unit: dir,
			File: relFile(dir, is.Range.Filename), Line: is.Range.Start.Line, Message: is.Message, Fix: is.Rule.Link})
	}
	for _, e := range out.Errors {
		rep.Note("tflint in %s: %s", dir, e.Message)
	}
	return rep
}

var reSemver = regexp.MustCompile(`v?(\d+)\.(\d+)\.(\d+)`)

// terragruntNewCLI reports whether terragrunt >= 0.73 (the `hcl format/validate`
// CLI). Unknown versions default to the new CLI.
func terragruntNewCLI(ctx context.Context, x engine.ToolExec, root string) bool {
	res, err := x.Run(ctx, root, "terragrunt", "--version")
	if err != nil {
		return true
	}
	m := reSemver.FindStringSubmatch(string(res.Stdout) + string(res.Stderr))
	if m == nil {
		return true
	}
	var maj, min int
	fmt.Sscanf(m[1]+" "+m[2], "%d %d", &maj, &min)
	return maj > 0 || min >= 73
}

func terragruntCheck(ctx context.Context, x engine.ToolExec, root string, u repograph.Unit, newCLI bool) findings.Report {
	var rep findings.Report
	d := abs(root, u.Dir)
	fmtArgs := []string{"hclfmt", "--terragrunt-check"}
	valArgs := []string{"hclvalidate"}
	if newCLI {
		fmtArgs = []string{"hcl", "format", "--check"}
		valArgs = []string{"hcl", "validate"}
	}
	if res, err := x.Run(ctx, d, "terragrunt", fmtArgs...); err != nil {
		rep.Note("terragrunt format check in %s: %v", u.Dir, err)
	} else if res.ExitCode != 0 {
		rep.Add(findings.Finding{Rule: "terragrunt:hclfmt", Severity: findings.Error, Source: "terragrunt", Unit: u.Dir,
			File: u.TG.File, Message: firstLine(res.Stderr, "terragrunt.hcl is not formatted"), Fix: "terragrunt hcl format (or hclfmt) in " + u.Dir})
	}
	if res, err := x.Run(ctx, d, "terragrunt", valArgs...); err != nil {
		rep.Note("terragrunt validate in %s: %v", u.Dir, err)
	} else if res.ExitCode != 0 {
		rep.Add(findings.Finding{Rule: "terragrunt:hclvalidate", Severity: findings.Error, Source: "terragrunt", Unit: u.Dir,
			File: u.TG.File, Message: firstLine(res.Stderr, "terragrunt HCL is invalid")})
	}
	return rep
}

type checkovResult struct {
	Results struct {
		FailedChecks []struct {
			CheckID   string `json:"check_id"`
			CheckName string `json:"check_name"`
			FilePath  string `json:"file_path"`
			LineRange []int  `json:"file_line_range"`
			Severity  string `json:"severity"`
			Guideline string `json:"guideline"`
		} `json:"failed_checks"`
	} `json:"results"`
}

func checkov(ctx context.Context, x engine.ToolExec, root, dir string) findings.Report {
	var rep findings.Report
	res, err := x.Run(ctx, abs(root, dir), "checkov", "-d", ".", "-o", "json", "--quiet", "--compact", "--framework", "terraform", "--skip-download")
	if err != nil {
		rep.Note("checkov in %s: %v", dir, err)
		return rep
	}
	var many []checkovResult
	if err := json.Unmarshal(res.Stdout, &many); err != nil {
		var one checkovResult
		if err := json.Unmarshal(res.Stdout, &one); err != nil {
			if len(strings.TrimSpace(string(res.Stdout))) > 0 {
				rep.Note("checkov in %s: unreadable output", dir)
			}
			return rep
		}
		many = []checkovResult{one}
	}
	for _, r := range many {
		for _, c := range r.Results.FailedChecks {
			line := 0
			if len(c.LineRange) > 0 {
				line = c.LineRange[0]
			}
			rep.Add(findings.Finding{Rule: "checkov:" + c.CheckID, Severity: scannerSeverity(c.Severity), Source: "checkov", Unit: dir,
				File: relFile(dir, c.FilePath), Line: line, Message: c.CheckName, Fix: c.Guideline})
		}
	}
	return rep
}

type trivyOut struct {
	Results []struct {
		Target            string `json:"Target"`
		Misconfigurations []struct {
			ID            string `json:"ID"`
			Title         string `json:"Title"`
			Severity      string `json:"Severity"`
			Resolution    string `json:"Resolution"`
			CauseMetadata struct {
				StartLine int `json:"StartLine"`
			} `json:"CauseMetadata"`
		} `json:"Misconfigurations"`
	} `json:"Results"`
}

func trivy(ctx context.Context, x engine.ToolExec, root, dir string) findings.Report {
	var rep findings.Report
	res, err := x.Run(ctx, abs(root, dir), "trivy", "config", "--format", "json", "--quiet", "--skip-check-update", ".")
	if err != nil {
		rep.Note("trivy in %s: %v", dir, err)
		return rep
	}
	var out trivyOut
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		rep.Note("trivy in %s: unreadable output", dir)
		return rep
	}
	for _, r := range out.Results {
		for _, m := range r.Misconfigurations {
			rep.Add(findings.Finding{Rule: "trivy:" + m.ID, Severity: scannerSeverity(m.Severity), Source: "trivy", Unit: dir,
				File: relFile(dir, r.Target), Line: m.CauseMetadata.StartLine, Message: m.Title, Fix: m.Resolution})
		}
	}
	return rep
}

func scannerSeverity(s string) findings.Severity {
	switch strings.ToUpper(s) {
	case "CRITICAL", "HIGH":
		return findings.Error
	case "LOW", "INFO":
		return findings.Info
	default:
		return findings.Warning
	}
}

func firstLine(b []byte, fallback string) string {
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return fallback
}
