package resolve

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"driftguard/internal/backup"
	"driftguard/internal/diffutil"
	"driftguard/internal/drift"
	"driftguard/internal/hclsrc"
	"driftguard/internal/repograph"
)

// GraphOpts configures graph-aware codify.
type GraphOpts struct {
	Backup  *backup.Set // snapshot each file before its first edit (for revert)
	Preview bool        // compute edits and diffs, write nothing
}

// ResolveGraph codifies drift using the repository graph: for every drifted
// attribute it traces where the value is really defined (resource literal,
// local, tfvars entry, module call argument, variable default, Terragrunt
// input/local) and rewrites exactly that literal to the LIVE value — but only
// when nothing else reads it. Everything else becomes a precise suggestion
// that names the provenance chain. root is the repo root; unit is the
// root-relative unit dir.
//
// It works for Terraform/OpenTofu roots AND Terragrunt units whose module is
// local; remote modules and shared values are never edited.
func ResolveGraph(g *repograph.Graph, root, unit string, findings []drift.Finding, opts GraphOpts) []Resolution {
	ed := newEditor(root, opts)
	out := make([]Resolution, 0, len(findings))
	for _, f := range findings {
		switch f.Kind {
		case drift.KindUpdate:
			out = append(out, codifyTraced(g, ed, unit, f))
		case drift.KindReplace:
			out = append(out, needsHuman(f, "replacement (destroy+recreate) is never auto-applied; review before applying"))
		case drift.KindDeletedInCloud:
			out = append(out, needsHuman(f, "resource deleted out-of-band; decide whether to recreate (apply) or remove it from configuration"))
		case drift.KindDelete:
			out = append(out, suggest(f, "plan would delete this resource; if intended, remove it from configuration and commit"))
		case drift.KindCreate:
			out = append(out, suggest(f, "plan would create this resource; if it already exists in the cloud, re-run with --import-id ADDRESS=ID to write an import{} block"))
		default:
			out = append(out, Resolution{Finding: f, Action: ActionSkipped, Reason: "no action for " + string(f.Kind)})
		}
	}
	if err := ed.flush(out); err != nil {
		for i := range out {
			if out[i].Action == ActionCodified {
				out[i] = needsHuman(out[i].Finding, "writing edits: "+err.Error())
			}
		}
	}
	return out
}

func codifyTraced(g *repograph.Graph, ed *editor, unit string, f drift.Finding) Resolution {
	attrs := driftedAttrs(f)
	if len(attrs) == 0 {
		return Resolution{Finding: f, Action: ActionSkipped, Reason: "no attribute-level diff"}
	}
	live := f.Live()
	var applied, pending []string
	files := map[string]bool{}
	for _, a := range attrs {
		switch {
		case f.SensitiveKey(a):
			pending = append(pending, a+" (sensitive)")
			continue
		case f.Unknown[a]:
			pending = append(pending, a+" (computed/unknown)")
			continue
		}
		tr := g.Trace(unit, f.Address, a)
		if tr.Target == nil {
			pending = append(pending, a+" ("+tr.Reason+")")
			continue
		}
		file, path := targetLocation(*tr.Target)
		if err := ed.set(file, path, live[a]); err != nil {
			pending = append(pending, a+" ("+err.Error()+")")
			continue
		}
		files[file] = true
		applied = append(applied, fmt.Sprintf("%s via %s %q in %s:%d", a, tr.Target.Kind, tr.Target.Name, file, tr.Target.Ref.Line))
	}
	if len(applied) == 0 {
		return suggest(f, "attributes require manual codification: "+strings.Join(pending, "; "))
	}
	res := Resolution{Finding: f, Action: ActionCodified, Files: sortedSet(files),
		Reason: "set " + strings.Join(applied, ", ") + " to the live value"}
	if ed.opts.Preview {
		res.Reason = "would " + res.Reason
	}
	if len(pending) > 0 {
		res.Patch = "manual review needed for: " + strings.Join(pending, "; ")
	}
	return res
}

// targetLocation maps a provenance hop to the file and expression to edit.
func targetLocation(h repograph.Hop) (string, hclsrc.ExprPath) {
	file := h.Ref.File
	switch h.Kind {
	case repograph.HopResourceAttr:
		typ, name, _ := strings.Cut(h.Owner, ".")
		return file, hclsrc.ExprPath{Block: "resource", Labels: []string{typ, name}, Attr: h.Name}
	case repograph.HopLocal, repograph.HopTGLocal:
		return file, hclsrc.ExprPath{Block: "locals", Attr: h.Name}
	case repograph.HopVariableDefault:
		return file, hclsrc.ExprPath{Block: "variable", Labels: []string{h.Name}, Attr: "default"}
	case repograph.HopModuleArg:
		return file, hclsrc.ExprPath{Block: "module", Labels: []string{h.Owner}, Attr: h.Name}
	case repograph.HopTFVars:
		return file, hclsrc.ExprPath{Attr: h.Name}
	case repograph.HopTGInput:
		return file, hclsrc.ExprPath{Attr: "inputs", ObjectKey: h.Name}
	}
	return file, hclsrc.ExprPath{Attr: h.Name}
}

// editor accumulates edits per file in memory so several attributes (and
// findings) can touch the same file, then writes each file once.
type editor struct {
	root     string
	opts     GraphOpts
	original map[string][]byte
	current  map[string][]byte
}

func newEditor(root string, opts GraphOpts) *editor {
	return &editor{root: root, opts: opts, original: map[string][]byte{}, current: map[string][]byte{}}
}

func (e *editor) set(rel string, path hclsrc.ExprPath, value any) error {
	if rel == "" || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return fmt.Errorf("refusing to edit %q outside the repository", rel)
	}
	src, ok := e.current[rel]
	if !ok {
		b, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		e.original[rel], src = b, b
	}
	next, err := hclsrc.ReplaceLiteral(src, filepath.Base(rel), path, value)
	if err != nil {
		return err
	}
	e.current[rel] = next
	return nil
}

// flush writes changed files (or attaches diffs in preview mode).
func (e *editor) flush(rs []Resolution) error {
	var files []string
	for f := range e.current {
		files = append(files, f)
	}
	sort.Strings(files)
	diffs := map[string]string{}
	for _, rel := range files {
		if string(e.original[rel]) == string(e.current[rel]) {
			continue
		}
		diffs[rel] = diffutil.Unified(rel, rel, e.original[rel], e.current[rel])
		if e.opts.Preview {
			continue
		}
		abs := filepath.Join(e.root, filepath.FromSlash(rel))
		if e.opts.Backup != nil {
			if err := e.opts.Backup.Save(abs); err != nil {
				return err
			}
		}
		if err := os.WriteFile(abs, e.current[rel], 0o644); err != nil {
			return err
		}
	}
	// Attach each file's diff once (to the first resolution that touched it).
	for i := range rs {
		for _, f := range rs[i].Files {
			if d, ok := diffs[f]; ok {
				rs[i].Diff += d
				delete(diffs, f)
			}
		}
	}
	return nil
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
