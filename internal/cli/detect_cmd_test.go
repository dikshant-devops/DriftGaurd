package cli

import (
	"context"
	"testing"

	"driftguard/internal/inventory"
)

func TestDetectAllUnitsSkipsRemoteBackends(t *testing.T) {
	inv := inventory.Inventory{
		Tool: "terraform",
		Units: []inventory.Unit{
			{Dir: "tfc-unit", Backend: "cloud"},
			{Dir: "remote-unit", Backend: "remote"},
		},
	}
	// Both units use a remote-execution backend, so detection is skipped without
	// touching the engine (no cloud). It is a skip, not an error.
	results, hadError := detectAllUnits(context.Background(), inv, t.TempDir(), inventory.Selector{}, runnerFlags{})
	if hadError {
		t.Error("skipping remote/TFC backends must not be an error")
	}
	if len(results) != 0 {
		t.Errorf("remote-backend units should be skipped, got %v", results)
	}
}
