// Package assist lets a language model PROPOSE source edits for drift the
// deterministic codifier could not place, and keeps an edit only if it passes
// the validation gate and actually improves the plan. It is built for token
// efficiency: one request per unit carrying a compact, redacted context pack
// (provenance hops + the exact source blocks), never whole files or values
// Terraform marked sensitive.
//
// Safety: edits are structured find/replace operations limited to .tf/.tfvars/
// .hcl files inside the repository (never .terraform/, .driftguard/, state or
// lock files); each `find` must match exactly once; everything is applied in
// memory first and rolled back byte-for-byte if any check fails. Nothing is
// ever applied to cloud infrastructure.
package assist

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Edit is one find/replace operation on a repo-relative file.
type Edit struct {
	File    string `json:"file"`
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

// Proposal is the model's structured answer.
type Proposal struct {
	Edits       []Edit `json:"edits"`
	Explanation string `json:"explanation"`
}

// MaxEdits bounds a single proposal.
const MaxEdits = 12

// ParseProposal extracts the JSON proposal, tolerating code fences.
func ParseProposal(text string) (Proposal, error) {
	t := strings.TrimSpace(text)
	if i := strings.Index(t, "{"); i >= 0 {
		if j := strings.LastIndex(t, "}"); j > i {
			t = t[i : j+1]
		}
	}
	var p Proposal
	if err := json.Unmarshal([]byte(t), &p); err != nil {
		return Proposal{}, fmt.Errorf("model reply is not a JSON proposal: %w", err)
	}
	if len(p.Edits) > MaxEdits {
		return Proposal{}, fmt.Errorf("proposal has %d edits (max %d)", len(p.Edits), MaxEdits)
	}
	return p, nil
}

var errOutside = errors.New("edit target is outside the editable IaC source")

// CheckPath allows only IaC source files inside the repo.
func CheckPath(root, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.Contains(rel, "\\") {
		return "", errOutside
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	if clean == "." || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", errOutside
	}
	for _, seg := range strings.Split(clean, "/") {
		switch seg {
		case ".terraform", ".terragrunt-cache", ".driftguard", ".git":
			return "", errOutside
		}
	}
	base := filepath.Base(clean)
	switch {
	case strings.HasSuffix(base, ".tfstate"), strings.HasSuffix(base, ".tfstate.backup"), base == ".terraform.lock.hcl":
		return "", errOutside
	case strings.HasSuffix(base, ".tf"), strings.HasSuffix(base, ".tofu"), strings.HasSuffix(base, ".tfvars"), strings.HasSuffix(base, ".hcl"):
	default:
		return "", errOutside
	}
	abs := filepath.Join(root, filepath.FromSlash(clean))
	// Resolve symlinks so a link inside the repo cannot point outside it.
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		rootReal, _ := filepath.EvalSymlinks(root)
		if r, err := filepath.Rel(rootReal, real); err != nil || strings.HasPrefix(r, "..") {
			return "", errOutside
		}
	}
	return abs, nil
}

// Change is a staged edit set: original and new bytes per file.
type Change struct {
	Root     string
	Original map[string][]byte // rel -> bytes before
	Updated  map[string][]byte // rel -> bytes after
}

// Files returns the changed files, sorted.
func (c *Change) Files() []string {
	var out []string
	for f := range c.Updated {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}

// Stage validates a proposal and computes the new file contents in memory.
// Every `find` must occur exactly once in the (progressively edited) file.
func Stage(root string, p Proposal) (*Change, error) {
	if len(p.Edits) == 0 {
		return nil, errors.New("proposal contains no edits")
	}
	c := &Change{Root: root, Original: map[string][]byte{}, Updated: map[string][]byte{}}
	for i, e := range p.Edits {
		abs, err := CheckPath(root, e.File)
		if err != nil {
			return nil, fmt.Errorf("edit %d (%s): %w", i+1, e.File, err)
		}
		rel := filepath.ToSlash(filepath.Clean(e.File))
		cur, ok := c.Updated[rel]
		if !ok {
			b, err := os.ReadFile(abs)
			if err != nil {
				return nil, fmt.Errorf("edit %d: %w", i+1, err)
			}
			c.Original[rel], cur = b, b
		}
		if e.Find == "" {
			return nil, fmt.Errorf("edit %d (%s): empty find", i+1, rel)
		}
		if n := strings.Count(string(cur), e.Find); n != 1 {
			return nil, fmt.Errorf("edit %d (%s): find text matches %d times (must be exactly 1)", i+1, rel, n)
		}
		c.Updated[rel] = []byte(strings.Replace(string(cur), e.Find, e.Replace, 1))
	}
	return c, nil
}

// Write applies the staged change to disk.
func (c *Change) Write() error {
	for _, rel := range c.Files() {
		if err := os.WriteFile(filepath.Join(c.Root, filepath.FromSlash(rel)), c.Updated[rel], 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Rollback restores every file to its original bytes.
func (c *Change) Rollback() error {
	var first error
	for _, rel := range c.Files() {
		if err := os.WriteFile(filepath.Join(c.Root, filepath.FromSlash(rel)), c.Original[rel], 0o644); err != nil && first == nil {
			first = err
		}
	}
	return first
}
