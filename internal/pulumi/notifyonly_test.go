package pulumi

import (
	"os"
	"strings"
	"testing"
)

// TestNotifyOnlyInvariant mirrors the engine's guardrail for Pulumi: this
// package must never invoke a mutating pulumi operation. It scans the package's
// own non-test source for forbidden command tokens.
func TestNotifyOnlyInvariant(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	// Command args we must never pass to pulumi. (preview/stack/about are read-only.)
	forbidden := []string{`"up"`, `"destroy"`, `"import"`, `"refresh"`, `"cancel"`, `"state"`}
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
		t.Fatal("scanned no pulumi source files")
	}
}
