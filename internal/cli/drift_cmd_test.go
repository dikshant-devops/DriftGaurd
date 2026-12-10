package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tfjson "github.com/hashicorp/terraform-json"

	"driftguard/internal/cloudauth"
	"driftguard/internal/engine"
)

// fakeDriftRunner scripts: refresh-only plan (no drift) -> normal plan showing
// module.app.aws_instance.this with live t3.large vs code t3.micro -> after
// codify, the verify plan is clean (0 changes).
func fakeDriftRunner(t *testing.T) *engine.FakeRunner {
	t.Helper()
	normal := &tfjson.Plan{ResourceChanges: []*tfjson.ResourceChange{{
		Address: "module.app.aws_instance.this", ModuleAddress: "module.app", Mode: "managed",
		Type: "aws_instance", Name: "this",
		Change: &tfjson.Change{
			Actions: tfjson.Actions{tfjson.ActionUpdate},
			Before:  map[string]interface{}{"instance_type": "t3.large", "ami": "ami-0abcdef1234567890"},
			After:   map[string]interface{}{"instance_type": "t3.micro", "ami": "ami-0abcdef1234567890"},
		},
	}}}
	return &engine.FakeRunner{
		ValidateOut: &tfjson.ValidateOutput{Valid: true},
		PlanQueue: []engine.PlanResult{
			{HasChanges: false},                         // plan -refresh-only
			{HasChanges: true, PlanPath: "normal.plan"}, // normal plan: code != live
			{HasChanges: false},                         // verify plan after codify: 0 changes
		},
		Plans: map[string]*tfjson.Plan{"normal.plan": normal},
	}
}

func useFakeRunner(t *testing.T, fr *engine.FakeRunner) {
	t.Helper()
	prevAuth := requireReadOnly
	requireReadOnly = func(context.Context) (cloudauth.Result, error) {
		return cloudauth.Result{Cloud: "aws", Principal: "arn:aws:iam::1:role/drift-ro", ReadOnly: true}, nil
	}
	t.Cleanup(func() { requireReadOnly = prevAuth })
	prev := newRunner
	newRunner = func(_ context.Context, _, dir string, _ engine.RunnerOpts) (engine.Runner, error) {
		fr.Dir = dir
		return fr, nil
	}
	t.Cleanup(func() { newRunner = prev })
}

func TestDriftPullsLiveValueAndConverges(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	out, errOut := captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	fr := fakeDriftRunner(t)
	useFakeRunner(t, fr)
	out.Reset()

	if err := runDrift(context.Background(), []string{"--path", root, "--env", "dev"}); err != nil {
		t.Fatalf("drift: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errOut.String())
	}
	tfvars, _ := os.ReadFile(filepath.Join(root, "environments", "dev", "terraform.tfvars"))
	if string(tfvars) != "size = \"t3.large\"\n" {
		t.Errorf("live value not pulled into tfvars: %q", tfvars)
	}
	if !strings.Contains(out.String(), "plan now shows 0 to add, 0 to change, 0 to destroy") {
		t.Errorf("missing convergence line:\n%s", out.String())
	}
	for _, c := range fr.Calls {
		lc := strings.ToLower(c)
		if strings.Contains(lc, "apply") || strings.Contains(lc, "import") || strings.Contains(lc, "state") {
			t.Fatalf("drift issued a mutating call: %s", c)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".driftguard", "backups")); err != nil {
		t.Errorf("edits must be backed up for revert: %v", err)
	}
	// The graph is refreshed after accepted edits, so the next run is not stale.
	if err := runContext(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(errOut.String(), "graph is stale") {
		t.Errorf("graph should be refreshed after drift edits:\n%s", errOut.String())
	}
}

func TestDriftPreviewWritesNothing(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	out, _ := captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	useFakeRunner(t, fakeDriftRunner(t))
	out.Reset()
	err := runDrift(context.Background(), []string{"--path", root, "--env", "dev", "--preview"})
	var ee *exitErr
	if err != nil && !(errors.As(err, &ee) && ee.code == ExitDrift) {
		t.Fatalf("preview: %v", err)
	}
	tfvars, _ := os.ReadFile(filepath.Join(root, "environments", "dev", "terraform.tfvars"))
	if string(tfvars) != "size = \"t3.micro\"\n" {
		t.Errorf("preview modified tfvars: %q", tfvars)
	}
	if !strings.Contains(out.String(), `+size = "t3.large"`) || !strings.Contains(out.String(), "preview: 1 edit(s) proposed, nothing written") {
		t.Errorf("preview should show the diff and a preview status:\n%s", out.String())
	}
}

func TestDriftRefusesStaleGraph(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "environments", "dev", "terraform.tfvars"), []byte("size = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runDrift(context.Background(), []string{"--path", root})
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("want stale-graph refusal, got %v", err)
	}
}

func TestParseImportIDs(t *testing.T) {
	ids, err := parseImportIDs([]string{"aws_s3_bucket.logs=acme-logs", " module.x.aws_vpc.v = vpc-123 "})
	if err != nil || ids["aws_s3_bucket.logs"] != "acme-logs" || ids["module.x.aws_vpc.v"] != "vpc-123" {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
	if _, err := parseImportIDs([]string{"novalue"}); err == nil {
		t.Error("malformed --import-id must error")
	}
}

// TestDriftRequiresReadOnlyIdentity: with no verified identity (the sandbox
// makes the real verifier refuse), drift must not plan at all.
func TestDriftRequiresReadOnlyIdentity(t *testing.T) {
	root := copyFixture(t, "tf-multienv")
	captureOutput(t)
	if err := runInit(context.Background(), []string{"--path", root}); err != nil {
		t.Fatal(err)
	}
	called := false
	prev := newRunner
	newRunner = func(context.Context, string, string, engine.RunnerOpts) (engine.Runner, error) {
		called = true
		return &engine.FakeRunner{}, nil
	}
	t.Cleanup(func() { newRunner = prev })
	err := runDrift(context.Background(), []string{"--path", root})
	if err == nil || called {
		t.Fatalf("drift must refuse before planning without a verified identity (err=%v, planned=%v)", err, called)
	}
}
