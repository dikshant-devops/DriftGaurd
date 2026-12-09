package engine

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/hashicorp/terraform-exec/tfexec"
	tfjson "github.com/hashicorp/terraform-json"
)

// Terraform is a Runner backed by the official terraform-exec SDK. It shells
// out to the user's installed `terraform` binary; no cloud mutation is ever
// requested.
type Terraform struct {
	dir  string
	tf   *tfexec.Terraform
	opts RunnerOpts
}

// LookPath resolves an IaC binary on PATH.
func LookPath(bin string) (string, error) {
	p, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("%s not found on PATH: %w", bin, err)
	}
	return p, nil
}

// NewTerraform constructs a Terraform runner for dir, locating the terraform
// binary on PATH. opts carries per-unit -var-file / -backend-config inputs.
func NewTerraform(dir string, opts RunnerOpts) (*Terraform, error) {
	execPath, err := LookPath("terraform")
	if err != nil {
		return nil, err
	}
	tf, err := tfexec.NewTerraform(dir, execPath)
	if err != nil {
		return nil, err
	}
	return &Terraform{dir: dir, tf: tf, opts: opts}, nil
}

func (t *Terraform) WorkingDir() string { return t.dir }

func (t *Terraform) Init(ctx context.Context) error {
	initOpts := []tfexec.InitOption{tfexec.Upgrade(false)}
	for _, bc := range t.opts.BackendConfig {
		initOpts = append(initOpts, tfexec.BackendConfig(bc))
	}
	return t.tf.Init(ctx, initOpts...)
}

func (t *Terraform) Plan(ctx context.Context, opts PlanOpts) (PlanResult, error) {
	planOpts := []tfexec.PlanOption{tfexec.Lock(opts.Lock)}
	if opts.Out != "" {
		planOpts = append(planOpts, tfexec.Out(opts.Out))
	}
	if opts.RefreshOnly {
		planOpts = append(planOpts, tfexec.RefreshOnly(true))
	}
	for _, vf := range t.opts.VarFiles {
		planOpts = append(planOpts, tfexec.VarFile(vf))
	}
	hasChanges, err := t.tf.Plan(ctx, planOpts...)
	if err != nil {
		return PlanResult{}, err
	}
	return PlanResult{HasChanges: hasChanges, PlanPath: opts.Out}, nil
}

func (t *Terraform) Show(ctx context.Context, planPath string) (*tfjson.Plan, error) {
	return t.tf.ShowPlanFile(ctx, planPath)
}

func (t *Terraform) Validate(ctx context.Context) (*tfjson.ValidateOutput, error) {
	return t.tf.Validate(ctx)
}

func (t *Terraform) Fmt(ctx context.Context, check bool) ([]string, error) {
	if check {
		_, files, err := t.tf.FormatCheck(ctx)
		return files, err
	}
	return nil, t.tf.FormatWrite(ctx)
}
