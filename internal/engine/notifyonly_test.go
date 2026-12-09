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
		// Infrastructure mutation.
		".Apply(", ".Destroy(", ".ApplyJSON(",
		`"apply"`, `"destroy"`,
		"tfexec.ApplyOption", "DestroyOption",
		// State mutation: imports are written as import{} blocks into files for
		// the user to apply, never pushed into remote state; no refresh/taint/
		// state surgery/unlock/workspace changes either.
		".Import(", ".Refresh(", ".StatePush(", ".StateRm(", ".StateMv(",
		".Taint(", ".Untaint(", ".ForceUnlock(", ".WorkspaceNew(", ".WorkspaceDelete(", ".WorkspaceSelect(",
		`"import"`, `"refresh"`, `"state"`, `"taint"`, `"untaint"`, `"force-unlock"`, `"push"`, `"workspace"`,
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

// TestToolAllowlistRejectsMutation: the lint tool runner can never be used to
// change infrastructure, state, or the working tree.
func TestToolAllowlistRejectsMutation(t *testing.T) {
	bad := [][]string{
		{"terraform", "apply", "-auto-approve"},
		{"terraform", "destroy"},
		{"terraform", "import", "aws_instance.x", "i-1"},
		{"terraform", "state", "rm", "x"},
		{"terraform", "init"},                   // backend init touches remote state
		{"terraform", "init", "-backend=false"}, // could rewrite the lock file
		{"terraform", "fmt"},                    // would rewrite files
		{"tofu", "apply"},
		{"terragrunt", "apply"},
		{"terragrunt", "run", "--all", "apply"},
		{"terragrunt", "hclfmt"},        // would rewrite files
		{"terragrunt", "hcl", "format"}, // would rewrite files
		{"aws", "s3", "ls"},
		{"gcloud", "projects", "list"},
		{"sh", "-c", "terraform apply"},
	}
	for _, c := range bad {
		if err := CheckToolArgs(c[0], c[1:]); err == nil {
			t.Errorf("allowlist accepted mutating/unsafe invocation: %v", c)
		}
	}
	good := [][]string{
		{"terraform", "fmt", "-check", "-list=true"},
		{"terraform", "init", "-backend=false", "-lockfile=readonly", "-input=false"},
		{"terraform", "validate", "-json"},
		{"tflint", "--format=json"},
		{"terragrunt", "hcl", "format", "--check"},
		{"terragrunt", "hcl", "validate"},
		{"checkov", "-d", ".", "-o", "json"},
		{"trivy", "config", "--format", "json", "."},
	}
	for _, c := range good {
		if err := CheckToolArgs(c[0], c[1:]); err != nil {
			t.Errorf("allowlist rejected read-only invocation %v: %v", c, err)
		}
	}
}

func TestNewToolExecRefusesOffline(t *testing.T) {
	if _, err := NewToolExec(); err == nil {
		t.Fatal("NewToolExec must refuse under DRIFTGUARD_OFFLINE (tests run in the sandbox)")
	}
}
