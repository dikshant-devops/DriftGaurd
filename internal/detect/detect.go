// Package detect determines whether a folder holds a Terraform or Terragrunt
// project. It uses filesystem inspection only (no external tools), which keeps
// `driftguard init` fast and side-effect free.
package detect

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Tool identifies the IaC tool in use.
type Tool string

const (
	Terraform      Tool = "terraform"
	OpenTofu       Tool = "opentofu" // .tf files, run via the `tofu` binary
	Terragrunt     Tool = "terragrunt"
	Pulumi         Tool = "pulumi"         // Pulumi.yaml project(s); not HCL
	CloudFormation Tool = "cloudformation" // CFN template(s); drift via the AWS API
	Mixed          Tool = "mixed"          // terragrunt.hcl and .tf coexist in one dir
	Unknown        Tool = "unknown"        // no IaC files found
)

// Result describes what was found under a root directory.
type Result struct {
	Tool  Tool
	Units []string // candidate unit/root directories (relative to root), sorted
	Notes []string // human-readable observations (e.g. mixed-dir warnings)
}

// defaultExclude are directory names never descended into. It is the canonical
// exclude list for the whole project (config.Default reuses it via
// DefaultExcludes) so there is a single source of truth.
var defaultExclude = []string{".git", ".terraform", ".terragrunt-cache", ".driftguard", ".toolchain"}

// DefaultExcludes returns a copy of the canonical directory-exclude list.
func DefaultExcludes() []string {
	return append([]string{}, defaultExclude...)
}

// Detect walks root and classifies the project. exclude adds directory base
// names to skip (in addition to the defaults).
func Detect(root string, exclude []string) (Result, error) {
	skip := map[string]bool{}
	for _, e := range append(append([]string{}, defaultExclude...), exclude...) {
		skip[e] = true
	}

	var (
		tgUnits  = map[string]bool{} // dirs containing terragrunt.hcl (not root.hcl)
		tfDirs   = map[string]bool{} // dirs containing .tf/.tofu files
		puUnits  = map[string]bool{} // dirs containing Pulumi.yaml (project roots)
		cfnDirs  = map[string]bool{} // dirs containing a CloudFormation template
		mixedDir = map[string]bool{}
		sawRoot  bool // saw a root.hcl / root terragrunt config
		sawTofu  bool // saw an OpenTofu-specific .tofu/.tofu.json file
	)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skip[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}

		dir := filepath.Dir(path)
		name := d.Name()
		switch {
		case name == "terragrunt.hcl":
			tgUnits[dir] = true
		case name == "root.hcl":
			sawRoot = true
		case name == "Pulumi.yaml" || name == "Pulumi.yml":
			// A Pulumi project root (not per-stack Pulumi.<stack>.yaml).
			puUnits[dir] = true
		case strings.HasSuffix(name, ".tofu") || strings.HasSuffix(name, ".tofu.json"):
			// OpenTofu-specific override files: a strong signal the repo targets
			// OpenTofu rather than Terraform.
			tfDirs[dir] = true
			sawTofu = true
		case strings.HasSuffix(name, ".tf"):
			tfDirs[dir] = true
		case cfnCandidate(name) && looksLikeCloudFormation(path):
			// A CloudFormation template, identified by peeking at its content so
			// arbitrary .yaml/.json files are not misclassified.
			cfnDirs[dir] = true
		}
		return nil
	})
	if err != nil {
		return Result{}, err
	}

	// A directory with BOTH a terragrunt.hcl and .tf files is "mixed".
	for dir := range tgUnits {
		if tfDirs[dir] {
			mixedDir[dir] = true
		}
	}

	res := Result{}
	switch {
	case len(tgUnits) > 0 || sawRoot:
		res.Tool = Terragrunt
		if len(mixedDir) > 0 {
			res.Tool = Mixed
			res.Notes = append(res.Notes,
				"terragrunt.hcl and .tf files share a directory; treating as Terragrunt but review these paths")
		}
		res.Units = relSorted(root, keys(tgUnits))
	case len(tfDirs) > 0:
		// .tf and .tofu are the same HCL; the tool choice is which binary runs.
		// A .tofu file is an explicit OpenTofu signal; otherwise default to
		// Terraform (overridable via --tool/config).
		res.Tool = Terraform
		if sawTofu {
			res.Tool = OpenTofu
		}
		res.Units = relSorted(root, terraformRoots(tfDirs))
	case len(puUnits) > 0:
		res.Tool = Pulumi
		res.Units = relSorted(root, keys(puUnits))
	case len(cfnDirs) > 0:
		res.Tool = CloudFormation
		res.Units = relSorted(root, keys(cfnDirs))
	default:
		res.Tool = Unknown
	}
	return res, nil
}

// cfnCandidate reports whether a filename could be a CloudFormation template.
func cfnCandidate(name string) bool {
	switch {
	case strings.HasSuffix(name, ".template") ||
		strings.Contains(name, ".template."):
		return true
	case strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".json"):
		// Pulumi.yaml is handled separately and must not be treated as CFN.
		return name != "Pulumi.yaml" && name != "Pulumi.yml"
	default:
		return false
	}
}

// looksLikeCloudFormation peeks at a file's head for the CloudFormation
// signature. It reads at most 8 KiB so detection stays cheap.
func looksLikeCloudFormation(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 8192)
	n, _ := f.Read(buf)
	s := string(buf[:n])
	if strings.Contains(s, "AWSTemplateFormatVersion") {
		return true
	}
	// A Resources block whose entries use "AWS::" types is a strong signal.
	return strings.Contains(s, "Resources") && strings.Contains(s, "AWS::")
}

// terraformRoots filters out reusable-module directories (anything under a
// path segment named "modules"), which are not deployable roots.
func terraformRoots(tfDirs map[string]bool) []string {
	var out []string
	for dir := range tfDirs {
		if isUnderSegment(dir, "modules") {
			continue
		}
		out = append(out, dir)
	}
	// If everything was under modules/, fall back to all .tf dirs so we never
	// report zero units for a valid Terraform repo.
	if len(out) == 0 {
		out = keys(tfDirs)
	}
	return out
}

func isUnderSegment(path, seg string) bool {
	for _, p := range strings.Split(filepath.ToSlash(path), "/") {
		if p == seg {
			return true
		}
	}
	return false
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// relSorted converts absolute dirs to paths relative to root and sorts them.
func relSorted(root string, dirs []string) []string {
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if rel, err := filepath.Rel(root, d); err == nil {
			out = append(out, filepath.ToSlash(rel))
		} else {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// IsIaCDir reports whether dir directly contains any Terraform/Terragrunt file.
// Useful as a cheap precondition check.
func IsIaCDir(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if n == "terragrunt.hcl" || n == "root.hcl" || n == "Pulumi.yaml" || n == "Pulumi.yml" ||
			strings.HasSuffix(n, ".tf") || strings.HasSuffix(n, ".tofu") {
			return true
		}
	}
	return false
}
