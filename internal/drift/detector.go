package drift

import (
	"context"

	"driftguard/internal/engine"
)

// Detector runs read-only drift detection for a single unit and returns
// normalized findings. It decouples the CLI from any one IaC tool's plan model:
// the tfjson-backed detector (Terraform / OpenTofu / Terragrunt) lives here;
// Pulumi has its own implementation in internal/pulumi that produces the same
// drift.Result without depending on terraform-json.
type Detector interface {
	// Preflight confirms the unit can reach its backend/providers (read-only).
	Preflight(ctx context.Context) error
	// Detect returns the unit's drift findings. It never mutates infrastructure.
	Detect(ctx context.Context) (Result, error)
}

// tfDetector adapts an engine.Runner to the Detector interface.
type tfDetector struct {
	r    engine.Runner
	unit string
}

// NewTerraformDetector wraps an engine.Runner (Terraform / OpenTofu / Terragrunt)
// as a Detector.
func NewTerraformDetector(r engine.Runner, unit string) Detector {
	return &tfDetector{r: r, unit: unit}
}

func (d *tfDetector) Preflight(ctx context.Context) error { return engine.Preflight(ctx, d.r) }

func (d *tfDetector) Detect(ctx context.Context) (Result, error) { return Detect(ctx, d.r, d.unit) }
