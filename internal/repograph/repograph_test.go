package repograph

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"driftguard/internal/detect"
	"driftguard/internal/inventory"
)

// fixture copies testdata/repos/<name> into a temp dir and builds its graph.
func fixture(t *testing.T, name string) (string, *Graph) {
	t.Helper()
	src := filepath.Join("..", "..", "testdata", "repos", name)
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := detect.Detect(dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	g, err := Build(dst, inventory.Build(dst, res))
	if err != nil {
		t.Fatal(err)
	}
	return dst, g
}

func mustUnit(t *testing.T, g *Graph, dir string) *Unit {
	t.Helper()
	u, ok := g.Unit(dir)
	if !ok {
		var dirs []string
		for _, x := range g.Units {
			dirs = append(dirs, x.Dir)
		}
		t.Fatalf("unit %s not in graph; have %v", dir, dirs)
	}
	return u
}

func TestTerraformGraphStructure(t *testing.T) {
	_, g := fixture(t, "tf-multienv")
	if g.Tool != "terraform" || strings.Join(g.Envs, ",") != "dev,prod" {
		t.Fatalf("tool=%s envs=%v", g.Tool, g.Envs)
	}
	dev := mustUnit(t, g, "environments/dev")
	if dev.Env != "dev" || dev.Backend != "s3" || dev.Config == nil {
		t.Fatalf("dev unit = %+v", dev)
	}
	if v := dev.Config.Providers["aws"]; v != "~> 5.0" {
		t.Errorf("dev aws provider constraint = %q", v)
	}
	if prod := mustUnit(t, g, "environments/prod"); prod.Config.Providers["aws"] != "" {
		t.Errorf("prod aws provider should be recorded as unpinned")
	}
	if g.Modules["modules/app"] == nil {
		t.Fatalf("local module modules/app not parsed: %v", g.Modules)
	}
	if n := g.Instances("modules/app"); n != 3 {
		t.Errorf("modules/app instances = %d, want 3 (dev app, prod app, prod worker)", n)
	}
	if len(dev.VarFiles) != 1 || !dev.VarFiles[0].Loaded {
		t.Errorf("dev terraform.tfvars should be loaded: %+v", dev.VarFiles)
	}
}

func TestTraceThroughModuleToTFVars(t *testing.T) {
	_, g := fixture(t, "tf-multienv")
	tr := g.Trace("environments/dev", "module.app.aws_instance.this", "instance_type")
	if tr.Target == nil {
		t.Fatalf("expected a target, reason=%q hops=%+v", tr.Reason, tr.Hops)
	}
	if tr.Target.Kind != HopTFVars || tr.Target.Name != "size" || tr.Target.Owner != "environments/dev/terraform.tfvars" {
		t.Fatalf("target = %+v", tr.Target)
	}
	if tr.Target.Ref.Text != `"t3.micro"` || tr.Target.Ref.Line != 1 {
		t.Errorf("target ref = %+v", tr.Target.Ref)
	}
	var kinds []string
	for _, h := range tr.Hops {
		kinds = append(kinds, h.Kind)
	}
	want := "resource-attr,variable,module-arg,variable,tfvars"
	if strings.Join(kinds, ",") != want {
		t.Errorf("hops = %s, want %s", strings.Join(kinds, ","), want)
	}
}

func TestTraceRefusesSharedValues(t *testing.T) {
	_, g := fixture(t, "tf-multienv")
	// prod: var.size feeds BOTH module.app and module.worker.
	tr := g.Trace("environments/prod", "module.app.aws_instance.this", "instance_type")
	if tr.Target != nil || !strings.Contains(tr.Reason, "shared") {
		t.Fatalf("shared var.size must not be a target: %+v", tr)
	}
	// The module body literal (ami) is shared by 3 instantiations.
	tr = g.Trace("environments/dev", "module.app.aws_instance.this", "ami")
	if tr.Target != nil || !strings.Contains(tr.Reason, "shared") {
		t.Fatalf("module-body literal shared by 3 callers must not be a target: %+v", tr)
	}
}

func TestTraceLiteralAndLocal(t *testing.T) {
	_, g := fixture(t, "tf-multienv")
	tr := g.Trace("environments/dev", "aws_s3_bucket.logs", "bucket")
	if tr.Target == nil || tr.Target.Kind != HopResourceAttr {
		t.Fatalf("dev bucket should target the resource literal: %+v", tr)
	}
	tr = g.Trace("environments/prod", "aws_s3_bucket.logs", "bucket")
	if tr.Target == nil || tr.Target.Kind != HopLocal || tr.Target.Name != "bucket" {
		t.Fatalf("prod bucket should target local.bucket: %+v", tr)
	}
	if tr := g.Trace("environments/dev", "aws_s3_bucket.logs", "force_destroy"); tr.Target != nil || !strings.Contains(tr.Reason, "not set in source") {
		t.Fatalf("absent attribute: %+v", tr)
	}
	if tr := g.Trace("environments/dev", `module.app["x"].aws_instance.this`, "ami"); tr.Target != nil {
		t.Fatalf("indexed address must not resolve to a target: %+v", tr)
	}
}

func TestTerragruntGraphAndTrace(t *testing.T) {
	_, g := fixture(t, "tg-live")
	if g.Tool != "terragrunt" {
		t.Fatalf("tool = %s", g.Tool)
	}
	vpc := mustUnit(t, g, "live/prod/us-east-1/vpc")
	if vpc.Env != "prod" || vpc.Region != "us-east-1" || vpc.Component != "vpc" {
		t.Fatalf("vpc placement = env %q region %q component %q", vpc.Env, vpc.Region, vpc.Component)
	}
	if vpc.ModuleDir != "modules/vpc" || vpc.TG == nil || vpc.TG.Inputs["cidr"].Ref != "local.cidr" {
		t.Fatalf("vpc terragrunt = %+v moduleDir=%q", vpc.TG, vpc.ModuleDir)
	}
	tr := g.Trace("live/prod/us-east-1/vpc", "aws_vpc.this", "cidr_block")
	if tr.Target == nil || tr.Target.Kind != HopTGLocal || tr.Target.Name != "cidr" {
		t.Fatalf("cidr should trace to the terragrunt local: %+v", tr)
	}

	app := mustUnit(t, g, "live/prod/us-east-1/app")
	if app.ModuleDir != "" || len(app.DependsOn) != 1 || app.DependsOn[0] != "live/prod/us-east-1/vpc" {
		t.Fatalf("app unit = %+v", app)
	}
	if has, ok := app.TG.MockOutputs["vpc"]; !ok || has {
		t.Errorf("dependency vpc should be recorded without mock_outputs: %+v", app.TG.MockOutputs)
	}
	if tr := g.Trace("live/prod/us-east-1/app", "aws_instance.this", "instance_type"); tr.Target != nil || !strings.Contains(tr.Reason, "remote") {
		t.Fatalf("remote terragrunt source: %+v", tr)
	}
	// Dependency order: vpc before app.
	if g.Units[0].Dir != "live/prod/us-east-1/vpc" {
		t.Errorf("units not in dependency order: first=%s", g.Units[0].Dir)
	}
}

func TestSaveLoadAndStale(t *testing.T) {
	root, g := fixture(t, "tf-multienv")
	p := Path(root)
	if err := Save(p, g); err != nil {
		t.Fatal(err)
	}
	got, err := Require(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Units) != len(g.Units) || len(got.Stale(root)) != 0 {
		t.Fatalf("round trip lost data or is stale: %v", got.Stale(root))
	}
	if err := os.WriteFile(filepath.Join(root, "environments", "dev", "terraform.tfvars"), []byte("size = \"t3.small\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "environments", "dev", "extra.tf"), []byte("# new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := strings.Join(got.Stale(root), "\n")
	if !strings.Contains(stale, "environments/dev/terraform.tfvars (changed)") || !strings.Contains(stale, "environments/dev/extra.tf (new)") {
		t.Fatalf("stale = %s", stale)
	}
	if _, err := Require(t.TempDir()); err != ErrNoGraph {
		t.Fatalf("Require on empty dir = %v, want ErrNoGraph", err)
	}
}

func TestRenderTreeAndMermaid(t *testing.T) {
	_, g := fixture(t, "tg-live")
	var tree, mm bytes.Buffer
	if err := RenderTree(&tree, g, g.Select(inventory.Selector{Env: "prod"})); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tree.String(), "us-east-1/vpc") || !strings.Contains(tree.String(), "module: modules/vpc") {
		t.Errorf("tree:\n%s", tree.String())
	}
	if err := RenderMermaid(&mm, g, g.Units); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(mm.String(), "flowchart LR") || !strings.Contains(mm.String(), "n_live_prod_us_east_1_app --> n_live_prod_us_east_1_vpc") {
		t.Errorf("mermaid:\n%s", mm.String())
	}
}

func TestAffectedUnits(t *testing.T) {
	_, g := fixture(t, "tf-multienv")
	dirs := func(us []Unit) string {
		var s []string
		for _, u := range us {
			s = append(s, u.Dir)
		}
		return strings.Join(s, ",")
	}
	if got := dirs(g.Affected([]string{"environments/dev/terraform.tfvars"})); got != "environments/dev" {
		t.Errorf("tfvars change: %s", got)
	}
	if got := dirs(g.Affected([]string{"modules/app/main.tf"})); got != "environments/dev,environments/prod" {
		t.Errorf("module change must hit every caller: %s", got)
	}
	if got := dirs(g.Affected([]string{"README.md"})); got != "" {
		t.Errorf("unrelated change: %s", got)
	}
	_, tg := fixture(t, "tg-live")
	if got := dirs(tg.Affected([]string{"modules/vpc/main.tf"})); got != "live/prod/us-east-1/vpc,live/prod/us-east-1/app" {
		t.Errorf("module change must include downstream dependents: %s", got)
	}
	if got := dirs(tg.Affected([]string{"root.hcl"})); got != "live/prod/us-east-1/vpc,live/prod/us-east-1/app" {
		t.Errorf("shared terragrunt config change must hit all TG units: %s", got)
	}
}
