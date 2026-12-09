// Package lint checks that Terraform/Terragrunt units and modules are written
// to a consistent, reviewable, drift-friendly standard.
//
// Built-in rules run over the parsed repository graph (internal/repograph):
// they are pure, offline, and cost zero tokens. External linters (tflint,
// terraform fmt/validate, terragrunt hclfmt, checkov, trivy) run through the
// engine's allowlisted read-only tool runner when installed; see external.go.
package lint

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"driftguard/internal/findings"
	"driftguard/internal/repograph"
)

// Rule describes a built-in rule.
type Rule struct {
	ID       string
	Severity findings.Severity
	Title    string
}

// Rules is the built-in rule catalog (stable IDs; severity is the default and
// can be overridden in config).
var Rules = []Rule{
	{"DG001", findings.Warning, "required_version is not pinned"},
	{"DG002", findings.Warning, "provider version is not pinned in required_providers"},
	{"DG003", findings.Error, "remote module source is not pinned to a version or ref"},
	{"DG004", findings.Warning, "variable has no type"},
	{"DG005", findings.Info, "variable has no description"},
	{"DG006", findings.Error, "secret-looking variable/output is not marked sensitive"},
	{"DG007", findings.Warning, "provider block inside a reusable module"},
	{"DG008", findings.Warning, "deployable unit uses local state"},
	{"DG009", findings.Warning, "lifecycle.ignore_changes = all hides drift"},
	{"DG010", findings.Info, "terragrunt dependency has no mock_outputs (plan fails before the dependency is applied)"},
	{"DG011", findings.Info, "output has no description"},
	{"DG012", findings.Warning, "unit has no terraform/terragrunt files that could be parsed"},
}

var ruleByID = func() map[string]Rule {
	m := map[string]Rule{}
	for _, r := range Rules {
		m[r.ID] = r
	}
	return m
}()

// Options tunes the built-in rules.
type Options struct {
	Disabled map[string]bool              // rule ID -> off
	Severity map[string]findings.Severity // rule ID -> override
}

var reSecretName = regexp.MustCompile(`(?i)(password|passwd|secret|token|api_?key|private_?key|access_?key|client_?secret|credential)`)

// Check runs every built-in rule over the selected units (and the local
// modules they use).
func Check(g *repograph.Graph, units []repograph.Unit, opt Options) findings.Report {
	c := checker{opt: opt}
	modules := map[string]bool{}
	for _, u := range units {
		c.unit(g, u)
		if u.ModuleDir != "" {
			modules[u.ModuleDir] = true
		}
		if u.Config != nil {
			collectModules(g, u.Config, modules)
		}
	}
	dirs := make([]string, 0, len(modules))
	for d := range modules {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		if cfg := g.Modules[d]; cfg != nil {
			c.config(cfg, d, true)
		}
	}
	c.rep.Sort()
	return c.rep
}

func collectModules(g *repograph.Graph, cfg *repograph.Config, out map[string]bool) {
	for _, m := range cfg.Modules {
		if m.LocalDir != "" && !out[m.LocalDir] {
			out[m.LocalDir] = true
			if child := g.Modules[m.LocalDir]; child != nil {
				collectModules(g, child, out)
			}
		}
	}
}

type checker struct {
	opt Options
	rep findings.Report
}

func (c *checker) emit(id, unit string, loc repograph.Loc, msg, fix string) {
	if c.opt.Disabled[id] {
		return
	}
	sev := ruleByID[id].Severity
	if s, ok := c.opt.Severity[id]; ok {
		sev = s
	}
	c.rep.Add(findings.Finding{
		Rule: id, Severity: sev, Message: msg, Fix: fix,
		File: loc.File, Line: loc.Line, Unit: unit, Source: "driftguard",
	})
}

func (c *checker) unit(g *repograph.Graph, u repograph.Unit) {
	if u.Config == nil && u.TG == nil {
		c.emit("DG012", u.Dir, repograph.Loc{File: u.Dir}, "no parseable configuration in "+u.Dir, "fix the parse errors reported by 'driftguard init' (see notes)")
		return
	}
	if u.Config != nil {
		c.config(u.Config, u.Dir, false)
		if u.TG == nil && (u.Backend == "" || u.Backend == "local") {
			loc := firstFile(u.Config)
			c.emit("DG008", u.Dir, loc, "unit "+u.Dir+" has no remote backend (state is local)",
				`add a remote backend (e.g. terraform { backend "s3" {} }) so state is shared, locked and readable by drift checks`)
		}
	}
	if u.TG != nil {
		tg := u.TG
		if tg.Source != "" && !isLocal(tg.Source) && !pinned(tg.Source, "") {
			c.emit("DG003", u.Dir, repograph.Loc{File: tg.File, Line: 1},
				fmt.Sprintf("terraform.source %q is not pinned", tg.Source),
				"pin a tag or commit, e.g. ?ref=v1.2.3")
		}
		names := make([]string, 0, len(tg.MockOutputs))
		for n := range tg.MockOutputs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if !tg.MockOutputs[n] {
				c.emit("DG010", u.Dir, repograph.Loc{File: tg.File, Line: 1},
					fmt.Sprintf("dependency %q has no mock_outputs", n),
					`add mock_outputs (and mock_outputs_allowed_terraform_commands = ["validate", "plan"]) so plan works before the dependency exists`)
			}
		}
	}
}

func (c *checker) config(cfg *repograph.Config, owner string, isModule bool) {
	loc := firstFile(cfg)
	if !isModule && cfg.RequiredVersion == "" {
		c.emit("DG001", owner, loc, "no terraform.required_version constraint", `add terraform { required_version = ">= 1.6, < 2.0" }`)
	}
	names := make([]string, 0, len(cfg.Providers))
	for n := range cfg.Providers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if cfg.Providers[n] == "" {
			c.emit("DG002", owner, loc, fmt.Sprintf("provider %q has no version constraint", n), fmt.Sprintf(`set version = "~> X.Y" for %q in required_providers`, n))
		}
	}
	if len(cfg.Resources) > 0 && len(cfg.Providers) == 0 && !isModule {
		c.emit("DG002", owner, loc, "no required_providers block", "declare every provider with source and version in terraform { required_providers { ... } }")
	}
	if isModule {
		for _, p := range cfg.ProviderBlocks {
			c.emit("DG007", owner, loc, fmt.Sprintf("module %s configures provider %q", cfg.Dir, p),
				"remove provider blocks from reusable modules; pass providers from the caller (providers = { ... })")
		}
	}
	for _, m := range cfg.Modules {
		if m.LocalDir == "" && !pinned(m.Source, m.Version) {
			c.emit("DG003", owner, m.Loc, fmt.Sprintf("module %q source %q is not pinned", m.Name, m.Source),
				"set version = \"~> X.Y\" (registry) or ?ref=vX.Y.Z (git)")
		}
	}
	for _, v := range cfg.Variables {
		if v.Type == "" {
			c.emit("DG004", owner, v.Loc, fmt.Sprintf("variable %q has no type", v.Name), "add type = string (or the precise type)")
		}
		if v.Description == "" {
			c.emit("DG005", owner, v.Loc, fmt.Sprintf("variable %q has no description", v.Name), "add a one-line description")
		}
		if reSecretName.MatchString(v.Name) && !v.Sensitive {
			c.emit("DG006", owner, v.Loc, fmt.Sprintf("variable %q looks secret but is not sensitive", v.Name), "add sensitive = true")
		}
	}
	for _, o := range cfg.Outputs {
		if o.Description == "" {
			c.emit("DG011", owner, o.Loc, fmt.Sprintf("output %q has no description", o.Name), "add a one-line description")
		}
		if reSecretName.MatchString(o.Name) && !o.Sensitive {
			c.emit("DG006", owner, o.Loc, fmt.Sprintf("output %q looks secret but is not sensitive", o.Name), "add sensitive = true")
		}
	}
	for _, addr := range cfg.IgnoreAll {
		r := findResource(cfg, addr)
		c.emit("DG009", owner, r, fmt.Sprintf("%s ignores all changes; drift on it is invisible", addr),
			"list only the specific attributes managed outside Terraform in ignore_changes")
	}
}

func findResource(cfg *repograph.Config, addr string) repograph.Loc {
	for _, r := range cfg.Resources {
		if r.Type+"."+r.Name == addr {
			return r.Loc
		}
	}
	return firstFile(cfg)
}

func firstFile(cfg *repograph.Config) repograph.Loc {
	if len(cfg.Files) > 0 {
		return repograph.Loc{File: cfg.Files[0], Line: 1}
	}
	return repograph.Loc{File: cfg.Dir}
}

func isLocal(src string) bool { return strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") }

// pinned reports whether a remote module source is pinned: a registry source
// with a version constraint, or a git/http source with ?ref=. Registry
// sources look like ns/name/provider (optionally host/ns/name/provider).
func pinned(src, version string) bool {
	s := strings.TrimPrefix(src, "tfr:///")
	s = strings.TrimPrefix(s, "tfr://")
	if strings.Contains(s, "?ref=") || strings.Contains(s, "&ref=") {
		return true
	}
	if isGitOrURL(s) {
		if u, err := url.Parse(strings.TrimPrefix(s, "git::")); err == nil && u.Query().Get("ref") != "" {
			return true
		}
		return false
	}
	// Registry module: needs a version constraint.
	return strings.TrimSpace(version) != ""
}

func isGitOrURL(s string) bool {
	return strings.HasPrefix(s, "git::") || strings.HasPrefix(s, "git@") || strings.HasPrefix(s, "github.com/") ||
		strings.HasPrefix(s, "bitbucket.org/") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") ||
		strings.HasPrefix(s, "s3::") || strings.HasPrefix(s, "gcs::")
}

// CheckModule runs the module-level built-in rules on one parsed module.
func CheckModule(cfg *repograph.Config, dir string) findings.Report {
	c := checker{}
	c.config(cfg, dir, true)
	c.rep.Sort()
	return c.rep
}
