package loop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"

	"driftguard/internal/drift"
	"driftguard/internal/engine"
	"driftguard/internal/resolve"
)

func tempUnit(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func updateFinding() drift.Finding {
	return drift.Finding{
		Unit: ".", Address: "aws_instance.web", Type: "aws_instance", Name: "web",
		Kind:   drift.KindUpdate,
		Before: map[string]any{"instance_type": "t3.micro"},
		After:  map[string]any{"instance_type": "t3.large"},
	}
}

func TestLoopConvergesAfterCodify(t *testing.T) {
	dir := tempUnit(t, "resource \"aws_instance\" \"web\" {\n  instance_type = \"t3.micro\"\n}\n")
	fr := &engine.FakeRunner{
		Dir:         dir,
		ValidateOut: &tfjson.ValidateOutput{Valid: true},
		PlanQueue:   []engine.PlanResult{{HasChanges: false, PlanPath: "dg-verify.tfplan"}},
	}

	out, err := Run(context.Background(), fr, "terraform", dir, ".", []drift.Finding{updateFinding()}, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Converged {
		t.Fatalf("expected convergence, got %+v", out)
	}
	if out.Attempts != 1 {
		t.Errorf("attempts = %d, want 1", out.Attempts)
	}
	if len(out.Resolutions) != 1 || out.Resolutions[0].Action != resolve.ActionCodified {
		t.Errorf("expected one codified resolution, got %+v", out.Resolutions)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(data), `instance_type = "t3.large"`) {
		t.Errorf("file not codified:\n%s", data)
	}
}

func TestLoopEscalatesWhenNothingCodifiable(t *testing.T) {
	dir := tempUnit(t, `resource "aws_db_instance" "main" {}`)
	replace := drift.Finding{Unit: ".", Address: "aws_db_instance.main", Type: "aws_db_instance", Name: "main", Kind: drift.KindReplace}

	out, err := Run(context.Background(), &engine.FakeRunner{Dir: dir}, "terraform", dir, ".", []drift.Finding{replace}, Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Converged || !out.Escalated {
		t.Fatalf("expected escalation, got %+v", out)
	}
	if !strings.Contains(out.Reason, "auto-codifiable") {
		t.Errorf("reason = %q", out.Reason)
	}
}

func TestLoopNoProgressBreaks(t *testing.T) {
	dir := tempUnit(t, "resource \"aws_instance\" \"web\" {\n  instance_type = \"t3.micro\"\n}\n")

	// Residual plan keeps reporting the SAME resource updating -> no progress.
	residual := &tfjson.Plan{
		ResourceChanges: []*tfjson.ResourceChange{
			{
				Address: "aws_instance.web", Mode: "managed", Type: "aws_instance", Name: "web",
				Change: &tfjson.Change{
					Actions: tfjson.Actions{tfjson.ActionUpdate},
					Before:  map[string]interface{}{"instance_type": "t3.large"},
					After:   map[string]interface{}{"instance_type": "t3.xlarge"},
				},
			},
		},
	}
	fr := &engine.FakeRunner{
		Dir:         dir,
		ValidateOut: &tfjson.ValidateOutput{Valid: true},
		PlanQueue: []engine.PlanResult{
			{HasChanges: true, PlanPath: "dg-verify.tfplan"}, // verify: not converged
			{HasChanges: true, PlanPath: "dg-remain.tfplan"}, // remaining: same finding
		},
		Plans: map[string]*tfjson.Plan{"dg-remain.tfplan": residual},
	}

	out, err := Run(context.Background(), fr, "terraform", dir, ".", []drift.Finding{updateFinding()}, Options{MaxAttempts: 5}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Escalated || !strings.Contains(out.Reason, "no progress") {
		t.Fatalf("expected no-progress escalation, got %+v", out)
	}
	if out.Attempts != 2 {
		t.Errorf("attempts = %d, want 2", out.Attempts)
	}
}

func TestLoopNonRetryableEscalates(t *testing.T) {
	dir := tempUnit(t, "resource \"aws_instance\" \"web\" {\n  instance_type = \"t3.micro\"\n}\n")
	fr := &engine.FakeRunner{
		Dir:         dir,
		ValidateOut: &tfjson.ValidateOutput{Valid: true},
		PlanErr:     errString("Error acquiring the state lock"),
	}
	out, err := Run(context.Background(), fr, "terraform", dir, ".", []drift.Finding{updateFinding()}, Options{}, nil)
	if err != nil {
		t.Fatalf("non-retryable should escalate, not error: %v", err)
	}
	if !out.Escalated || !strings.Contains(out.Reason, "non-retryable") {
		t.Fatalf("expected non-retryable escalation, got %+v", out)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
