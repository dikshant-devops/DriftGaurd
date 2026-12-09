package llm

import (
	"strings"
	"testing"

	"driftguard/internal/drift"
)

// TestBuildRequestNoSecretInEgressPayload is the end-to-end guard: it asserts
// that no secret — nested, before-only, or embedded in a diagnostic — appears
// in the exact bytes BuildRequest produces for transmission to a provider. It
// deliberately leaves the top-level Sensitive map empty so the nested/before
// sensitivity trees are what must protect the values.
func TestBuildRequestNoSecretInEgressPayload(t *testing.T) {
	f := drift.Finding{
		Address:  "aws_db_instance.main",
		Type:     "aws_db_instance",
		Kind:     drift.KindUpdate,
		Severity: drift.SevMedium,
		Before: map[string]any{
			"password": "OLD-TOP-SECRET",
			"tags":     map[string]any{"api_key": "OLD-NESTED-SECRET"},
		},
		After: map[string]any{
			"password": "NEW-TOP-SECRET",
			"tags":     map[string]any{"api_key": "NEW-NESTED-SECRET"},
		},
		Sensitive: map[string]bool{},
		SensitiveBefore: map[string]any{
			"password": true,
			"tags":     map[string]any{"api_key": true},
		},
		SensitiveAfter: map[string]any{
			"password": true,
			"tags":     map[string]any{"api_key": true},
		},
	}
	diags := []string{"attribute password = leaked-secret-in-diagnostic-9f8e7d6c5b4a set incorrectly"}

	req := BuildRequest(f, diags)
	payload := req.System + "\n" + req.Prompt

	secrets := []string{
		"OLD-TOP-SECRET", "NEW-TOP-SECRET",
		"OLD-NESTED-SECRET", "NEW-NESTED-SECRET",
		"leaked-secret-in-diagnostic",
	}
	for _, s := range secrets {
		if strings.Contains(payload, s) {
			t.Errorf("egress payload leaked secret %q:\n%s", s, payload)
		}
	}
	// Sanity: benign structural context is still present.
	if !strings.Contains(payload, "aws_db_instance.main") {
		t.Errorf("expected the (non-secret) address in the payload:\n%s", payload)
	}
}
