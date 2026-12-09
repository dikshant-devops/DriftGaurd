package resolve

import "driftguard/internal/drift"

// resolveTerragrunt handles Terragrunt units. Auto-codify is intentionally
// conservative in v1: a Terragrunt unit's resources usually live in a REMOTE
// module (terraform.source = git::...), which cannot be edited in the live
// repo. The only safe local edit would be the unit's `inputs`, and only when a
// drifted attribute maps 1:1 to a module input variable — which we cannot
// determine reliably without the module's variable schema. So for v1 we detect
// and emit precise suggestions rather than risk an incorrect edit.
//
// This is a documented limitation, not an oversight: it keeps the notify-only
// guarantee honest for Terragrunt.
func resolveTerragrunt(_ string, findings []drift.Finding) []Resolution {
	out := make([]Resolution, 0, len(findings))
	for _, f := range findings {
		switch f.Kind {
		case drift.KindReplace, drift.KindDeletedInCloud:
			out = append(out, needsHuman(f,
				"Terragrunt unit; high-risk change. Review and, if intended, adjust the module inputs or apply manually"))
		default:
			out = append(out, suggest(f,
				"Terragrunt unit: resource lives in the referenced module. To accept this drift, set the corresponding value in this unit's `inputs` (terragrunt.hcl), then re-run detect"))
		}
	}
	return out
}
