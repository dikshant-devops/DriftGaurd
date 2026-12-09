// Package resolve turns drift findings into LOCAL changes only: it edits
// Terraform source in place to codify observed values (accept drift into code),
// generates import/moved blocks, or — when a change cannot be expressed safely
// — emits a suggested patch for the user. It never applies anything to a cloud.
package resolve

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"

	"driftguard/internal/backup"
	"driftguard/internal/diffutil"
	"driftguard/internal/drift"
	"driftguard/internal/hclsrc"
)

// Action is what DriftGuard did (or recommends) for a finding.
type Action string

const (
	ActionCodified       Action = "codified"        // source edited in place
	ActionImportBlock    Action = "import-block"    // generated import {} for an unmanaged resource
	ActionSuggestedPatch Action = "suggested-patch" // could not auto-edit; textual suggestion
	ActionNeedsHuman     Action = "needs-human"     // high-risk; explicit human decision required
	ActionSkipped        Action = "skipped"
)

// Resolution records the outcome for one finding.
type Resolution struct {
	Finding drift.Finding `json:"finding"`
	Action  Action        `json:"action"`
	Files   []string      `json:"files,omitempty"`
	Patch   string        `json:"patch,omitempty"`
	Diff    string        `json:"diff,omitempty"` // unified diff of a previewed (unwritten) edit
	Reason  string        `json:"reason,omitempty"`
}

// codifyOpts tunes the codify path. preview computes edits without writing;
// backup (when non-nil) snapshots a file before it is edited so the run can be
// reverted.
type codifyOpts struct {
	preview bool
	backup  *backup.Set
}

// AnyCodified reports whether at least one resolution edited source, i.e. the
// loop can expect the plan to move toward convergence.
func AnyCodified(rs []Resolution) bool {
	for _, r := range rs {
		if r.Action == ActionCodified {
			return true
		}
	}
	return false
}

// ResolveUnit dispatches by tool and WRITES local edits. unitDir is the
// absolute unit directory.
func ResolveUnit(tool, unitDir string, findings []drift.Finding) []Resolution {
	return resolveUnit(tool, unitDir, findings, codifyOpts{})
}

// PreviewUnit computes the codify edits WITHOUT writing, returning resolutions
// whose Diff shows the exact change. It is meaningful for the HCL tools
// (terraform/opentofu/terragrunt); for Pulumi/CloudFormation it returns a
// "preview unsupported" note rather than editing anything.
func PreviewUnit(tool, unitDir string, findings []drift.Finding) []Resolution {
	return resolveUnit(tool, unitDir, findings, codifyOpts{preview: true})
}

// ResolveUnitOpts is like ResolveUnit but snapshots each edited file into bk
// (when non-nil) before writing, so the run can be undone with `driftguard
// revert`.
func ResolveUnitOpts(tool, unitDir string, findings []drift.Finding, bk *backup.Set) []Resolution {
	return resolveUnit(tool, unitDir, findings, codifyOpts{backup: bk})
}

func resolveUnit(tool, unitDir string, findings []drift.Finding, opts codifyOpts) []Resolution {
	switch tool {
	case "terragrunt", "mixed":
		return resolveTerragrunt(unitDir, findings) // suggestion-only; never writes
	case "pulumi":
		if opts.preview {
			return previewUnsupported(findings, "pulumi")
		}
		return resolvePulumi(unitDir, findings, opts.backup)
	case "cloudformation":
		if opts.preview {
			return previewUnsupported(findings, "cloudformation")
		}
		return resolveCloudFormation(unitDir, findings)
	default:
		return resolveTerraform(unitDir, findings, opts)
	}
}

// previewUnsupported marks findings for a tool that has no in-place literal
// codify, so --preview neither writes nor pretends to have a diff.
func previewUnsupported(findings []drift.Finding, tool string) []Resolution {
	out := make([]Resolution, 0, len(findings))
	for _, f := range findings {
		out = append(out, suggest(f, "preview not supported for "+tool+"; run resolve without --preview, or --dry-run to inspect drift"))
	}
	return out
}

func resolveTerraform(unitDir string, findings []drift.Finding, opts codifyOpts) []Resolution {
	out := make([]Resolution, 0, len(findings))
	for _, f := range findings {
		switch f.Kind {
		case drift.KindUpdate:
			out = append(out, codifyUpdate(unitDir, f, opts))
		case drift.KindReplace:
			out = append(out, needsHuman(f, "replacement (destroy+recreate) is never auto-applied; review before applying"))
		case drift.KindDeletedInCloud:
			out = append(out, needsHuman(f, "resource deleted out-of-band; decide whether to recreate (apply) or remove it from configuration"))
		case drift.KindDelete:
			out = append(out, suggest(f, "plan would delete this resource; if intended, remove it from configuration and commit"))
		case drift.KindCreate:
			out = append(out, suggest(f, "plan would create this resource; if it already exists in the cloud, import it instead"))
		default:
			out = append(out, Resolution{Finding: f, Action: ActionSkipped, Reason: "no action for " + string(f.Kind)})
		}
	}
	return out
}

// codifyUpdate edits the resource's literal attributes to the observed cloud
// values so a subsequent plan is a no-op. Non-literal/sensitive/computed/
// indexed attributes become suggestions instead of silent rewrites.
func codifyUpdate(unitDir string, f drift.Finding, opts codifyOpts) Resolution {
	attrs := driftedAttrs(f)
	if len(attrs) == 0 {
		return Resolution{Finding: f, Action: ActionSkipped, Reason: "no attribute-level diff"}
	}
	if f.Module != "" {
		// The block lives inside a module, not in this unit's own files. Matching
		// by type+name here could edit an unrelated same-named root resource, and
		// editing the module body would change every caller. Fix it at the module
		// call site instead.
		return suggest(f, "resource is inside "+f.Module+"; codify at the module call site (the module body is shared), not in this unit's root files")
	}
	live := f.Live()
	file, found := locateBlockFile(unitDir, f.Type, f.Name)
	if !found {
		return suggest(f, "could not locate resource block "+f.Type+"."+f.Name+" in source")
	}
	src, err := os.ReadFile(file)
	if err != nil {
		return needsHuman(f, "reading "+file+": "+err.Error())
	}
	base := filepath.Base(file)

	cur := src
	var applied, pending []string
	for _, a := range attrs {
		dec, err := hclsrc.Evaluate(cur, base, f.Type, f.Name, a, f.SensitiveKey(a), f.Unknown[a], live[a])
		if err != nil {
			pending = append(pending, a+" ("+err.Error()+")")
			continue
		}
		if !dec.Codifiable {
			pending = append(pending, a+" ("+dec.Reason+")")
			continue
		}
		next, changed, err := hclsrc.SetResourceAttr(cur, base, f.Type, f.Name, a, live[a])
		if err != nil || !changed {
			pending = append(pending, a)
			continue
		}
		cur = next
		applied = append(applied, a)
	}

	rel := relTo(unitDir, file)

	if len(applied) == 0 {
		return suggest(f, "attributes require manual codification: "+strings.Join(pending, "; "))
	}

	// Preview: show the exact edit as a unified diff; write nothing.
	if opts.preview {
		res := Resolution{Finding: f, Action: ActionCodified, Files: []string{rel},
			Reason: "would set " + strings.Join(applied, ", ") + " to observed value(s)",
			Diff:   diffutil.Unified(rel, rel, src, cur)}
		if len(pending) > 0 {
			res.Patch = "manual review needed for: " + strings.Join(pending, "; ")
		}
		return res
	}

	if opts.backup != nil {
		if err := opts.backup.Save(file); err != nil {
			return needsHuman(f, "backing up "+file+": "+err.Error())
		}
	}
	if err := os.WriteFile(file, cur, 0o644); err != nil {
		return needsHuman(f, "writing "+file+": "+err.Error())
	}
	if len(pending) == 0 {
		return Resolution{Finding: f, Action: ActionCodified, Files: []string{rel},
			Reason: "set " + strings.Join(applied, ", ") + " to observed value(s)"}
	}
	return Resolution{Finding: f, Action: ActionCodified, Files: []string{rel},
		Reason: "set " + strings.Join(applied, ", "),
		Patch:  "manual review needed for: " + strings.Join(pending, "; ")}
}

// driftedAttrs returns the attribute keys whose value differs between Before
// and After (what actually drifted). It considers the union of both key sets so
// an attribute the cloud dropped (present in Before, absent in After) is not
// missed.
func driftedAttrs(f drift.Finding) []string {
	keys := make(map[string]struct{}, len(f.Before)+len(f.After))
	for k := range f.Before {
		keys[k] = struct{}{}
	}
	for k := range f.After {
		keys[k] = struct{}{}
	}
	var out []string
	for k := range keys {
		if !reflect.DeepEqual(f.After[k], f.Before[k]) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// locateBlockFile finds the .tf file containing resource rType.rName.
func locateBlockFile(unitDir, rType, rName string) (string, bool) {
	entries, err := os.ReadDir(unitDir)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if e.IsDir() || !(strings.HasSuffix(e.Name(), ".tf") || strings.HasSuffix(e.Name(), ".tofu")) {
			continue
		}
		path := filepath.Join(unitDir, e.Name())
		src, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if _, info, err := hclsrc.Inspect(src, e.Name(), rType, rName, ""); err == nil && info.Found {
			return path, true
		}
	}
	return "", false
}

func relTo(dir, file string) string {
	if rel, err := filepath.Rel(dir, file); err == nil {
		return filepath.ToSlash(rel)
	}
	return file
}

func suggest(f drift.Finding, reason string) Resolution {
	return Resolution{Finding: f, Action: ActionSuggestedPatch, Reason: reason, Patch: buildPatch(f)}
}

func needsHuman(f drift.Finding, reason string) Resolution {
	return Resolution{Finding: f, Action: ActionNeedsHuman, Reason: reason, Patch: buildPatch(f)}
}

// GenerateImports writes Terraform import{} blocks for KindCreate findings —
// resources the config would create that may already exist in the cloud — into
// dg-imports.tf so the user can set the id and adopt them (notify-only; the user
// applies). Indexed resources (count/for_each) are left as suggestions since a
// single import block cannot address them safely. Existing dg-imports.tf content
// is preserved (blocks are appended). bk, when non-nil, snapshots the file first.
func GenerateImports(unitDir string, findings []drift.Finding, bk *backup.Set) []Resolution {
	return GenerateImportsWithIDs(unitDir, findings, nil, bk)
}

// GenerateImportsWithIDs is GenerateImports with known cloud IDs
// (address -> id, e.g. from --import-id). Addresses without an ID get a
// REPLACE_WITH_ID placeholder. Addresses that already have an import block in
// dg-imports.tf are skipped, so re-runs are idempotent. The import is written
// into the file for the user to plan/apply — never pushed into remote state.
func GenerateImportsWithIDs(unitDir string, findings []drift.Finding, ids map[string]string, bk *backup.Set) []Resolution {
	var out []Resolution
	var toWrite []drift.Finding
	for _, f := range findings {
		if f.Kind != drift.KindCreate {
			continue
		}
		if strings.ContainsAny(f.Address, "[\"") {
			out = append(out, suggest(f, "indexed resource; add an import block manually"))
			continue
		}
		toWrite = append(toWrite, f)
	}
	if len(toWrite) == 0 {
		return out
	}

	path := filepath.Join(unitDir, "dg-imports.tf")
	existing, _ := os.ReadFile(path)
	file, diags := hclwrite.ParseConfig(existing, "dg-imports.tf", hcl.InitialPos)
	if diags.HasErrors() || file == nil {
		file = hclwrite.NewEmptyFile() // corrupt/absent: start fresh
	}
	body := file.Body()
	have := map[string]bool{}
	for _, blk := range body.Blocks() {
		if blk.Type() == "import" {
			if a := blk.Body().GetAttribute("to"); a != nil {
				have[strings.TrimSpace(string(a.Expr().BuildTokens(nil).Bytes()))] = true
			}
		}
	}
	var written []drift.Finding
	for _, f := range toWrite {
		if have[f.Address] {
			out = append(out, Resolution{Finding: f, Action: ActionSkipped, Reason: "import block already present in dg-imports.tf"})
			continue
		}
		id := ids[f.Address]
		if id == "" {
			id = "REPLACE_WITH_ID"
		}
		blk := body.AppendNewBlock("import", nil)
		blk.Body().SetAttributeTraversal("to", addrTraversal(f.Address))
		blk.Body().SetAttributeRaw("id", quotedTokens(id))
		body.AppendNewline()
		written = append(written, f)
	}
	toWrite = written
	if len(toWrite) == 0 {
		return out
	}

	if bk != nil && len(existing) > 0 {
		if err := bk.Save(path); err != nil {
			for _, f := range toWrite {
				out = append(out, needsHuman(f, "backing up "+path+": "+err.Error()))
			}
			return out
		}
	}
	if err := os.WriteFile(path, file.Bytes(), 0o644); err != nil {
		for _, f := range toWrite {
			out = append(out, needsHuman(f, "writing "+path+": "+err.Error()))
		}
		return out
	}
	for _, f := range toWrite {
		reason := "generated import block — set id and apply to adopt the existing resource"
		if ids[f.Address] != "" {
			reason = "generated import block with id " + ids[f.Address] + " — plan/apply adopts the existing resource"
		}
		out = append(out, Resolution{
			Finding: f, Action: ActionImportBlock, Files: []string{"dg-imports.tf"}, Reason: reason,
		})
	}
	return out
}

// addrTraversal turns a resource address (e.g. aws_instance.web or
// module.x.aws_instance.web) into an HCL traversal for an import block's `to`.
func addrTraversal(address string) hcl.Traversal {
	parts := strings.Split(address, ".")
	tr := hcl.Traversal{hcl.TraverseRoot{Name: parts[0]}}
	for _, p := range parts[1:] {
		tr = append(tr, hcl.TraverseAttr{Name: p})
	}
	return tr
}

// quotedTokens builds the token stream for a double-quoted HCL string literal
// (avoids a direct dependency on go-cty for a simple string value).
func quotedTokens(s string) hclwrite.Tokens {
	return hclwrite.Tokens{
		{Type: hclsyntax.TokenOQuote, Bytes: []byte(`"`)},
		{Type: hclsyntax.TokenQuotedLit, Bytes: []byte(s)},
		{Type: hclsyntax.TokenCQuote, Bytes: []byte(`"`)},
	}
}
