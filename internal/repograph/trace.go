package repograph

import (
	"fmt"
	"sort"
	"strings"
)

// Hop kinds in a provenance chain.
const (
	HopResourceAttr    = "resource-attr"    // attribute in the resource block
	HopLocal           = "local"            // locals { name = ... }
	HopVariable        = "variable"         // variable "name" (passes through)
	HopVariableDefault = "variable-default" // variable "name" { default = ... }
	HopTFVars          = "tfvars"           // name = ... in a loaded .tfvars file
	HopModuleArg       = "module-arg"       // module "m" { name = ... } at the call site
	HopTGInput         = "tg-input"         // inputs = { name = ... } in terragrunt.hcl
	HopTGLocal         = "tg-local"         // locals { name = ... } in terragrunt.hcl
)

// Hop is one step in a value's provenance chain, from the resource attribute
// outward to where the value is actually written.
type Hop struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`                // attribute / variable / local / input name
	Owner     string `json:"owner,omitempty"`     // resource address, module call name, or var file
	Ref       Ref    `json:"ref"`                 // how the value is written at this hop
	Consumers int    `json:"consumers"`           // places that read this value within one instance
	Instances int    `json:"instances,omitempty"` // >1 when this hop is in module code instantiated that many times
	Note      string `json:"note,omitempty"`
}

// Trace is the provenance of one resource attribute.
type Trace struct {
	Hops []Hop `json:"hops"`
	// Target is the hop holding the literal that defines the value. It is set
	// only when the chain ends in a literal AND every hop has a single consumer,
	// so editing Target changes this value and nothing else.
	Target *Hop   `json:"target,omitempty"`
	Reason string `json:"reason,omitempty"` // why there is no Target
}

// frame is one module level while walking a value outward.
type frame struct {
	cfg  *Config
	call *ModuleCall // call that instantiated cfg (nil at the execution root)
	up   int         // index of the parent frame, -1 at the root
}

// Trace follows unit/address/attr outward to its defining literal.
// address is a Terraform resource address, optionally inside modules
// (module.app.module.db.aws_db_instance.this); instance keys are allowed.
func (g *Graph) Trace(unitDir, address, attr string) Trace {
	u, ok := g.Unit(unitDir)
	if !ok {
		return Trace{Reason: "unit " + unitDir + " is not in the graph (re-run 'driftguard init')"}
	}
	mods, rType, rName, indexed, err := parseAddress(address)
	if err != nil {
		return Trace{Reason: err.Error()}
	}

	// Execution root: the unit's own config (Terraform) or its local module
	// (Terragrunt, where inputs feed the module's variables).
	var rootCfg *Config
	switch {
	case u.TG != nil && u.ModuleDir != "":
		rootCfg = g.Modules[u.ModuleDir]
	case u.TG != nil:
		return Trace{Reason: fmt.Sprintf("terragrunt terraform.source %q is remote; set the value via this unit's inputs", u.TG.Source)}
	default:
		rootCfg = u.Config
	}
	if rootCfg == nil {
		return Trace{Reason: "no parsed configuration for unit " + unitDir}
	}

	frames := []frame{{cfg: rootCfg, up: -1}}
	for _, m := range mods {
		cur := frames[len(frames)-1]
		call := findCall(cur.cfg, m)
		if call == nil {
			return Trace{Reason: fmt.Sprintf("module %q not found in %s", m, cur.cfg.Dir)}
		}
		if call.Indexed {
			return Trace{Reason: fmt.Sprintf("module %q uses count/for_each; per-instance values are not a single source location", m)}
		}
		if call.LocalDir == "" {
			return Trace{Reason: fmt.Sprintf("module %q is remote (%s); its body cannot be edited here", m, call.Source)}
		}
		child := g.Modules[call.LocalDir]
		if child == nil {
			return Trace{Reason: fmt.Sprintf("module %q (%s) was not parsed", m, call.LocalDir)}
		}
		frames = append(frames, frame{cfg: child, call: call, up: len(frames) - 1})
	}

	cur := len(frames) - 1
	res := findResource(frames[cur].cfg, rType, rName)
	if res == nil {
		return Trace{Reason: fmt.Sprintf("resource %s.%s not found in %s", rType, rName, frames[cur].cfg.Dir)}
	}
	if res.Indexed || indexed {
		return Trace{Reason: "resource uses count/for_each; per-instance drift is not a single source location"}
	}
	r, ok := res.Attrs[attr]
	if !ok {
		return Trace{Reason: fmt.Sprintf("attribute %q is not set in source (provider default or computed); add it to %s.%s to pin the live value", attr, rType, rName)}
	}

	// A literal written in a module body is shared by every instantiation of
	// that module, so its fan-out is the number of callers repo-wide.
	inst, note := g.shareFactor(u, frames, cur), ""
	if inst > 1 {
		note = fmt.Sprintf("module body %s is instantiated %d times", frames[cur].cfg.Dir, inst)
	}
	t := Trace{Hops: []Hop{{Kind: HopResourceAttr, Name: attr, Owner: rType + "." + rName, Ref: r, Consumers: 1, Instances: inst, Note: note}}}
	g.follow(&t, u, frames, cur, r)
	return t
}

// follow walks a Ref outward until it reaches a literal or a dead end.
func (g *Graph) follow(t *Trace, u *Unit, frames []frame, fi int, r Ref) {
	for steps := 0; steps < 32; steps++ {
		switch r.Prov {
		case "literal":
			setTarget(t)
			return
		case "expression":
			t.Reason = "value is an expression (" + r.Text + "); refuses to rewrite an abstraction"
			return
		}

		kind, name := splitRef(r.Ref)
		f := frames[fi]
		switch {
		case kind == "local":
			lr, ok := f.cfg.Locals[name]
			if !ok {
				t.Reason = "local." + name + " not found"
				return
			}
			t.Hops = append(t.Hops, Hop{Kind: HopLocal, Name: name, Owner: f.cfg.Dir, Ref: lr, Consumers: countRefs(f.cfg, "local."+name), Instances: g.shareFactor(u, frames, fi)})
			r = lr
		case kind == "var":
			consumers := countRefs(f.cfg, "var."+name)
			v := findVariable(f.cfg, name)
			if f.call != nil {
				// Child module: the value comes from the call site argument.
				arg, ok := f.call.Args[name]
				if !ok {
					if v != nil && v.Default != nil {
						t.Hops = append(t.Hops, Hop{Kind: HopVariableDefault, Name: name, Owner: f.cfg.Dir, Ref: *v.Default, Consumers: consumers, Instances: g.shareFactor(u, frames, fi)})
						t.Reason = "value is the shared module default for var." + name + "; set `" + name + "` on module \"" + f.call.Name + "\" instead of editing the module"
						return
					}
					t.Reason = "var." + name + " is not passed by module \"" + f.call.Name + "\""
					return
				}
				t.Hops = append(t.Hops,
					Hop{Kind: HopVariable, Name: name, Owner: f.cfg.Dir, Ref: r, Consumers: consumers, Instances: g.shareFactor(u, frames, fi)},
					Hop{Kind: HopModuleArg, Name: name, Owner: f.call.Name, Ref: arg, Consumers: 1, Instances: g.shareFactor(u, frames, f.up)})
				fi = f.up
				r = arg
				continue
			}
			// Execution root.
			t.Hops = append(t.Hops, Hop{Kind: HopVariable, Name: name, Owner: f.cfg.Dir, Ref: r, Consumers: consumers})
			if u.TG != nil {
				in, ok := u.TG.Inputs[name]
				if !ok {
					t.Reason = "input `" + name + "` is not set in " + u.TG.File + " (it may come from an include)"
					return
				}
				t.Hops = append(t.Hops, Hop{Kind: HopTGInput, Name: name, Owner: u.TG.File, Ref: in, Consumers: 1})
				g.followTG(t, u, in)
				return
			}
			if vf, vr, ok := effectiveVarFile(u.VarFiles, name); ok {
				t.Hops = append(t.Hops, Hop{Kind: HopTFVars, Name: name, Owner: vf, Ref: vr, Consumers: 1})
				r = vr
				continue
			}
			if v != nil && v.Default != nil {
				t.Hops = append(t.Hops, Hop{Kind: HopVariableDefault, Name: name, Owner: f.cfg.Dir, Ref: *v.Default, Consumers: 1})
				r = *v.Default
				continue
			}
			t.Reason = "var." + name + " has no tfvars value or default in source (set via -var or env?)"
			return
		default:
			t.Reason = "value comes from " + r.Ref + " (computed elsewhere); not a source literal"
			return
		}
	}
	t.Reason = "provenance chain too deep"
}

// followTG resolves a Terragrunt input value (literal, or a terragrunt local).
func (g *Graph) followTG(t *Trace, u *Unit, r Ref) {
	for steps := 0; steps < 8; steps++ {
		switch r.Prov {
		case "literal":
			setTarget(t)
			return
		case "expression":
			t.Reason = "input is an expression (" + r.Text + ")"
			return
		}
		kind, name := splitRef(r.Ref)
		if kind != "local" {
			t.Reason = "input comes from " + r.Ref + "; not a source literal"
			return
		}
		lr, ok := u.TG.Locals[name]
		if !ok {
			t.Reason = "terragrunt local." + name + " is not defined in " + u.TG.File + " (it may come from an include)"
			return
		}
		t.Hops = append(t.Hops, Hop{Kind: HopTGLocal, Name: name, Owner: u.TG.File, Ref: lr, Consumers: countTGLocal(u.TG, "local."+name)})
		r = lr
	}
	t.Reason = "terragrunt provenance chain too deep"
}

// effectiveVarFile returns the loaded var file whose assignment of name wins:
// auto files (terraform.tfvars first, then *.auto.tfvars lexically), then
// explicit -var-files in order — the last definition wins.
func effectiveVarFile(vfs []VarFile, name string) (string, Ref, bool) {
	var autos, explicit []VarFile
	for _, vf := range vfs {
		if !vf.Loaded {
			continue
		}
		if vf.Auto {
			autos = append(autos, vf)
		} else {
			explicit = append(explicit, vf)
		}
	}
	sort.SliceStable(autos, func(i, j int) bool {
		bi, bj := baseName(autos[i].File), baseName(autos[j].File)
		if (bi == "terraform.tfvars") != (bj == "terraform.tfvars") {
			return bi == "terraform.tfvars"
		}
		return bi < bj
	})
	var file string
	var ref Ref
	found := false
	for _, vf := range append(autos, explicit...) {
		if r, ok := vf.Values[name]; ok {
			file, ref, found = vf.File, r, true
		}
	}
	return file, ref, found
}

func baseName(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// countRefs counts how many places in cfg read name (e.g. "var.size"):
// resource attributes, module arguments, locals, and expressions mentioning it.
func countRefs(cfg *Config, name string) int {
	n := 0
	count := func(r Ref) {
		if r.Ref == name || (r.Prov == "expression" && mentions(r.Text, name)) {
			n++
		}
	}
	for _, res := range cfg.Resources {
		for _, r := range res.Attrs {
			count(r)
		}
	}
	for _, m := range cfg.Modules {
		for _, r := range m.Args {
			count(r)
		}
	}
	for _, r := range cfg.Locals {
		count(r)
	}
	return n
}

func countTGLocal(tg *Terragrunt, name string) int {
	n := 0
	for _, r := range tg.Inputs {
		if r.Ref == name || (r.Prov == "expression" && mentions(r.Text, name)) {
			n++
		}
	}
	for _, r := range tg.Locals {
		if r.Ref == name || (r.Prov == "expression" && mentions(r.Text, name)) {
			n++
		}
	}
	return n
}

// mentions reports whether text references name as a whole traversal prefix
// (var.size matches "var.size" and "var.size.x" but not "var.sizes").
func mentions(text, name string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], name)
		if j < 0 {
			return false
		}
		end := i + j + len(name)
		if end == len(text) || !isIdentChar(text[end]) {
			return true
		}
		i = end
	}
}

func isIdentChar(c byte) bool {
	return c == '_' || c == '-' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func splitRef(ref string) (kind, name string) {
	k, n, _ := strings.Cut(ref, ".")
	return k, n
}

// parseAddress splits module.a.module.b.aws_x.y["k"] into ([a b], aws_x, y, indexed).
func parseAddress(addr string) (mods []string, rType, rName string, indexed bool, err error) {
	parts := splitAddress(addr)
	for len(parts) >= 2 && parts[0] == "module" {
		name, idx := stripIndex(parts[1])
		indexed = indexed || idx
		mods = append(mods, name)
		parts = parts[2:]
	}
	if len(parts) >= 1 && parts[0] == "data" {
		return nil, "", "", false, fmt.Errorf("%s is a data source, not a managed resource", addr)
	}
	if len(parts) != 2 {
		return nil, "", "", false, fmt.Errorf("cannot parse resource address %q", addr)
	}
	name, idx := stripIndex(parts[1])
	return mods, parts[0], name, indexed || idx, nil
}

// splitAddress splits on dots outside of [...] index brackets.
func splitAddress(addr string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(addr); i++ {
		switch addr[i] {
		case '[':
			depth++
		case ']':
			depth--
		case '.':
			if depth == 0 {
				parts = append(parts, addr[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, addr[start:])
}

func stripIndex(s string) (string, bool) {
	if i := strings.IndexByte(s, '['); i >= 0 {
		return s[:i], true
	}
	return s, false
}

func findCall(cfg *Config, name string) *ModuleCall {
	for i := range cfg.Modules {
		if cfg.Modules[i].Name == name {
			return &cfg.Modules[i]
		}
	}
	return nil
}

func findResource(cfg *Config, rType, rName string) *Resource {
	for i := range cfg.Resources {
		if cfg.Resources[i].Type == rType && cfg.Resources[i].Name == rName {
			return &cfg.Resources[i]
		}
	}
	return nil
}

func findVariable(cfg *Config, name string) *Variable {
	for i := range cfg.Variables {
		if cfg.Variables[i].Name == name {
			return &cfg.Variables[i]
		}
	}
	return nil
}

// Instances counts how many times the local module at dir is instantiated
// across the repo: Terragrunt units using it as terraform.source plus module
// blocks (in units and in other modules) pointing at it.
func (g *Graph) Instances(dir string) int {
	n := 0
	for _, u := range g.Units {
		if u.ModuleDir == dir {
			n++
		}
		if u.Config != nil {
			for _, m := range u.Config.Modules {
				if m.LocalDir == dir {
					n++
				}
			}
		}
	}
	for d, c := range g.Modules {
		if d == dir || c == nil {
			continue
		}
		for _, m := range c.Modules {
			if m.LocalDir == dir {
				n++
			}
		}
	}
	return n
}

// shareFactor is how many times the code at frame fi is instantiated: 1 for a
// Terraform unit's own root files, otherwise the module's repo-wide callers.
func (g *Graph) shareFactor(u *Unit, frames []frame, fi int) int {
	if fi == 0 && u.ModuleDir == "" {
		return 1
	}
	if n := g.Instances(frames[fi].cfg.Dir); n > 1 {
		return n
	}
	return 1
}

// setTarget accepts the last hop as the codify target only if editing it
// changes this value and nothing else. Walking back from the target, every hop
// must have a single consumer; module instantiation counts only until the
// chain crosses a module argument (each call passes its own argument, so
// hops inside the module are per-instance from there on).
func setTarget(t *Trace) {
	crossedArg := false
	for i := len(t.Hops) - 1; i >= 0; i-- {
		h := t.Hops[i]
		n := h.Consumers
		if !crossedArg && h.Instances > 1 {
			n *= h.Instances
		}
		if n > 1 {
			t.Reason = fmt.Sprintf("%s %q is shared by %d consumers; editing it would change other resources", h.Kind, h.Name, n)
			return
		}
		if h.Kind == HopModuleArg {
			crossedArg = true
		}
	}
	last := t.Hops[len(t.Hops)-1]
	t.Target = &last
}
