package repograph

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"driftguard/internal/inventory"
)

// Select returns the units matched by s, in graph (dependency) order.
func (g *Graph) Select(s inventory.Selector) []Unit {
	var out []Unit
	for _, u := range g.Units {
		iu := inventory.Unit{Dir: u.Dir, Env: u.Env, Component: u.Component}
		if s.Match(iu) {
			out = append(out, u)
		}
	}
	return out
}

// RenderTree writes a compact, human-readable outline grouped by environment:
//
//	prod
//	  network/vpc   [s3]  module: modules/vpc  deps: live/prod/iam
func RenderTree(w io.Writer, g *Graph, units []Unit) error {
	fmt.Fprintf(w, "tool: %s   units: %d   envs: %s   local modules: %d\n",
		g.Tool, len(units), orDash(strings.Join(g.Envs, ", ")), len(g.Modules))
	byEnv := map[string][]Unit{}
	var envs []string
	for _, u := range units {
		e := u.Env
		if e == "" {
			e = "(no env)"
		}
		if _, ok := byEnv[e]; !ok {
			envs = append(envs, e)
		}
		byEnv[e] = append(byEnv[e], u)
	}
	sort.Strings(envs)
	for _, e := range envs {
		fmt.Fprintln(w, e)
		for _, u := range byEnv[e] {
			name := u.Component
			if u.Region != "" {
				name = u.Region + "/" + name
			}
			var tags []string
			if u.Backend != "" {
				tags = append(tags, "["+u.Backend+"]")
			}
			if src := unitSource(u); src != "" {
				tags = append(tags, "module: "+src)
			}
			if n := resourceCount(g, u); n > 0 {
				tags = append(tags, fmt.Sprintf("resources: %d", n))
			}
			if len(u.DependsOn) > 0 {
				tags = append(tags, "deps: "+strings.Join(u.DependsOn, ","))
			}
			fmt.Fprintf(w, "  %-32s %s\n", name, strings.Join(tags, "  "))
		}
	}
	for _, n := range g.Notes {
		fmt.Fprintf(w, "note: %s\n", n)
	}
	return nil
}

// RenderMermaid writes a Mermaid flowchart: units grouped by env, dependency
// edges between units, and edges from units to the local modules they use.
func RenderMermaid(w io.Writer, g *Graph, units []Unit) error {
	fmt.Fprintln(w, "flowchart LR")
	id := func(s string) string {
		r := strings.NewReplacer("/", "_", ".", "_", "-", "_", " ", "_")
		return "n_" + r.Replace(s)
	}
	byEnv := map[string][]Unit{}
	for _, u := range units {
		byEnv[u.Env] = append(byEnv[u.Env], u)
	}
	var envs []string
	for e := range byEnv {
		envs = append(envs, e)
	}
	sort.Strings(envs)
	for _, e := range envs {
		label := e
		if label == "" {
			label = "no-env"
		}
		fmt.Fprintf(w, "  subgraph %s[%q]\n", id("env_"+label), label)
		for _, u := range byEnv[e] {
			fmt.Fprintf(w, "    %s[%q]\n", id(u.Dir), u.Component)
		}
		fmt.Fprintln(w, "  end")
	}
	mods := map[string]bool{}
	for _, u := range units {
		for _, d := range u.DependsOn {
			fmt.Fprintf(w, "  %s --> %s\n", id(u.Dir), id(d))
		}
		for _, m := range localModules(g, u) {
			mods[m] = true
			fmt.Fprintf(w, "  %s -.-> %s\n", id(u.Dir), id("mod_"+m))
		}
	}
	var ms []string
	for m := range mods {
		ms = append(ms, m)
	}
	sort.Strings(ms)
	for _, m := range ms {
		fmt.Fprintf(w, "  %s[(%q)]\n", id("mod_"+m), m)
	}
	return nil
}

func unitSource(u Unit) string {
	if u.TG != nil && u.TG.Source != "" {
		if u.ModuleDir != "" {
			return u.ModuleDir
		}
		return u.TG.Source
	}
	return ""
}

func localModules(g *Graph, u Unit) []string {
	var out []string
	if u.ModuleDir != "" {
		out = append(out, u.ModuleDir)
	}
	if u.Config != nil {
		for _, m := range u.Config.Modules {
			if m.LocalDir != "" {
				out = append(out, m.LocalDir)
			}
		}
	}
	return out
}

func resourceCount(g *Graph, u Unit) int {
	n := 0
	if u.Config != nil {
		n += len(u.Config.Resources)
	}
	if u.ModuleDir != "" {
		if c := g.Modules[u.ModuleDir]; c != nil {
			n += len(c.Resources)
		}
	}
	return n
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
