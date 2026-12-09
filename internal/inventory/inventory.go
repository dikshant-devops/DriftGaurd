// Package inventory builds and persists a structured map of an IaC repository:
// its units, their state backends, and (for Terragrunt) dependency edges.
//
// The inventory is produced from filesystem inspection only. It is both the
// starting point for drift detection and the structured context handed to the
// advisory LLM so it "understands the repo" without us shelling out to any
// cloud. Deeper resolution (exact Terragrunt DAG via `terragrunt dag graph`)
// is layered on later by the engine; this package never executes external
// tools.
package inventory

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"driftguard/internal/detect"
)

// SchemaVersion is the current on-disk inventory schema version. Build stamps
// it and Load checks it, so a future breaking change to the format is detected
// and reported rather than silently mis-parsed. A version of 0 (a pre-versioning
// inventory with no "version" field) is accepted for backward compatibility.
const SchemaVersion = 1

// Unit is a deployable Terraform root or Terragrunt unit.
type Unit struct {
	Dir           string   `json:"dir"`                      // relative to Root
	Env           string   `json:"env,omitempty"`            // environment (path layout or env.hcl), "" if none
	Region        string   `json:"region,omitempty"`         // cloud region segment, if the layout has one
	Component     string   `json:"component,omitempty"`      // unit path below env/region (e.g. network/vpc)
	Backend       string   `json:"backend,omitempty"`        // s3|gcs|azurerm|local|remote|cloud|""
	Source        string   `json:"source,omitempty"`         // terragrunt terraform.source, if any
	DependsOn     []string `json:"depends_on,omitempty"`     // relative unit dirs (terragrunt)
	VarFiles      []string `json:"var_files,omitempty"`      // extra -var-file paths (not auto-loaded by the tool)
	BackendConfig []string `json:"backend_config,omitempty"` // -backend-config file(s) or key=value(s)
}

// Inventory is the persisted repository map.
type Inventory struct {
	Version      int               `json:"version"`
	Tool         string            `json:"tool"`
	Root         string            `json:"root"`
	Units        []Unit            `json:"units"`
	Notes        []string          `json:"notes,omitempty"`
	ToolVersions map[string]string `json:"tool_versions,omitempty"`
}

var (
	reBackendBlock = regexp.MustCompile(`backend\s+"([a-z0-9]+)"`)      // terraform { backend "s3" {} }
	reRemoteState  = regexp.MustCompile(`backend\s*=\s*"([a-z0-9]+)"`)  // remote_state { backend = "s3" }
	reCloudBlock   = regexp.MustCompile(`(?m)^\s*cloud\s*\{`)           // terraform { cloud {} } (TFC/HCP)
	reTGSource     = regexp.MustCompile(`source\s*=\s*"([^"]+)"`)       // terraform { source = "..." }
	reDepConfig    = regexp.MustCompile(`config_path\s*=\s*"([^"]+)"`)  // dependency { config_path = "..." }
	reDepsPaths    = regexp.MustCompile(`(?s)dependencies\s*\{[^}]*\}`) // dependencies { paths = [...] }
	rePathItem     = regexp.MustCompile(`"([^"]+)"`)
)

// Build converts a detect.Result into an Inventory by scanning each unit's
// files for backend, source, and dependency information.
func Build(root string, res detect.Result) Inventory {
	inv := Inventory{
		Version: SchemaVersion,
		Tool:    string(res.Tool),
		Root:    root,
		Notes:   res.Notes,
	}
	for _, rel := range res.Units {
		u := Unit{Dir: rel}
		dir := filepath.Join(root, filepath.FromSlash(rel))
		pl := detect.ClassifyUnitPath(rel, detect.EnvOverride(root, dir))
		u.Env, u.Region, u.Component = pl.Env, pl.Region, pl.Component
		scanUnit(root, dir, &u, res.Tool)
		inv.Units = append(inv.Units, u)
	}
	sort.Slice(inv.Units, func(i, j int) bool { return inv.Units[i].Dir < inv.Units[j].Dir })
	return inv
}

func scanUnit(root, dir string, u *Unit, tool detect.Tool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		isTF := strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tofu")
		isTG := name == "terragrunt.hcl"
		if !isTF && !isTG {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		body := string(data)

		if u.Backend == "" {
			if m := reBackendBlock.FindStringSubmatch(body); m != nil {
				u.Backend = m[1]
			} else if m := reRemoteState.FindStringSubmatch(body); m != nil {
				u.Backend = m[1]
			} else if isTF && reCloudBlock.MatchString(body) {
				u.Backend = "cloud" // Terraform Cloud / HCP (cloud {} block)
			}
		}
		if isTG {
			if m := reTGSource.FindStringSubmatch(body); m != nil {
				u.Source = m[1]
			}
			u.DependsOn = append(u.DependsOn, terragruntDeps(root, dir, body)...)
		}
	}
	u.DependsOn = dedupSorted(u.DependsOn)
	if u.Backend == "" && (tool == detect.Terraform || tool == detect.OpenTofu) {
		u.Backend = "local"
	}
}

// terragruntDeps extracts dependency config_paths and dependencies{ paths }
// and returns them relative to root.
func terragruntDeps(root, dir, body string) []string {
	var raw []string
	for _, m := range reDepConfig.FindAllStringSubmatch(body, -1) {
		raw = append(raw, m[1])
	}
	if blk := reDepsPaths.FindString(body); blk != "" {
		for _, m := range rePathItem.FindAllStringSubmatch(blk, -1) {
			raw = append(raw, m[1])
		}
	}
	var out []string
	for _, r := range raw {
		abs := filepath.Clean(filepath.Join(dir, filepath.FromSlash(r)))
		if rel, err := filepath.Rel(root, abs); err == nil {
			out = append(out, filepath.ToSlash(rel))
		}
	}
	return out
}

func dedupSorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// OrderedUnits returns the units in dependency order: a unit's dependencies
// (from DependsOn) come before it. This matters for Terragrunt, where a unit's
// plan may consume another unit's outputs. Ordering is a stable topological
// sort (Kahn's algorithm) with lexicographic tie-breaking; unknown dependency
// paths are ignored, and any dependency cycle degrades gracefully by appending
// the remaining units in sorted order rather than panicking.
func (inv Inventory) OrderedUnits() []Unit {
	byDir := make(map[string]Unit, len(inv.Units))
	for _, u := range inv.Units {
		byDir[u.Dir] = u
	}

	// indegree counts only dependencies that are actual units in this inventory.
	indeg := make(map[string]int, len(inv.Units))
	dependents := make(map[string][]string, len(inv.Units)) // dep -> units that depend on it
	for _, u := range inv.Units {
		for _, dep := range u.DependsOn {
			if _, ok := byDir[dep]; !ok {
				continue // external/unknown dependency: not an ordering constraint
			}
			indeg[u.Dir]++
			dependents[dep] = append(dependents[dep], u.Dir)
		}
	}

	// Seed the ready set with zero-indegree units in sorted order.
	var ready []string
	for _, u := range inv.Units {
		if indeg[u.Dir] == 0 {
			ready = append(ready, u.Dir)
		}
	}
	sort.Strings(ready)

	var order []Unit
	placed := make(map[string]bool, len(inv.Units))
	for len(ready) > 0 {
		d := ready[0]
		ready = ready[1:]
		if placed[d] {
			continue
		}
		placed[d] = true
		order = append(order, byDir[d])

		var newlyReady []string
		for _, dep := range dependents[d] {
			indeg[dep]--
			if indeg[dep] == 0 {
				newlyReady = append(newlyReady, dep)
			}
		}
		if len(newlyReady) > 0 {
			ready = append(ready, newlyReady...)
			sort.Strings(ready)
		}
	}

	// Any units left unplaced are part of a cycle; append them deterministically
	// so we never drop a unit or loop forever.
	if len(order) < len(inv.Units) {
		var leftover []Unit
		for _, u := range inv.Units {
			if !placed[u.Dir] {
				leftover = append(leftover, u)
			}
		}
		sort.Slice(leftover, func(i, j int) bool { return leftover[i].Dir < leftover[j].Dir })
		order = append(order, leftover...)
	}
	return order
}

// Save writes the inventory as pretty JSON (0644 — it contains no secrets).
func Save(path string, inv Inventory) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// Load reads an inventory from disk.
func Load(path string) (Inventory, error) {
	var inv Inventory
	data, err := os.ReadFile(path)
	if err != nil {
		return inv, err
	}
	if err := json.Unmarshal(data, &inv); err != nil {
		return Inventory{}, err
	}
	if inv.Version > SchemaVersion {
		return Inventory{}, fmt.Errorf(
			"inventory %s has schema version %d, but this driftguard supports up to %d; upgrade driftguard or re-run 'driftguard init'",
			path, inv.Version, SchemaVersion)
	}
	return inv, nil
}

// Path returns the on-disk inventory location for a project dir.
func Path(dir string) string { return filepath.Join(dir, ".driftguard", "inventory.json") }

// Selector picks units by exact dir and/or env and component globs
// (path.Match syntax, e.g. --env prod --component 'network/*'). Empty fields
// match everything.
type Selector struct {
	Unit      string
	Env       string
	Component string
}

// Empty reports whether the selector matches every unit.
func (s Selector) Empty() bool { return s.Unit == "" && s.Env == "" && s.Component == "" }

// Match reports whether u is selected.
func (s Selector) Match(u Unit) bool {
	if s.Unit != "" && u.Dir != s.Unit {
		return false
	}
	if s.Env != "" && !globMatch(s.Env, u.Env) {
		return false
	}
	if s.Component != "" && !globMatch(s.Component, u.Component) && !globMatch(s.Component, u.Dir) {
		return false
	}
	return true
}

func globMatch(pattern, v string) bool {
	if pattern == v {
		return true
	}
	ok, err := path.Match(pattern, v)
	return err == nil && ok
}

// Select returns the selected units in dependency order.
func (inv Inventory) Select(s Selector) []Unit {
	var out []Unit
	for _, u := range inv.OrderedUnits() {
		if s.Match(u) {
			out = append(out, u)
		}
	}
	return out
}

// Envs returns the distinct environments, sorted.
func (inv Inventory) Envs() []string {
	seen := map[string]bool{}
	var out []string
	for _, u := range inv.Units {
		if u.Env != "" && !seen[u.Env] {
			seen[u.Env] = true
			out = append(out, u.Env)
		}
	}
	sort.Strings(out)
	return out
}
