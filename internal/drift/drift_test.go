package drift

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"

	"driftguard/internal/engine"
)

func loadPlan(t *testing.T, name string) *tfjson.Plan {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "plans", name))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var p tfjson.Plan
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatalf("unmarshal %s: %v", name, err)
	}
	return &p
}

func TestClassifyUpdateDrift(t *testing.T) {
	p := loadPlan(t, "update_drift.json")
	fs := classify("unitA", p.ResourceDrift, true)
	if len(fs) != 1 {
		t.Fatalf("got %d findings, want 1", len(fs))
	}
	f := fs[0]
	if f.Kind != KindUpdate || f.Severity != SevMedium {
		t.Errorf("kind/sev = %s/%s, want managed-changed/medium", f.Kind, f.Severity)
	}
	if !f.IsDrift {
		t.Error("expected IsDrift=true")
	}
	if f.After["instance_type"] != "t3.large" {
		t.Errorf("After not captured: %v", f.After)
	}
}

func TestClassifyReplaceIsHigh(t *testing.T) {
	p := loadPlan(t, "replace.json")
	fs := classify("unitA", p.ResourceChanges, false)
	if len(fs) != 1 || fs[0].Kind != KindReplace || fs[0].Severity != SevHigh {
		t.Fatalf("got %+v, want one replaced/high finding", fs)
	}
	if len(fs[0].Replace) == 0 {
		t.Error("expected replace paths recorded")
	}
	if !fs[0].Unknown["id"] {
		t.Error("expected after_unknown id=true")
	}
}

func TestClassifyDeletedInCloud(t *testing.T) {
	p := loadPlan(t, "deleted_in_cloud.json")
	fs := classify("unitA", p.ResourceDrift, true)
	if len(fs) != 1 || fs[0].Kind != KindDeletedInCloud || fs[0].Severity != SevHigh {
		t.Fatalf("got %+v, want deleted-in-cloud/high", fs)
	}
}

func TestClassifyNoOpDropped(t *testing.T) {
	p := loadPlan(t, "clean.json")
	fs := classify("unitA", p.ResourceChanges, false)
	if len(fs) != 0 {
		t.Fatalf("no-op should produce no findings, got %v", fs)
	}
}

func TestDetectWithDrift(t *testing.T) {
	refresh := loadPlan(t, "update_drift.json")
	planChanges := loadPlan(t, "replace.json")

	fr := &engine.FakeRunner{
		Dir: "unitA",
		PlanQueue: []engine.PlanResult{
			{HasChanges: true, PlanPath: "dg-refresh.tfplan"},
			{HasChanges: true, PlanPath: "dg-plan.tfplan"},
		},
		Plans: map[string]*tfjson.Plan{
			"dg-refresh.tfplan": refresh,
			"dg-plan.tfplan":    planChanges,
		},
	}

	res, err := Detect(context.Background(), fr, "unitA")
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasDrift {
		t.Fatal("expected drift")
	}
	if len(res.Findings) != 2 {
		t.Fatalf("got %d findings, want 2 (one drift + one change)", len(res.Findings))
	}

	// Invariant: only read/plan/show ran — there is no apply operation at all.
	joined := strings.Join(fr.Calls, ",")
	if !strings.HasPrefix(joined, "Init,Plan") {
		t.Errorf("unexpected call sequence: %v", fr.Calls)
	}
	for _, c := range fr.Calls {
		if strings.Contains(strings.ToLower(c), "apply") || strings.Contains(strings.ToLower(c), "destroy") {
			t.Fatalf("notify-only violated: %s", c)
		}
	}
}

func TestDetectClean(t *testing.T) {
	fr := &engine.FakeRunner{
		Dir: "unitA",
		PlanQueue: []engine.PlanResult{
			{HasChanges: false, PlanPath: "dg-refresh.tfplan"},
			{HasChanges: false, PlanPath: "dg-plan.tfplan"},
		},
	}
	res, err := Detect(context.Background(), fr, "unitA")
	if err != nil {
		t.Fatal(err)
	}
	if res.HasDrift {
		t.Errorf("expected no drift, got %v", res.Findings)
	}
}
