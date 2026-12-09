// Package verify checks that locally-generated changes are well-formed and
// that the normal plan has converged to a no-op. It runs fmt + validate + plan
// via an engine.Runner; it never applies anything.
package verify

import (
	"context"

	"driftguard/internal/engine"
)

// Report captures the verification outcome.
type Report struct {
	FmtChanged  []string // files still needing formatting after fmt-write
	Valid       bool     // validate reported no errors
	Diagnostics []string // validate error summaries
	PlanClean   bool     // normal plan is a no-op (config matches reality)
}

// Converged reports whether the working tree is valid and the plan is a no-op,
// i.e. codified changes fully reconcile config with observed reality.
func (r Report) Converged() bool { return r.Valid && r.PlanClean }

// Verify formats the working dir, validates it, and runs a normal plan to test
// convergence.
func Verify(ctx context.Context, r engine.Runner) (Report, error) {
	var rep Report

	// Format in place, then confirm nothing remains unformatted.
	if _, err := r.Fmt(ctx, false); err != nil {
		return rep, err
	}
	changed, err := r.Fmt(ctx, true)
	if err != nil {
		return rep, err
	}
	rep.FmtChanged = changed

	v, err := r.Validate(ctx)
	if err != nil {
		return rep, err
	}
	if v != nil {
		rep.Valid = v.Valid
		for _, d := range v.Diagnostics {
			if d.Severity == "error" {
				rep.Diagnostics = append(rep.Diagnostics, d.Summary+": "+d.Detail)
			}
		}
	}
	if !rep.Valid {
		// Don't bother planning invalid config.
		return rep, nil
	}

	// Plan artifact goes to a temp scratch dir, never the user's module dir.
	sc, err := engine.NewScratch()
	if err != nil {
		return rep, err
	}
	defer sc.Cleanup()

	pr, err := r.Plan(ctx, engine.PlanOpts{Out: sc.Path("verify.tfplan")})
	if err != nil {
		return rep, err
	}
	rep.PlanClean = !pr.HasChanges
	return rep, nil
}
