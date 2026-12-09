// Package scaffold generates canonical Terraform or Terragrunt project layouts
// from templates, using only text/template. Output is cloud-agnostic
// (placeholders) and is immediately compatible with `driftguard init`.
package scaffold

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"text/template"
)

// Name must start with a letter/underscore and contain only letters, digits,
// '-' or '_'. Env/Region are used as filesystem path segments AND interpolated
// into HCL, so they are restricted to a safe segment charset (no '/', '\', '.',
// so neither path traversal via '..' nor an absolute path nor HCL injection via
// a quote/'${' is possible). This is the security gate for the generator.
var (
	reName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	reSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*$`)
)

// Options controls generation.
type Options struct {
	Tool    string   // terraform | terragrunt
	Name    string   // project/platform name
	Cloud   string   // aws | gcp | azure | none (empty => none)
	Dir     string   // output directory
	Envs    []string // default: dev, stage, prod
	Regions []string // default: us-east-1
	Modules []string // starter modules to generate (e.g. "network")
	Force   bool     // overwrite existing files
	// SkipExisting (--add): write only files that don't already exist (idempotent
	// growth into an existing repo) instead of erroring on a collision.
	SkipExisting bool
	// DryRun: render + validate everything and return the paths that WOULD be
	// written, without touching the filesystem.
	DryRun bool
}

// validModules is the starter-module catalog (thin wrappers over pinned
// upstream registry modules). Extend as the catalog grows.
var validModules = map[string]bool{"network": true}

// validClouds is the set of supported --cloud values ("" is normalized to
// "none", the cloud-agnostic skeleton).
var validClouds = map[string]bool{"aws": true, "gcp": true, "azure": true, "none": true}

// fileSpec is one output file: a literal path plus a templated body rendered
// with its own data.
type fileSpec struct {
	path    string
	content string
	data    tmplData
}

type tmplData struct {
	Name    string
	Cloud   string
	Env     string
	Region  string
	Envs    []string
	Regions []string
}

// Generate writes the project and returns the created files (relative to Dir).
func Generate(o Options) ([]string, error) {
	if o.Name == "" {
		o.Name = "platform"
	}
	if len(o.Envs) == 0 {
		o.Envs = []string{"dev", "stage", "prod"}
	}
	if len(o.Regions) == 0 {
		o.Regions = []string{"us-east-1"}
	}
	if o.Cloud == "" {
		o.Cloud = "none"
	}

	if err := validateOptions(o); err != nil {
		return nil, err
	}

	var specs []fileSpec
	switch o.Tool {
	case "terraform":
		specs = terraformSpecs(o)
	case "terragrunt":
		specs = terragruntSpecs(o)
	default:
		return nil, fmt.Errorf("unsupported tool %q (want terraform|terragrunt)", o.Tool)
	}

	// Phase 1: render every file into memory. A template error here writes
	// nothing to disk, so a failure can never leave a half-scaffolded tree.
	type outFile struct {
		path string
		body []byte
	}
	files := make([]outFile, 0, len(specs))
	for _, s := range specs {
		body, err := render(s.content, s.data)
		if err != nil {
			return nil, fmt.Errorf("rendering %s: %w", s.path, err)
		}
		files = append(files, outFile{s.path, []byte(body)})
	}

	// Existing-file policy (checked after rendering, before any write):
	//   --force        overwrite; --add (SkipExisting) skip; otherwise error.
	var toWrite []outFile
	for _, f := range files {
		_, statErr := os.Stat(filepath.Join(o.Dir, filepath.FromSlash(f.path)))
		exists := statErr == nil
		switch {
		case !exists, o.Force:
			toWrite = append(toWrite, f)
		case o.SkipExisting:
			// idempotent add: leave the existing file untouched
		default:
			return nil, fmt.Errorf("refusing to overwrite existing file %s (use --force to overwrite, or --add to skip existing)", f.path)
		}
	}

	// Dry run: report what would be written without touching the filesystem.
	if o.DryRun {
		paths := make([]string, 0, len(toWrite))
		for _, f := range toWrite {
			paths = append(paths, f.path)
		}
		sort.Strings(paths)
		return paths, nil
	}

	// Phase 2: write.
	var written []string
	for _, f := range toWrite {
		full := filepath.Join(o.Dir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return written, err
		}
		if err := os.WriteFile(full, f.body, 0o644); err != nil {
			return written, err
		}
		written = append(written, f.path)
	}
	sort.Strings(written)
	return written, nil
}

// validateOptions enforces the security gate on user-supplied values: Name must
// be identifier-shaped, and each Env/Region must be a safe path segment. This
// prevents HCL injection (a quote/'${' in an interpolated value) and path
// traversal (a '/', '\', or '..' escaping the output directory).
func validateOptions(o Options) error {
	if !reName.MatchString(o.Name) {
		return fmt.Errorf("invalid name %q: must start with a letter or '_' and contain only letters, digits, '-' or '_'", o.Name)
	}
	if o.Cloud != "" && !validClouds[o.Cloud] {
		return fmt.Errorf("invalid cloud %q (want aws|gcp|azure|none)", o.Cloud)
	}
	for _, m := range o.Modules {
		if !validModules[m] {
			return fmt.Errorf("unknown module %q (available: network)", m)
		}
	}
	for _, e := range o.Envs {
		if !reSegment.MatchString(e) {
			return fmt.Errorf("invalid environment %q: must be a safe path segment (letters, digits, '-', '_'; no separators or '..')", e)
		}
	}
	for _, r := range o.Regions {
		if !reSegment.MatchString(r) {
			return fmt.Errorf("invalid region %q: must be a safe path segment (letters, digits, '-', '_'; no separators or '..')", r)
		}
	}
	return nil
}

func render(tmpl string, data tmplData) (string, error) {
	t, err := template.New("f").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}
