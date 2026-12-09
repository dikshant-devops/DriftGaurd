package engine

import (
	"os"
	"strings"
	"testing"
)

// TestNotifyOnlyInvariant is the guardrail for DriftGuard's core promise: the
// engine must never invoke a mutating IaC operation. It scans the engine's own
// (non-test) source and fails if any apply/destroy usage appears. Combined with
// the Runner interface exposing no Apply/Destroy method, this makes
// notify-only a structurally enforced, test-verified property.
func TestNotifyOnlyInvariant(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{
		".Apply(", ".Destroy(", ".ApplyJSON(",
		`"apply"`, `"destroy"`,
		"tfexec.ApplyOption", "DestroyOption",
	}
	scanned := 0
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		data, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		body := string(data)
		for _, f := range forbidden {
			if strings.Contains(body, f) {
				t.Errorf("notify-only invariant violated: %s contains %q", n, f)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("scanned no engine source files")
	}
}
