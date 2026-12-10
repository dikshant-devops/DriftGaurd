// Package loop runs the self-correcting resolution loop:
//
//	(codify local edits) -> (fmt+validate+plan) -> converged? -> else retry
//
// Convergence is the NORMAL plan becoming a no-op (config matches observed
// reality). The refresh-only drift intentionally persists until the user
// applies — DriftGuard never applies. Guardrails prevent infinite loops:
// a max-attempts cap, no-progress detection, and immediate escalation of
// non-retryable errors (auth, state lock, permissions).
package loop

import (
	"context"
	"sort"
	"strings"

	"driftguard/internal/backup"
	"driftguard/internal/drift"
	"driftguard/internal/engine"
	"driftguard/internal/resolve"
	"driftguard/internal/tferr"
	"driftguard/internal/verify"
)

// Options tunes the loop.
type Options struct {
	MaxAttempts int         // default 3
	UseLLM      bool        // whether to consult the Assist on non-convergence
	Backup      *backup.Set // when non-nil, snapshot files before editing (for revert)
	// Resolve, when set, replaces the default per-unit codifier (e.g. the
	// graph-aware resolver that edits tfvars / module args / Terragrunt inputs).
	Resolve func(findings []drift.Finding) []resolve.Resolution
}

// Assist is the optional LLM escalation hook (Phase 4). It attempts to repair
// the working tree and reports whether it applied a change.
type Assist interface {
	Assist(ctx context.Context, unitDir string, findings []drift.Finding, diagnostics []string) (applied bool, err error)
}

// Outcome summarizes a unit's loop run.
type Outcome struct {
	Unit        string               `json:"unit"`
	Attempts    int                  `json:"attempts"`
	Converged   bool                 `json:"converged"`
	Escalated   bool                 `json:"escalated"`
	Reason      string               `json:"reason,omitempty"`
	Resolutions []resolve.Resolution `json:"resolutions"`
	Diagnostics []string             `json:"diagnostics,omitempty"`
	Preview     bool                 `json:"preview,omitempty"` // edits computed but not written
}

// Run executes the loop for one unit. initial is the drift found by the caller
// (drift.Detect), which includes out-of-band drift to be codified.
func Run(ctx context.Context, r engine.Runner, tool, unitDir, unit string, initial []drift.Finding, opts Options, assist Assist) (Outcome, error) {
	max := opts.MaxAttempts
	if max <= 0 {
		max = 3
	}
	out := Outcome{Unit: unit}
	findings := initial
	var lastSig string

	for attempt := 1; attempt <= max; attempt++ {
		out.Attempts = attempt

		if len(findings) == 0 {
			out.Converged = true
			return out, nil
		}

		sig := signature(findings)
		if attempt > 1 && sig == lastSig {
			out.Escalated = true
			out.Reason = "no progress between attempts; stopping to avoid an infinite loop"
			return out, nil
		}
		lastSig = sig

		var res []resolve.Resolution
		if opts.Resolve != nil {
			res = opts.Resolve(findings)
		} else {
			res = resolve.ResolveUnitOpts(tool, unitDir, findings, opts.Backup)
		}
		out.Resolutions = append(out.Resolutions, res...)

		if !resolve.AnyCodified(res) {
			if applied := tryAssist(ctx, opts, assist, unitDir, findings, out.Diagnostics); !applied {
				out.Escalated = true
				out.Reason = "no auto-codifiable changes; review the suggested patches"
				return out, nil
			}
		}

		rep, err := verify.Verify(ctx, r)
		if err != nil {
			if tferr.ShouldEscalate(err) {
				out.Escalated = true
				out.Reason = "non-retryable error (" + string(tferr.Classify(err)) + "): " + err.Error()
				return out, nil
			}
			return out, err
		}
		out.Diagnostics = rep.Diagnostics
		if len(rep.FmtChanged) > 0 {
			out.Diagnostics = append(out.Diagnostics,
				"formatting still pending after fmt: "+strings.Join(rep.FmtChanged, ", "))
		}

		if rep.Converged() {
			out.Converged = true
			return out, nil
		}

		if !rep.Valid {
			// Codify produced invalid config; only the LLM can suggest a repair.
			_ = tryAssist(ctx, opts, assist, unitDir, findings, rep.Diagnostics)
		}

		next, err := remaining(ctx, r, unit)
		if err != nil {
			if tferr.ShouldEscalate(err) {
				out.Escalated = true
				out.Reason = "non-retryable error (" + string(tferr.Classify(err)) + "): " + err.Error()
				return out, nil
			}
			return out, err
		}
		findings = next
	}

	out.Escalated = true
	if out.Reason == "" {
		out.Reason = "reached max attempts without convergence"
	}
	return out, nil
}

func tryAssist(ctx context.Context, opts Options, assist Assist, unitDir string, findings []drift.Finding, diags []string) bool {
	if !opts.UseLLM || assist == nil {
		return false
	}
	applied, err := assist.Assist(ctx, unitDir, findings, diags)
	return err == nil && applied
}

// remaining re-plans the unit and classifies any residual changes.
func remaining(ctx context.Context, r engine.Runner, unit string) ([]drift.Finding, error) {
	sc, err := engine.NewScratch()
	if err != nil {
		return nil, err
	}
	defer sc.Cleanup()

	pr, err := r.Plan(ctx, engine.PlanOpts{Out: sc.Path("remain.tfplan")})
	if err != nil {
		return nil, err
	}
	if !pr.HasChanges {
		return nil, nil
	}
	p, err := r.Show(ctx, pr.PlanPath)
	if err != nil {
		return nil, err
	}
	return drift.Classify(unit, p.ResourceChanges, false), nil
}

func signature(fs []drift.Finding) string {
	parts := make([]string, 0, len(fs))
	for _, f := range fs {
		parts = append(parts, f.Address+"="+string(f.Kind))
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}
