// Package repograph builds the persistent repository context graph that
// `driftguard init` saves to .driftguard/graph.json.
//
// The graph is a parsed (hcl/v2, not regex) model of a Terraform/OpenTofu/
// Terragrunt repository: environments, units (components), local and remote
// modules, variables, outputs, resources, tfvars, Terragrunt inputs/includes/
// dependencies, and, for every resource attribute, how its value is written in
// source. On top of that it answers provenance questions ("where is
// aws_instance.web.instance_type really defined, and who else uses it?"),
// which is what lets drift be codified at the right place instead of only in
// literal resource attributes.
//
// It is built from the filesystem only: no IaC binary, cloud, or network is
// ever touched. The JSON is deliberately compact because it is also the source
// of the token-budgeted context packs sent to an LLM.
package repograph

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"driftguard/internal/inventory"
)

// SchemaVersion of graph.json. Load rejects newer versions.
const SchemaVersion = 1

// Loc is a source position, relative to the repository root.
type Loc struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

// Ref records how a value is written in source: a literal, a reference
// (var.x / local.y / module.z / data.a.b / each / count / dependency.d), or an
// expression. Literal values are kept as their source text.
type Ref struct {
	Prov string `json:"prov"`          // literal | reference | expression
	Ref  string `json:"ref,omitempty"` // referenced name for references
	Text string `json:"text,omitempty"`
	Loc
}

// Variable is an input variable declaration.
type Variable struct {
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
	Sensitive   bool   `json:"sensitive,omitempty"`
	Default     *Ref   `json:"default,omitempty"`
	Loc
}

// Output is an output declaration.
type Output struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Sensitive   bool   `json:"sensitive,omitempty"`
	Loc
}

// Resource is a managed resource block.
type Resource struct {
	Type    string         `json:"type"`
	Name    string         `json:"name"`
	Indexed bool           `json:"indexed,omitempty"` // count / for_each
	Attrs   map[string]Ref `json:"attrs,omitempty"`   // top-level attributes only
	Loc
}

// ModuleCall is a `module "x" {}` block.
type ModuleCall struct {
	Name     string         `json:"name"`
	Source   string         `json:"source"`
	Version  string         `json:"version,omitempty"`
	LocalDir string         `json:"local_dir,omitempty"` // root-relative dir for local sources; "" if remote
	Indexed  bool           `json:"indexed,omitempty"`
	Args     map[string]Ref `json:"args,omitempty"`
	Loc
}

// Config is one parsed Terraform module directory (a root or a child module).
type Config struct {
	Dir             string            `json:"dir"`
	Files           []string          `json:"files,omitempty"`
	RequiredVersion string            `json:"required_version,omitempty"`
	Providers       map[string]string `json:"providers,omitempty"` // required_providers name -> version constraint ("" = unpinned)
	ProviderBlocks  []string          `json:"provider_blocks,omitempty"`
	Backend         string            `json:"backend,omitempty"`
	Variables       []Variable        `json:"variables,omitempty"`
	Outputs         []Output          `json:"outputs,omitempty"`
	Locals          map[string]Ref    `json:"locals,omitempty"`
	Resources       []Resource        `json:"resources,omitempty"`
	Modules         []ModuleCall      `json:"modules,omitempty"`
	IgnoreAll       []string          `json:"ignore_changes_all,omitempty"` // resources with lifecycle.ignore_changes = all
}

// VarFile is a tfvars file and its top-level assignments.
type VarFile struct {
	File   string         `json:"file"`
	Auto   bool           `json:"auto,omitempty"`   // terraform.tfvars / *.auto.tfvars (loaded implicitly)
	Loaded bool           `json:"loaded,omitempty"` // actually applied: auto, or listed as a -var-file for the unit
	Values map[string]Ref `json:"values,omitempty"`
}

// Terragrunt is the parsed content of a unit's terragrunt.hcl.
type Terragrunt struct {
	File         string          `json:"file"`
	Source       string          `json:"source,omitempty"`
	Includes     []string        `json:"includes,omitempty"` // raw include path expressions
	Dependencies []string        `json:"dependencies,omitempty"`
	MockOutputs  map[string]bool `json:"mock_outputs,omitempty"` // dependency name -> has mock_outputs
	Inputs       map[string]Ref  `json:"inputs,omitempty"`
	Locals       map[string]Ref  `json:"locals,omitempty"`
	RemoteState  bool            `json:"remote_state,omitempty"`
}

// Unit is a deployable root (Terraform root module or Terragrunt unit).
type Unit struct {
	Dir       string      `json:"dir"`
	Env       string      `json:"env,omitempty"`
	Region    string      `json:"region,omitempty"`
	Component string      `json:"component"`
	Backend   string      `json:"backend,omitempty"`
	DependsOn []string    `json:"depends_on,omitempty"`
	Config    *Config     `json:"config,omitempty"` // the unit's own .tf files, if any
	TG        *Terragrunt `json:"terragrunt,omitempty"`
	ModuleDir string      `json:"module_dir,omitempty"` // Terragrunt: root-relative dir of a LOCAL terraform.source
	VarFiles  []VarFile   `json:"var_files,omitempty"`
}

// Graph is the persisted repository context.
type Graph struct {
	Version int                `json:"version"`
	Tool    string             `json:"tool"`
	Envs    []string           `json:"envs,omitempty"`
	Units   []Unit             `json:"units"`
	Modules map[string]*Config `json:"modules,omitempty"` // local module dir -> parsed config
	Hashes  map[string]string  `json:"hashes"`            // every parsed file -> content hash (staleness)
	Notes   []string           `json:"notes,omitempty"`
}

// Path returns the graph location for a project dir.
func Path(dir string) string { return filepath.Join(dir, ".driftguard", "graph.json") }

// Build parses every unit in inv (and every local module they reach) under
// root into a Graph. Parse problems become Notes; a broken file never aborts
// the whole graph.
func Build(root string, inv inventory.Inventory) (*Graph, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	b := &builder{
		root: root,
		g: &Graph{
			Version: SchemaVersion,
			Tool:    inv.Tool,
			Envs:    inv.Envs(),
			Modules: map[string]*Config{},
			Hashes:  map[string]string{},
			Notes:   append([]string(nil), inv.Notes...),
		},
		seen: map[string]bool{},
	}
	for _, iu := range inv.OrderedUnits() {
		b.g.Units = append(b.g.Units, b.unit(iu))
	}
	if len(b.g.Modules) == 0 {
		b.g.Modules = nil
	}
	sort.Strings(b.g.Notes)
	return b.g, nil
}

// Save writes the graph as compact-but-readable JSON (0644, no secrets: values
// are source text the repo already contains).
func Save(path string, g *Graph) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(g, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// Load reads a graph and checks its schema version.
func Load(path string) (*Graph, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var g Graph
	if err := json.Unmarshal(data, &g); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if g.Version > SchemaVersion {
		return nil, fmt.Errorf("graph %s has schema version %d, this driftguard supports up to %d; upgrade or re-run 'driftguard init'", path, g.Version, SchemaVersion)
	}
	return &g, nil
}

// ErrNoGraph is returned by Require when init has not been run.
var ErrNoGraph = fmt.Errorf("no repository graph found: run 'driftguard init' first")

// Require loads the graph for a project dir, failing with an actionable error
// when it is missing. Commands that depend on repo context (drift, ci,
// generate, review) call this.
func Require(dir string) (*Graph, error) {
	g, err := Load(Path(dir))
	if os.IsNotExist(err) {
		return nil, ErrNoGraph
	}
	return g, err
}

// Stale reports files that changed or disappeared since the graph was built,
// plus new IaC files in known unit/module dirs. An empty result means the
// graph is current.
func (g *Graph) Stale(root string) []string {
	var out []string
	for rel, h := range g.Hashes {
		cur, err := hashFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			out = append(out, rel+" (removed)")
		} else if cur != h {
			out = append(out, rel+" (changed)")
		}
	}
	dirs := map[string]bool{}
	for _, u := range g.Units {
		dirs[u.Dir] = true
	}
	for d := range g.Modules {
		dirs[d] = true
	}
	for d := range dirs {
		entries, _ := os.ReadDir(filepath.Join(root, filepath.FromSlash(d)))
		for _, e := range entries {
			if e.IsDir() || !isIaCFile(e.Name()) {
				continue
			}
			rel := joinRel(d, e.Name())
			if _, ok := g.Hashes[rel]; !ok {
				out = append(out, rel+" (new)")
			}
		}
	}
	sort.Strings(out)
	return out
}

// Unit returns the unit with the given dir.
func (g *Graph) Unit(dir string) (*Unit, bool) {
	for i := range g.Units {
		if g.Units[i].Dir == dir {
			return &g.Units[i], true
		}
	}
	return nil, false
}

func isIaCFile(name string) bool {
	return strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tofu") ||
		strings.HasSuffix(name, ".tfvars") || name == "terragrunt.hcl"
}

func hashFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8]), nil
}

func joinRel(dir, name string) string {
	if dir == "." || dir == "" {
		return name
	}
	return dir + "/" + name
}

// ParseModule parses one module directory on its own (e.g. a freshly
// generated module that nothing calls yet) so it can be linted.
func ParseModule(root, dir string) (*Config, []string) {
	root, _ = filepath.Abs(root)
	b := &builder{root: root, g: &Graph{Modules: map[string]*Config{}, Hashes: map[string]string{}}, seen: map[string]bool{}}
	cfg := b.config(filepath.Join(root, filepath.FromSlash(dir)))
	return cfg, b.g.Notes
}

// Affected returns the units impacted by a set of changed repo-relative files:
// a unit is affected when one of its own files changed, when a local module it
// uses (transitively) changed, or — for Terragrunt — when a shared config
// outside any unit changed (e.g. root.hcl, _envcommon). Units that depend on
// an affected unit are included too. Order follows the graph (dependencies
// first).
func (g *Graph) Affected(changed []string) []Unit {
	if len(changed) == 0 {
		return nil
	}
	under := func(f, dir string) bool { return dir == "." || f == dir || strings.HasPrefix(f, dir+"/") }
	modChanged := map[string]bool{}
	sharedTG := false
	for _, f := range changed {
		owned := false
		for d := range g.Modules {
			if under(f, d) {
				modChanged[d] = true
				owned = true
			}
		}
		for _, u := range g.Units {
			if u.Dir != "." && under(f, u.Dir) {
				owned = true
			}
		}
		if !owned && strings.HasSuffix(f, ".hcl") {
			sharedTG = true
		}
	}
	// A module is changed if any module it calls changed (fixpoint).
	for changedAny := true; changedAny; {
		changedAny = false
		for d, c := range g.Modules {
			if modChanged[d] || c == nil {
				continue
			}
			for _, m := range c.Modules {
				if modChanged[m.LocalDir] {
					modChanged[d], changedAny = true, true
				}
			}
		}
	}
	hit := map[string]bool{}
	for _, u := range g.Units {
		for _, f := range changed {
			if under(f, u.Dir) && !(u.Dir == "." && len(g.Units) > 1) {
				hit[u.Dir] = true
			}
		}
		if u.ModuleDir != "" && modChanged[u.ModuleDir] {
			hit[u.Dir] = true
		}
		if u.Config != nil {
			for _, m := range u.Config.Modules {
				if modChanged[m.LocalDir] {
					hit[u.Dir] = true
				}
			}
		}
		if sharedTG && u.TG != nil {
			hit[u.Dir] = true
		}
	}
	// Downstream dependents.
	for grew := true; grew; {
		grew = false
		for _, u := range g.Units {
			if hit[u.Dir] {
				continue
			}
			for _, d := range u.DependsOn {
				if hit[d] {
					hit[u.Dir], grew = true, true
				}
			}
		}
	}
	var out []Unit
	for _, u := range g.Units {
		if hit[u.Dir] {
			out = append(out, u)
		}
	}
	return out
}
