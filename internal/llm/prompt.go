package llm

import (
	"encoding/json"
	"fmt"
	"strings"

	"driftguard/internal/drift"
	"driftguard/internal/redact"
)

const systemPrompt = `You are an infrastructure-as-code assistant embedded in DriftGuard, a notify-only drift tool.
You will be given a Terraform/Terragrunt drift finding that DriftGuard could NOT safely auto-codify.
Diagnose why the drift exists and suggest a concrete, minimal change (module input, variable, or resource
argument) the engineer should make. You never apply changes; you only advise.
Respond with ONLY a JSON object matching this schema (no prose, no code fences):
{"diagnosis": string, "suggested_patch": string, "confidence": number between 0 and 1, "needs_human": boolean}`

// BuildRequest turns a finding (plus any validation diagnostics) into a prompt.
// The finding is redacted before inclusion so no secret leaves the machine.
func BuildRequest(f drift.Finding, diagnostics []string) Request {
	safe := redact.Finding(f)

	// Address and replace paths are pass-throughs (not covered by redact.Finding,
	// which only scrubs before/after); a for_each key could embed a secret, so
	// scrub them too before egress.
	ctx := map[string]any{
		"address":  redact.String(safe.Address),
		"type":     safe.Type,
		"kind":     string(safe.Kind),
		"severity": string(safe.Severity),
		"actions":  safe.Actions,
		"before":   safe.Before,
		"after":    safe.After,
	}
	if len(safe.Replace) > 0 {
		ctx["replace_paths"] = redact.Strings(safe.Replace)
	}
	blob, _ := json.MarshalIndent(ctx, "", "  ")

	var b strings.Builder
	fmt.Fprintf(&b, "Drift finding:\n%s\n", string(blob))
	if len(diagnostics) > 0 {
		// Validate/plan diagnostics can echo attribute values verbatim, so they
		// must be scrubbed before being sent to a third-party provider.
		fmt.Fprintf(&b, "\nTerraform validation errors after an attempted fix:\n- %s\n", strings.Join(redact.Strings(diagnostics), "\n- "))
	}
	b.WriteString("\nWhy can this not be trivially codified, and what should the engineer change?")

	return Request{System: systemPrompt, Prompt: b.String()}
}
