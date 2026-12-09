package repograph

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"

	"driftguard/internal/hclsrc"
	"driftguard/internal/inventory"
)

type builder struct {
	root string
	g    *Graph
	seen map[string]bool // local module dirs already parsed (or in progress)
}

func (b *builder) rel(abs string) string {
	r, err := filepath.Rel(b.root, abs)
	if err != nil {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(r)
}

func (b *builder) note(format string, a ...any) {
	b.g.Notes = append(b.g.Notes, fmt.Sprintf(format, a...))
}

// parseFile parses one HCL file, records its hash, and returns its body.
func (b *builder) parseFile(abs string) (*hclsyntax.Body, []byte, bool) {
	src, err := os.ReadFile(abs)
	if err != nil {
		b.note("reading %s: %v", b.rel(abs), err)
		return nil, nil, false
	}
	if h, err := hashFile(abs); err == nil {
		b.g.Hashes[b.rel(abs)] = h
	}
	f, diags := hclsyntax.ParseConfig(src, b.rel(abs), hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		b.note("parse error in %s: %s", b.rel(abs), firstDiag(diags))
		return nil, nil, false
	}
	body, ok := f.Body.(*hclsyntax.Body)
	return body, src, ok
}

func firstDiag(d hcl.Diagnostics) string {
	for _, x := range d {
		if x.Severity == hcl.DiagError {
			return x.Summary
		}
	}
	return d.Error()
}

func (b *builder) unit(iu inventory.Unit) Unit {
	dirAbs := filepath.Join(b.root, filepath.FromSlash(iu.Dir))
	u := Unit{
		Dir: iu.Dir, Env: iu.Env, Region: iu.Region, Component: iu.Component,
		Backend: iu.Backend, DependsOn: iu.DependsOn,
	}
	if u.Component == "" {
		u.Component = iu.Dir
	}
	if hasTF(dirAbs) {
		u.Config = b.config(dirAbs)
	}
	if tg := filepath.Join(dirAbs, "terragrunt.hcl"); fileExists(tg) {
		u.TG = b.terragrunt(tg)
		if u.TG != nil && isLocalSource(u.TG.Source) {
			src := strings.Replace(u.TG.Source, "//", "/", 1)
			modAbs := filepath.Clean(filepath.Join(dirAbs, filepath.FromSlash(src)))
			if fileExists(modAbs) {
				u.ModuleDir = b.rel(modAbs)
				b.module(modAbs)
			} else {
				b.note("%s: terraform.source %q does not exist locally", iu.Dir, u.TG.Source)
			}
		}
	}
	u.VarFiles = b.varFiles(dirAbs, iu.VarFiles)
	return u
}

// module parses a local child module once and registers it in Graph.Modules.
func (b *builder) module(dirAbs string) {
	rel := b.rel(dirAbs)
	if b.seen[rel] {
		return
	}
	b.seen[rel] = true
	if strings.HasPrefix(rel, "..") {
		b.note("module %s is outside the repository root; not parsed", rel)
		return
	}
	b.g.Modules[rel] = b.config(dirAbs)
}

func (b *builder) config(dirAbs string) *Config {
	c := &Config{Dir: b.rel(dirAbs)}
	entries, _ := os.ReadDir(dirAbs)
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !(strings.HasSuffix(n, ".tf") || strings.HasSuffix(n, ".tofu")) {
			continue
		}
		abs := filepath.Join(dirAbs, n)
		body, src, ok := b.parseFile(abs)
		if !ok {
			continue
		}
		c.Files = append(c.Files, b.rel(abs))
		b.configBody(c, dirAbs, body, src)
	}
	sort.Slice(c.Resources, func(i, j int) bool {
		return c.Resources[i].Type+"."+c.Resources[i].Name < c.Resources[j].Type+"."+c.Resources[j].Name
	})
	return c
}

func (b *builder) configBody(c *Config, dirAbs string, body *hclsyntax.Body, src []byte) {
	file := body.SrcRange.Filename
	for _, blk := range body.Blocks {
		switch blk.Type {
		case "terraform":
			if a, ok := blk.Body.Attributes["required_version"]; ok {
				c.RequiredVersion = stringOrText(a.Expr, src)
			}
			for _, inner := range blk.Body.Blocks {
				switch inner.Type {
				case "backend":
					if len(inner.Labels) > 0 {
						c.Backend = inner.Labels[0]
					}
				case "cloud":
					c.Backend = "cloud"
				case "required_providers":
					if c.Providers == nil {
						c.Providers = map[string]string{}
					}
					for name, a := range inner.Body.Attributes {
						c.Providers[name] = providerVersion(a.Expr, src)
					}
				}
			}
		case "provider":
			if len(blk.Labels) > 0 {
				c.ProviderBlocks = append(c.ProviderBlocks, blk.Labels[0])
			}
		case "variable":
			if len(blk.Labels) == 0 {
				continue
			}
			v := Variable{Name: blk.Labels[0], Loc: loc(file, blk.DefRange())}
			if a, ok := blk.Body.Attributes["type"]; ok {
				v.Type = text(a.Expr, src)
			}
			if a, ok := blk.Body.Attributes["description"]; ok {
				v.Description = stringOrText(a.Expr, src)
			}
			if a, ok := blk.Body.Attributes["sensitive"]; ok {
				v.Sensitive = boolLiteral(a.Expr)
			}
			if a, ok := blk.Body.Attributes["default"]; ok {
				r := ref(a.Expr, src)
				v.Default = &r
			}
			c.Variables = append(c.Variables, v)
		case "output":
			if len(blk.Labels) == 0 {
				continue
			}
			o := Output{Name: blk.Labels[0], Loc: loc(file, blk.DefRange())}
			if a, ok := blk.Body.Attributes["description"]; ok {
				o.Description = stringOrText(a.Expr, src)
			}
			if a, ok := blk.Body.Attributes["sensitive"]; ok {
				o.Sensitive = boolLiteral(a.Expr)
			}
			c.Outputs = append(c.Outputs, o)
		case "locals":
			if c.Locals == nil {
				c.Locals = map[string]Ref{}
			}
			for name, a := range blk.Body.Attributes {
				c.Locals[name] = ref(a.Expr, src)
			}
		case "resource":
			if len(blk.Labels) != 2 {
				continue
			}
			r := Resource{Type: blk.Labels[0], Name: blk.Labels[1], Loc: loc(file, blk.DefRange()), Attrs: map[string]Ref{}}
			for name, a := range blk.Body.Attributes {
				switch name {
				case "count", "for_each":
					r.Indexed = true
				case "depends_on", "provider":
				default:
					r.Attrs[name] = ref(a.Expr, src)
				}
			}
			for _, inner := range blk.Body.Blocks {
				if inner.Type != "lifecycle" {
					continue
				}
				if a, ok := inner.Body.Attributes["ignore_changes"]; ok && strings.TrimSpace(text(a.Expr, src)) == "all" {
					c.IgnoreAll = append(c.IgnoreAll, r.Type+"."+r.Name)
				}
			}
			if len(r.Attrs) == 0 {
				r.Attrs = nil
			}
			c.Resources = append(c.Resources, r)
		case "module":
			if len(blk.Labels) == 0 {
				continue
			}
			m := ModuleCall{Name: blk.Labels[0], Loc: loc(file, blk.DefRange()), Args: map[string]Ref{}}
			for name, a := range blk.Body.Attributes {
				switch name {
				case "source":
					m.Source = stringOrText(a.Expr, src)
				case "version":
					m.Version = stringOrText(a.Expr, src)
				case "count", "for_each":
					m.Indexed = true
				case "providers", "depends_on":
				default:
					m.Args[name] = ref(a.Expr, src)
				}
			}
			if isLocalSource(m.Source) {
				modAbs := filepath.Clean(filepath.Join(dirAbs, filepath.FromSlash(m.Source)))
				m.LocalDir = b.rel(modAbs)
				if fileExists(modAbs) {
					b.module(modAbs)
				} else {
					b.note("%s: module %q source %q not found", b.rel(dirAbs), m.Name, m.Source)
				}
			}
			if len(m.Args) == 0 {
				m.Args = nil
			}
			c.Modules = append(c.Modules, m)
		}
	}
}

func (b *builder) terragrunt(abs string) *Terragrunt {
	body, src, ok := b.parseFile(abs)
	if !ok {
		return nil
	}
	tg := &Terragrunt{File: b.rel(abs)}
	for name, a := range body.Attributes {
		if name == "inputs" {
			tg.Inputs = objectRefs(a.Expr, src)
		}
	}
	for _, blk := range body.Blocks {
		switch blk.Type {
		case "terraform":
			if a, ok := blk.Body.Attributes["source"]; ok {
				tg.Source = stringOrText(a.Expr, src)
			}
		case "include":
			if a, ok := blk.Body.Attributes["path"]; ok {
				tg.Includes = append(tg.Includes, text(a.Expr, src))
			}
		case "dependency":
			if len(blk.Labels) == 0 {
				continue
			}
			if a, ok := blk.Body.Attributes["config_path"]; ok {
				tg.Dependencies = append(tg.Dependencies, stringOrText(a.Expr, src))
			}
			if tg.MockOutputs == nil {
				tg.MockOutputs = map[string]bool{}
			}
			_, hasMock := blk.Body.Attributes["mock_outputs"]
			tg.MockOutputs[blk.Labels[0]] = hasMock
		case "dependencies":
			if a, ok := blk.Body.Attributes["paths"]; ok {
				if tup, ok := a.Expr.(*hclsyntax.TupleConsExpr); ok {
					for _, e := range tup.Exprs {
						tg.Dependencies = append(tg.Dependencies, stringOrText(e, src))
					}
				}
			}
		case "locals":
			if tg.Locals == nil {
				tg.Locals = map[string]Ref{}
			}
			for name, a := range blk.Body.Attributes {
				tg.Locals[name] = ref(a.Expr, src)
			}
		case "remote_state":
			tg.RemoteState = true
		}
	}
	return tg
}

// varFiles collects tfvars files in a unit dir (auto-loaded and explicit) plus
// any extra var files the inventory lists for the unit.
func (b *builder) varFiles(dirAbs string, extra []string) []VarFile {
	var out []VarFile
	seen := map[string]bool{}
	add := func(abs string, auto, loaded bool) {
		abs = filepath.Clean(abs)
		if seen[abs] || !fileExists(abs) {
			return
		}
		seen[abs] = true
		body, src, ok := b.parseFile(abs)
		if !ok {
			return
		}
		vf := VarFile{File: b.rel(abs), Auto: auto, Loaded: loaded, Values: map[string]Ref{}}
		for name, a := range body.Attributes {
			vf.Values[name] = ref(a.Expr, src)
		}
		out = append(out, vf)
	}
	// Explicit -var-files first so they are marked loaded, then the directory
	// scan picks up auto-loaded files and unreferenced ones (kept for context).
	for _, x := range extra {
		p := x
		if !filepath.IsAbs(p) {
			p = filepath.Join(dirAbs, filepath.FromSlash(x))
		}
		add(p, false, true)
	}
	entries, _ := os.ReadDir(dirAbs)
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".tfvars") {
			continue
		}
		auto := n == "terraform.tfvars" || strings.HasSuffix(n, ".auto.tfvars")
		add(filepath.Join(dirAbs, n), auto, auto)
	}
	// Order: explicit -var-files (in the order given), then the directory scan.
	// Precedence is computed in trace.go (effectiveVarFiles).
	return out
}

// --- expression helpers ---

const maxText = 160

func text(e hclsyntax.Expression, src []byte) string {
	r := e.Range()
	if r.Start.Byte < 0 || r.End.Byte > len(src) || r.Start.Byte > r.End.Byte {
		return ""
	}
	s := strings.TrimSpace(string(src[r.Start.Byte:r.End.Byte]))
	if len(s) > maxText {
		s = s[:maxText] + "…"
	}
	return s
}

func ref(e hclsyntax.Expression, src []byte) Ref {
	p, name := hclsrc.ClassifyExpr(e)
	r := Ref{Prov: string(p), Ref: name, Loc: loc(e.Range().Filename, e.Range())}
	if p == hclsrc.ProvLiteral || p == hclsrc.ProvExpression {
		r.Text = text(e, src)
	}
	return r
}

func objectRefs(e hclsyntax.Expression, src []byte) map[string]Ref {
	obj, ok := e.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return nil
	}
	out := map[string]Ref{}
	for _, it := range obj.Items {
		key := hcl.ExprAsKeyword(it.KeyExpr)
		if key == "" {
			if v, diags := it.KeyExpr.Value(nil); !diags.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type().FriendlyName() == "string" {
				key = v.AsString()
			}
		}
		if key != "" {
			out[key] = ref(it.ValueExpr, src)
		}
	}
	return out
}

// stringOrText returns a string literal's value, or the expression's source
// text when it is not a plain string.
func stringOrText(e hclsyntax.Expression, src []byte) string {
	if v, diags := e.Value(nil); !diags.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type().FriendlyName() == "string" {
		return v.AsString()
	}
	return text(e, src)
}

func boolLiteral(e hclsyntax.Expression) bool {
	v, diags := e.Value(nil)
	return !diags.HasErrors() && v.IsKnown() && !v.IsNull() && v.Type().FriendlyName() == "bool" && v.True()
}

// providerVersion extracts the version constraint from a required_providers
// entry (object form or legacy string form). "" means unpinned.
func providerVersion(e hclsyntax.Expression, src []byte) string {
	if obj, ok := e.(*hclsyntax.ObjectConsExpr); ok {
		for _, it := range obj.Items {
			if hcl.ExprAsKeyword(it.KeyExpr) == "version" {
				return stringOrText(it.ValueExpr, src)
			}
		}
		return ""
	}
	return stringOrText(e, src)
}

func loc(file string, r hcl.Range) Loc { return Loc{File: file, Line: r.Start.Line} }

func isLocalSource(s string) bool {
	return strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../")
}

func hasTF(dir string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".tf") || strings.HasSuffix(e.Name(), ".tofu")) {
			return true
		}
	}
	return false
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
