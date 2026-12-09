package engine

import (
	"context"
	"fmt"
	"os"
)

// Offline reports whether DriftGuard is in offline mode (DRIFTGUARD_OFFLINE set).
// In offline mode no real cloud runner or LLM client may be constructed — this
// is the hard guardrail that keeps builds and tests from ever touching cloud
// credentials or provider networks.
func Offline() bool { return os.Getenv("DRIFTGUARD_OFFLINE") != "" }

// NewRunner constructs the appropriate Runner for a tool and working dir.
// "mixed" is treated as terragrunt (its units drive the layout). opts carries
// per-unit -var-file / -backend-config inputs.
func NewRunner(ctx context.Context, tool, dir string, opts RunnerOpts) (Runner, error) {
	if Offline() {
		return nil, fmt.Errorf("DRIFTGUARD_OFFLINE is set: refusing to construct a real %q runner "+
			"(no cloud access during offline/test/build)", tool)
	}
	switch tool {
	case "terraform":
		return NewTerraform(dir, opts)
	case "opentofu":
		return NewOpenTofu(dir, opts)
	case "terragrunt", "mixed":
		return NewTerragrunt(ctx, dir, opts)
	default:
		return nil, fmt.Errorf("unsupported tool %q", tool)
	}
}
