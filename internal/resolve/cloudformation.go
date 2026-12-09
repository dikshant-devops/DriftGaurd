package resolve

import "driftguard/internal/drift"

// resolveCloudFormation handles CloudFormation units. CloudFormation drift is
// discovered via the AWS API and the desired state lives in a template that is
// often generated or shared; DriftGuard does not auto-edit CFN templates in v1
// (mirroring the conservative Terragrunt stance). It emits precise suggestions
// so the engineer can reconcile the template or import the change deliberately.
func resolveCloudFormation(_ string, findings []drift.Finding) []Resolution {
	out := make([]Resolution, 0, len(findings))
	for _, f := range findings {
		switch f.Kind {
		case drift.KindDeletedInCloud, drift.KindReplace:
			out = append(out, needsHuman(f,
				"CloudFormation resource deleted/replaced out-of-band; decide whether to recreate via the stack or remove it from the template"))
		default:
			out = append(out, suggest(f,
				"CloudFormation drift: update the template property to the observed value and deploy through your normal change-set process (DriftGuard does not auto-edit CFN templates in v1)"))
		}
	}
	return out
}
