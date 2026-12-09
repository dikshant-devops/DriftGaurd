package resolve

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/backup"
	"driftguard/internal/detect"
	"driftguard/internal/drift"
	"driftguard/internal/inventory"
	"driftguard/internal/repograph"
)

func graphFixture(t *testing.T, name string) (string, *repograph.Graph) {
	t.Helper()
	src := filepath.Join("..", "..", "testdata", "repos", name)
	root := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(root, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := detect.Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, err := repograph.Build(root, inventory.Build(root, res))
	if err != nil {
		t.Fatal(err)
	}
	return root, g
}

// planUpdate is a NORMAL-plan finding: Before = live, After = code.
func planUpdate(addr, typ, name, module, attr string, live, code any) drift.Finding {
	return drift.Finding{
		Unit: ".", Address: addr, Type: typ, Name: name, Module: module, Kind: drift.KindUpdate,
		Before: map[string]any{attr: live}, After: map[string]any{attr: code},
	}
}

func read(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestResolveGraphPullsLiveValueIntoTFVars(t *testing.T) {
	root, g := graphFixture(t, "tf-multienv")
	bk, err := backup.NewSet(root)
	if err != nil {
		t.Fatal(err)
	}
	f := planUpdate("module.app.aws_instance.this", "aws_instance", "this", "module.app", "instance_type", "t3.large", "t3.micro")
	rs := ResolveGraph(g, root, "environments/dev", []drift.Finding{f}, GraphOpts{Backup: bk})
	if len(rs) != 1 || rs[0].Action != ActionCodified {
		t.Fatalf("got %+v", rs)
	}
	if got := read(t, root, "environments/dev/terraform.tfvars"); got != "size = \"t3.large\"\n" {
		t.Errorf("tfvars not codified with the live value: %q", got)
	}
	// The shared module body and the call site stay untouched.
	if !strings.Contains(read(t, root, "modules/app/main.tf"), "instance_type = var.instance_type") {
		t.Error("module body was edited")
	}
	if !strings.Contains(rs[0].Reason, "tfvars") || rs[0].Diff == "" {
		t.Errorf("resolution should explain the target and carry a diff: %+v", rs[0])
	}
	if restored, err := backup.Revert(root); err != nil || len(restored) != 1 {
		t.Fatalf("revert: %v %v", restored, err)
	}
	if got := read(t, root, "environments/dev/terraform.tfvars"); got != "size = \"t3.micro\"\n" {
		t.Errorf("revert did not restore: %q", got)
	}
}

func TestResolveGraphRefusesSharedAndPreviewWritesNothing(t *testing.T) {
	root, g := graphFixture(t, "tf-multienv")
	shared := planUpdate("module.app.aws_instance.this", "aws_instance", "this", "module.app", "instance_type", "m5.xlarge", "m5.large")
	local := planUpdate("aws_s3_bucket.logs", "aws_s3_bucket", "logs", "", "bucket", "prod-logs-v2", "prod-logs")
	before := read(t, root, "environments/prod/main.tf")

	rs := ResolveGraph(g, root, "environments/prod", []drift.Finding{shared, local}, GraphOpts{Preview: true})
	if rs[0].Action != ActionSuggestedPatch || !strings.Contains(rs[0].Reason, "shared") {
		t.Errorf("shared var.size must become a suggestion: %+v", rs[0])
	}
	if rs[1].Action != ActionCodified || !strings.Contains(rs[1].Diff, `+  bucket = "prod-logs-v2"`) {
		t.Errorf("local.bucket preview: %+v", rs[1])
	}
	if read(t, root, "environments/prod/main.tf") != before {
		t.Error("preview wrote to disk")
	}
}

func TestResolveGraphCodifiesTerragruntInputs(t *testing.T) {
	root, g := graphFixture(t, "tg-live")
	f := planUpdate("aws_vpc.this", "aws_vpc", "this", "", "cidr_block", "10.9.0.0/16", "10.0.0.0/16")
	rs := ResolveGraph(g, root, "live/prod/us-east-1/vpc", []drift.Finding{f}, GraphOpts{})
	if rs[0].Action != ActionCodified {
		t.Fatalf("terragrunt local should be codified now: %+v", rs[0])
	}
	tg := read(t, root, "live/prod/us-east-1/vpc/terragrunt.hcl")
	if !strings.Contains(tg, `cidr = "10.9.0.0/16"`) || !strings.Contains(tg, "cidr = local.cidr") {
		t.Errorf("expected the terragrunt local (not the input reference) to change:\n%s", tg)
	}
	// Remote module unit stays suggestion-only.
	app := planUpdate("aws_instance.this", "aws_instance", "this", "", "instance_type", "t3.xlarge", "t3.large")
	if rs := ResolveGraph(g, root, "live/prod/us-east-1/app", []drift.Finding{app}, GraphOpts{}); rs[0].Action != ActionSuggestedPatch {
		t.Errorf("remote terragrunt module must not be edited: %+v", rs[0])
	}
}

func TestResolveGraphSkipsSensitiveAndHumanKinds(t *testing.T) {
	root, g := graphFixture(t, "tf-multienv")
	sens := planUpdate("aws_s3_bucket.logs", "aws_s3_bucket", "logs", "", "bucket", "secret-live", "dev-logs")
	sens.Sensitive = map[string]bool{"bucket": true}
	rs := ResolveGraph(g, root, "environments/dev", []drift.Finding{
		sens,
		{Address: "aws_s3_bucket.logs", Kind: drift.KindReplace},
		{Address: "aws_s3_bucket.gone", Kind: drift.KindDeletedInCloud},
	}, GraphOpts{})
	if rs[0].Action != ActionSuggestedPatch || strings.Contains(read(t, root, "environments/dev/main.tf"), "secret-live") {
		t.Errorf("sensitive value must never be written: %+v", rs[0])
	}
	if rs[1].Action != ActionNeedsHuman || rs[2].Action != ActionNeedsHuman {
		t.Errorf("replace/deleted must need a human: %+v", rs[1:])
	}
}
