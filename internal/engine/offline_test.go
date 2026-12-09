package engine

import (
	"context"
	"strings"
	"testing"
)

// TestOfflineRefusesRealRunner is a guardrail test: in offline mode DriftGuard
// must never construct a real cloud runner, so builds/tests can never reach a
// provider or read local credentials.
func TestOfflineRefusesRealRunner(t *testing.T) {
	t.Setenv("DRIFTGUARD_OFFLINE", "1")
	if !Offline() {
		t.Fatal("Offline() should be true when DRIFTGUARD_OFFLINE is set")
	}
	for _, tool := range []string{"terraform", "terragrunt", "mixed"} {
		if _, err := NewRunner(context.Background(), tool, ".", RunnerOpts{}); err == nil {
			t.Errorf("NewRunner(%q) should refuse in offline mode", tool)
		} else if !strings.Contains(err.Error(), "OFFLINE") {
			t.Errorf("NewRunner(%q) error = %q, want offline refusal", tool, err)
		}
	}
}
