package engine

import "testing"

func hasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func TestTerragruntPlanArgsIncludeVarFiles(t *testing.T) {
	tg := &Terragrunt{newCLI: true, opts: RunnerOpts{VarFiles: []string{"prod.tfvars", "extra.tfvars"}}}
	args := tg.planArgs(PlanOpts{RefreshOnly: true, Out: "p.tfplan"})

	for _, want := range []string{
		"plan", "-input=false", "-detailed-exitcode", "--non-interactive",
		"-lock=false", "-refresh-only", "-out=p.tfplan",
		"-var-file=prod.tfvars", "-var-file=extra.tfvars",
	} {
		if !hasArg(args, want) {
			t.Errorf("planArgs missing %q: %v", want, args)
		}
	}
}

func TestTerragruntInitArgsIncludeBackendConfig(t *testing.T) {
	tg := &Terragrunt{newCLI: true, opts: RunnerOpts{BackendConfig: []string{"backend.hcl", "bucket=my-state"}}}
	args := tg.initArgs()

	for _, want := range []string{
		"init", "-input=false", "--non-interactive",
		"-backend-config=backend.hcl", "-backend-config=bucket=my-state",
	} {
		if !hasArg(args, want) {
			t.Errorf("initArgs missing %q: %v", want, args)
		}
	}
}

func TestTerragruntDialectFlags(t *testing.T) {
	oldCLI := &Terragrunt{newCLI: false}
	if got := oldCLI.nonInteractive(); got != "--terragrunt-non-interactive" {
		t.Errorf("old dialect = %q, want --terragrunt-non-interactive", got)
	}
	if args := oldCLI.initArgs(); !hasArg(args, "--terragrunt-non-interactive") {
		t.Errorf("old dialect initArgs should use the legacy flag: %v", args)
	}

	newCLI := &Terragrunt{newCLI: true}
	if got := newCLI.nonInteractive(); got != "--non-interactive" {
		t.Errorf("new dialect = %q, want --non-interactive", got)
	}
}

func TestTerragruntPlanArgsLockDefaultReadOnly(t *testing.T) {
	// A plain plan for detection must never acquire the state lock.
	tg := &Terragrunt{newCLI: true}
	if args := tg.planArgs(PlanOpts{}); !hasArg(args, "-lock=false") {
		t.Errorf("read-only plan must pass -lock=false: %v", args)
	}
	// When a caller explicitly opts into locking, -lock=false is omitted.
	if args := tg.planArgs(PlanOpts{Lock: true}); hasArg(args, "-lock=false") {
		t.Errorf("Lock=true must not pass -lock=false: %v", args)
	}
}
