// Package drift turns Terraform plan JSON into a classified list of findings
// and orchestrates read-only detection through an engine.Runner.
package drift

import (
	"context"
	"encoding/json"
	"fmt"

	tfjson "github.com/hashicorp/terraform-json"

	"driftguard/internal/engine"
	"driftguard/internal/tferr"
)

// Severity ranks a finding for triage.
type Severity string

const (
	SevLow    Severity = "low"
	SevMedium Severity = "medium"
	SevHigh   Severity = "high"
)

// Kind categorizes what happened to a resource.
type Kind string

const (
	KindUpdate         Kind = "managed-changed"  // in-place attribute change
	KindReplace        Kind = "replaced"         // destroy+recreate (immutable field)
	KindCreate         Kind = "create"           // config would create / unmanaged
	KindDelete         Kind = "delete"           // config/state would delete
	KindDeletedInCloud Kind = "deleted-in-cloud" // resource vanished out-of-band
	KindNoOp           Kind = "no-op"
)

// Finding is one drifted (or would-change) resource.
type Finding struct {
	Unit     string   `json:"unit"`
	Address  string   `json:"address"`
	Type     string   `json:"type"`
	Name     string   `json:"name"`
	Module   string   `json:"module,omitempty"`
	Provider string   `json:"provider,omitempty"`
	Kind     Kind     `json:"kind"`
	Severity Severity `json:"severity"`
	Actions  []string `json:"actions"`
	IsDrift  bool     `json:"is_drift"`         // from resource_drift (out-of-band) vs plan
	Status   string   `json:"status,omitempty"` // baseline classification (new/known/acked/ignored); set by the CLI, empty when no baseline was consulted

	// Analysis data (not serialized in the compact report).
	Before          map[string]any  `json:"-"`
	After           map[string]any  `json:"-"`
	Sensitive       map[string]bool `json:"-"` // top-level after_sensitive (codify predicate)
	SensitiveBefore any             `json:"-"` // raw before_sensitive tree (nested masking)
	SensitiveAfter  any             `json:"-"` // raw after_sensitive tree (nested masking)
	Unknown         map[string]bool `json:"-"`
	Replace         []string        `json:"replace_paths,omitempty"`
}

// Live returns the attribute values as they exist in real infrastructure, which
// is what codify must write into code so a later plan shows no changes.
//
//   - Out-of-band drift (IsDrift: resource_drift / refresh-only): Before is the
//     last recorded state and After is the freshly read live value -> After.
//   - A normal plan (refresh on): Before is the prior state refreshed from the
//     provider (live) and After is what the configuration wants -> Before.
//
// Writing After for a normal-plan finding would just rewrite the code to the
// value it already has.
func (f Finding) Live() map[string]any {
	if f.IsDrift {
		return f.After
	}
	return f.Before
}

// Desired returns the values the code currently expresses — the counterpart of
// Live. For out-of-band drift the code still matches the recorded state.
func (f Finding) Desired() map[string]any {
	if f.IsDrift {
		return f.Before
	}
	return f.After
}

// SensitiveKey reports whether attribute k carries any Terraform-flagged
// sensitive data — top-level OR nested, in either the before or after state.
// Reporting and redaction consult it so a nested/before-only secret is never
// printed or transmitted, closing the gap left by the top-level Sensitive map.
func (f Finding) SensitiveKey(k string) bool {
	if f.Sensitive[k] {
		return true
	}
	return sensitiveTreeMarks(sensitiveSubtree(f.SensitiveAfter, k)) ||
		sensitiveTreeMarks(sensitiveSubtree(f.SensitiveBefore, k))
}

// sensitiveSubtree returns the sensitivity sub-structure for key k. A tree of
// exactly `true` means the whole object (and thus every key) is sensitive.
func sensitiveSubtree(tree any, k string) any {
	if b, ok := tree.(bool); ok && b {
		return true
	}
	if m, ok := tree.(map[string]any); ok {
		return m[k]
	}
	return nil
}

// sensitiveTreeMarks reports whether a sensitivity subtree flags anything
// sensitive (a bare true, or true anywhere within a nested map/list).
func sensitiveTreeMarks(t any) bool {
	switch v := t.(type) {
	case bool:
		return v
	case map[string]any:
		for _, vv := range v {
			if sensitiveTreeMarks(vv) {
				return true
			}
		}
	case []any:
		for _, vv := range v {
			if sensitiveTreeMarks(vv) {
				return true
			}
		}
	}
	return false
}

// Result is the per-unit detection outcome. Error is set (and Findings empty)
// when detection failed for this unit; a per-unit failure does not abort the
// whole run.
type Result struct {
	Unit     string    `json:"unit"`
	Findings []Finding `json:"findings"`
	HasDrift bool      `json:"has_drift"`
	Error    string    `json:"error,omitempty"`
}

// Detect runs the read-only detection sequence for one unit:
//
//	init -> plan -refresh-only (pure drift) -> plan (config vs reality)
//
// It never applies anything (the Runner has no apply method).
func Detect(ctx context.Context, r engine.Runner, unit string) (Result, error) {
	res := Result{Unit: unit}

	// Plan artifacts go to a temp scratch dir, never the user's module dir.
	sc, err := engine.NewScratch()
	if err != nil {
		return res, fmt.Errorf("scratch dir for %s: %w", unit, err)
	}
	defer sc.Cleanup()

	if err := r.Init(ctx); err != nil {
		return res, annotate("preflight (init)", unit, err)
	}

	ro, err := r.Plan(ctx, engine.PlanOpts{RefreshOnly: true, Out: sc.Path("refresh.tfplan")})
	if err != nil {
		return res, annotate("refresh-only plan", unit, err)
	}
	if ro.HasChanges {
		p, err := r.Show(ctx, ro.PlanPath)
		if err != nil {
			return res, fmt.Errorf("show refresh plan %s: %w", unit, err)
		}
		res.Findings = append(res.Findings, classify(unit, p.ResourceDrift, true)...)
	}

	np, err := r.Plan(ctx, engine.PlanOpts{Out: sc.Path("plan.tfplan")})
	if err != nil {
		return res, annotate("plan", unit, err)
	}
	if np.HasChanges {
		p, err := r.Show(ctx, np.PlanPath)
		if err != nil {
			return res, fmt.Errorf("show plan %s: %w", unit, err)
		}
		res.Findings = append(res.Findings, classify(unit, p.ResourceChanges, false)...)
	}

	res.Findings = dedup(res.Findings)
	res.HasDrift = len(res.Findings) > 0
	return res, nil
}

// annotate wraps a tool error with the unit and, when the failure is a
// recognized class (auth/backend/lock/network), an actionable hint.
func annotate(stage, unit string, err error) error {
	if hint := tferr.Hint(err); hint != "" {
		return fmt.Errorf("%s %s: %s: %w", stage, unit, hint, err)
	}
	return fmt.Errorf("%s %s: %w", stage, unit, err)
}

// Classify is the exported classifier used by the loop for re-detection after
// codify (isDrift=false: config-vs-reality changes from a normal plan).
func Classify(unit string, changes []*tfjson.ResourceChange, isDrift bool) []Finding {
	return classify(unit, changes, isDrift)
}

// classify converts resource changes into findings, dropping no-ops.
func classify(unit string, changes []*tfjson.ResourceChange, isDrift bool) []Finding {
	var out []Finding
	for _, rc := range changes {
		if rc == nil || rc.Change == nil {
			continue
		}
		kind, sev := classifyActions(rc.Change.Actions, isDrift)
		if kind == KindNoOp {
			continue
		}
		out = append(out, Finding{
			Unit:            unit,
			Address:         rc.Address,
			Type:            rc.Type,
			Name:            rc.Name,
			Module:          rc.ModuleAddress,
			Provider:        rc.ProviderName,
			Kind:            kind,
			Severity:        sev,
			Actions:         actionStrings(rc.Change.Actions),
			IsDrift:         isDrift,
			Before:          asMap(rc.Change.Before),
			After:           asMap(rc.Change.After),
			Sensitive:       asBoolMap(rc.Change.AfterSensitive),
			SensitiveBefore: rc.Change.BeforeSensitive,
			SensitiveAfter:  rc.Change.AfterSensitive,
			Unknown:         asBoolMap(rc.Change.AfterUnknown),
			Replace:         replacePaths(rc.Change.ReplacePaths),
		})
	}
	return out
}

func classifyActions(a tfjson.Actions, isDrift bool) (Kind, Severity) {
	switch {
	case a.Replace():
		return KindReplace, SevHigh
	case a.Delete():
		if isDrift {
			return KindDeletedInCloud, SevHigh
		}
		return KindDelete, SevHigh
	case a.Create():
		return KindCreate, SevLow
	case a.Update():
		return KindUpdate, SevMedium
	default:
		return KindNoOp, SevLow
	}
}

// dedup collapses duplicate addresses (a resource can appear in both the
// refresh-only drift set and the normal plan). Higher severity wins; ties
// prefer the out-of-band drift entry.
func dedup(in []Finding) []Finding {
	rank := map[Severity]int{SevLow: 0, SevMedium: 1, SevHigh: 2}
	best := map[string]Finding{}
	order := []string{}
	for _, f := range in {
		cur, ok := best[f.Address]
		if !ok {
			best[f.Address] = f
			order = append(order, f.Address)
			continue
		}
		if rank[f.Severity] > rank[cur.Severity] || (rank[f.Severity] == rank[cur.Severity] && f.IsDrift && !cur.IsDrift) {
			best[f.Address] = f
		}
	}
	out := make([]Finding, 0, len(order))
	for _, addr := range order {
		out = append(out, best[addr])
	}
	return out
}

func actionStrings(a tfjson.Actions) []string {
	out := make([]string, 0, len(a))
	for _, act := range a {
		out = append(out, string(act))
	}
	return out
}

func asMap(v interface{}) map[string]any {
	if m, ok := v.(map[string]interface{}); ok {
		return m
	}
	return nil
}

func asBoolMap(v interface{}) map[string]bool {
	m, ok := v.(map[string]interface{})
	if !ok {
		return nil
	}
	out := map[string]bool{}
	for k, val := range m {
		if b, ok := val.(bool); ok && b {
			out[k] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// replacePaths renders the (nested) replace path list into readable strings.
func replacePaths(v interface{}) []string {
	arr, ok := v.([]interface{})
	if !ok || len(arr) == 0 {
		return nil
	}
	var out []string
	for _, p := range arr {
		if b, err := json.Marshal(p); err == nil {
			out = append(out, string(b))
		}
	}
	return out
}
