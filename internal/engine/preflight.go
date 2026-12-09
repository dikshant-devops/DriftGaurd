package engine

import (
	"context"
	"fmt"

	"driftguard/internal/tferr"
)

// Preflight runs a read-only Init to confirm the working directory can reach its
// state backend and providers before DriftGuard attempts detection. It never
// touches cloud infrastructure. On failure it returns an actionable error
// (credentials/backend/network) instead of a raw tool dump, satisfying the
// "fail fast with a clear message" promise.
//
// Init is idempotent, so callers that later run Detect (which also inits) pay
// only a negligible cost.
func Preflight(ctx context.Context, r Runner) error {
	if err := r.Init(ctx); err != nil {
		if hint := tferr.Hint(err); hint != "" {
			return fmt.Errorf("preflight failed: %s\n    underlying: %w", hint, err)
		}
		return fmt.Errorf("preflight (init) failed: %w", err)
	}
	return nil
}
