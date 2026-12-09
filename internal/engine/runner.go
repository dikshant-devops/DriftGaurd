// Package engine runs Terraform/Terragrunt read/plan operations and returns
// typed results. It is the ONLY place external IaC tools are invoked.
//
// Notify-only by construction: the Runner interface exposes no Apply or
// Destroy method. There is deliberately no code path anywhere in DriftGuard
// that mutates cloud infrastructure — the strongest possible enforcement of
// the notify-only guarantee.
package engine

import (
	"context"

	tfjson "github.com/hashicorp/terraform-json"
)

// PlanOpts controls a plan invocation.
type PlanOpts struct {
	RefreshOnly bool   // -refresh-only: isolate pure infra drift
	Out         string // -out=<file>: where to write the binary plan
	Lock        bool   // -lock: acquire state lock (false for read-only detection)
}

// RunnerOpts carries per-unit inputs a real repository needs to init and plan:
// extra -var-file values and -backend-config for partial/dynamic backends. It
// is fixed at construction (a unit's inputs don't change between the refresh
// plan and the normal plan). Empty fields mean "tool defaults" — Terraform
// still auto-loads terraform.tfvars and *.auto.tfvars on its own, so only files
// it does NOT auto-load (e.g. env-specific prod.tfvars) need listing here.
type RunnerOpts struct {
	VarFiles      []string // -var-file=<path> (relative to the unit dir, or absolute)
	BackendConfig []string // -backend-config=<file-or-key=value>
}

// PlanResult summarizes a plan run. HasChanges reflects the
// -detailed-exitcode==2 signal.
type PlanResult struct {
	HasChanges bool
	PlanPath   string
}

// Runner performs read-only and plan operations for a single working
// directory. Implementations: *Terraform (terraform-exec) and *Terragrunt
// (os/exec). Tests use *FakeRunner.
type Runner interface {
	// WorkingDir is the unit directory this runner operates on.
	WorkingDir() string
	// Init prepares the working directory (backend + providers). Read-only
	// with respect to cloud infrastructure.
	Init(ctx context.Context) error
	// Plan produces an execution plan and reports whether changes/drift exist.
	Plan(ctx context.Context, opts PlanOpts) (PlanResult, error)
	// Show parses a saved plan file into the typed JSON model.
	Show(ctx context.Context, planPath string) (*tfjson.Plan, error)
	// Validate runs `validate -json`.
	Validate(ctx context.Context) (*tfjson.ValidateOutput, error)
	// Fmt formats the working dir. When check is true it does not modify files
	// and returns the list of files that would change.
	Fmt(ctx context.Context, check bool) (changed []string, err error)
}
