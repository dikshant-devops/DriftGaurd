package engine

import (
	"github.com/hashicorp/terraform-exec/tfexec"
)

// NewOpenTofu constructs a Runner for OpenTofu. OpenTofu is CLI-, plan-JSON- and
// HCL-compatible with Terraform, so it reuses the *Terraform runner (built on
// terraform-exec) pointed at the `tofu` binary instead of `terraform`. No cloud
// mutation is ever requested — the Runner interface has no apply/destroy.
func NewOpenTofu(dir string, opts RunnerOpts) (*Terraform, error) {
	execPath, err := LookPath("tofu")
	if err != nil {
		return nil, err
	}
	tf, err := tfexec.NewTerraform(dir, execPath)
	if err != nil {
		return nil, err
	}
	return &Terraform{dir: dir, tf: tf, opts: opts}, nil
}
