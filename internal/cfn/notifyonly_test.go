package cfn

import (
	"os"
	"strings"
	"testing"
)

// TestNotifyOnlyInvariant enforces that this package only ever calls read-only
// CloudFormation APIs. It scans the package's own non-test source for mutating
// command tokens.
func TestNotifyOnlyInvariant(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	// Match the quoted command-arg forms (how a mutating call would actually be
	// written), not bare words — otherwise the package doc comment that states
	// these paths do NOT exist would trip the scan.
	forbidden := []string{
		`"create-stack"`, `"update-stack"`, `"delete-stack"`, `"cancel-update-stack"`,
		`"create-change-set"`, `"execute-change-set"`, `"deploy"`, `"import-stacks-to-stack-set"`,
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
		t.Fatal("scanned no cfn source files")
	}
}
