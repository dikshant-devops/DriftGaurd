package verify

import (
	"context"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"

	"driftguard/internal/engine"
)

func TestVerifyConverged(t *testing.T) {
	fr := &engine.FakeRunner{
		ValidateOut: &tfjson.ValidateOutput{Valid: true},
		PlanQueue:   []engine.PlanResult{{HasChanges: false, PlanPath: "dg-verify.tfplan"}},
	}
	rep, err := Verify(context.Background(), fr)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Converged() {
		t.Errorf("expected converged, got %+v", rep)
	}
}

func TestVerifyInvalidSkipsPlan(t *testing.T) {
	fr := &engine.FakeRunner{
		ValidateOut: &tfjson.ValidateOutput{
			Valid: false,
			Diagnostics: []tfjson.Diagnostic{
				{Severity: "error", Summary: "Unsupported argument", Detail: "bad attr"},
			},
		},
	}
	rep, err := Verify(context.Background(), fr)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Valid {
		t.Error("expected invalid")
	}
	if len(rep.Diagnostics) == 0 {
		t.Error("expected diagnostics")
	}
	if rep.Converged() {
		t.Error("invalid config must not be converged")
	}
	// Plan must not have run when validation failed.
	for _, c := range fr.Calls {
		if len(c) >= 4 && c[:4] == "Plan" {
			t.Errorf("plan should be skipped on invalid config; calls=%v", fr.Calls)
		}
	}
}

func TestVerifyPlanDirty(t *testing.T) {
	fr := &engine.FakeRunner{
		ValidateOut: &tfjson.ValidateOutput{Valid: true},
		PlanQueue:   []engine.PlanResult{{HasChanges: true, PlanPath: "dg-verify.tfplan"}},
	}
	rep, err := Verify(context.Background(), fr)
	if err != nil {
		t.Fatal(err)
	}
	if rep.PlanClean {
		t.Error("expected PlanClean=false when plan has changes")
	}
	if rep.Converged() {
		t.Error("dirty plan must not be converged")
	}
}
