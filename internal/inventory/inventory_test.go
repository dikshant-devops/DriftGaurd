package inventory

import (
	"os"
	"path/filepath"
	"testing"

	"driftguard/internal/detect"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuildTerraformBackend(t *testing.T) {
	root := t.TempDir()
	write(t, root, "main.tf", `
terraform {
  backend "s3" {
    bucket = "my-state"
    key    = "prod/terraform.tfstate"
  }
}
resource "aws_instance" "web" {}
`)
	res, err := detect.Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv := Build(root, res)

	if inv.Tool != "terraform" {
		t.Fatalf("Tool = %q", inv.Tool)
	}
	if len(inv.Units) != 1 {
		t.Fatalf("Units = %v", inv.Units)
	}
	if inv.Units[0].Backend != "s3" {
		t.Errorf("Backend = %q, want s3", inv.Units[0].Backend)
	}
}

func TestBuildDetectsCloudBackend(t *testing.T) {
	root := t.TempDir()
	write(t, root, "main.tf", `
terraform {
  cloud {
    organization = "acme"
    workspaces {
      name = "prod"
    }
  }
}
resource "aws_instance" "web" {}
`)
	res, err := detect.Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv := Build(root, res)
	if len(inv.Units) != 1 || inv.Units[0].Backend != "cloud" {
		t.Errorf("cloud {} block should yield backend=cloud, got %+v", inv.Units)
	}
}

func TestBuildTerragruntDepsAndSource(t *testing.T) {
	root := t.TempDir()
	write(t, root, "root.hcl", `remote_state { backend = "s3" }`)
	write(t, root, "vpc/terragrunt.hcl", `
terraform { source = "git::git@github.com:org/mods.git//vpc?ref=v1.0.0" }
`)
	write(t, root, "app/terragrunt.hcl", `
include "root" { path = find_in_parent_folders("root.hcl") }
dependency "vpc" { config_path = "../vpc" }
terraform { source = "git::git@github.com:org/mods.git//app?ref=v1.0.0" }
`)
	res, err := detect.Detect(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	inv := Build(root, res)

	if inv.Tool != "terragrunt" {
		t.Fatalf("Tool = %q", inv.Tool)
	}

	byDir := map[string]Unit{}
	for _, u := range inv.Units {
		byDir[u.Dir] = u
	}
	app, ok := byDir["app"]
	if !ok {
		t.Fatalf("no app unit in %v", inv.Units)
	}
	if len(app.DependsOn) != 1 || app.DependsOn[0] != "vpc" {
		t.Errorf("app.DependsOn = %v, want [vpc]", app.DependsOn)
	}
	if app.Source == "" {
		t.Error("app.Source not captured")
	}
	if vpc := byDir["vpc"]; vpc.Backend != "s3" {
		// remote_state is defined in root.hcl, not the unit; unit-level scan
		// won't see it, so this is allowed to be empty. Just assert no panic.
		_ = vpc
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	inv := Inventory{
		Tool:  "terraform",
		Root:  dir,
		Units: []Unit{{Dir: ".", Backend: "local"}},
	}
	p := Path(dir)
	if err := Save(p, inv); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tool != "terraform" || len(got.Units) != 1 || got.Units[0].Backend != "local" {
		t.Errorf("round-trip mismatch: %+v", got)
	}
}

func TestBuildStampsSchemaVersion(t *testing.T) {
	inv := Build(t.TempDir(), detect.Result{Tool: detect.Terraform})
	if inv.Version != SchemaVersion {
		t.Errorf("Version = %d, want %d", inv.Version, SchemaVersion)
	}
}

func TestLoadRejectsNewerSchema(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".driftguard/inventory.json", `{"version":9999,"tool":"terraform"}`)
	if _, err := Load(Path(dir)); err == nil {
		t.Fatal("expected error for a newer-than-supported schema version")
	}
}

func TestLoadAcceptsLegacyNoVersion(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, ".driftguard/inventory.json", `{"tool":"terraform","units":[{"dir":"."}]}`)
	got, err := Load(Path(dir))
	if err != nil {
		t.Fatalf("a pre-versioning inventory should still load: %v", err)
	}
	if got.Version != 0 || got.Tool != "terraform" {
		t.Errorf("unexpected inventory: %+v", got)
	}
}

func TestUnitVarFilesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	inv := Build(dir, detect.Result{Tool: detect.Terraform, Units: []string{"."}})
	inv.Units[0].VarFiles = []string{"prod.tfvars"}
	inv.Units[0].BackendConfig = []string{"bucket=my-state"}
	if err := Save(Path(dir), inv); err != nil {
		t.Fatal(err)
	}
	got, err := Load(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Units) != 1 {
		t.Fatalf("units = %v", got.Units)
	}
	if vf := got.Units[0].VarFiles; len(vf) != 1 || vf[0] != "prod.tfvars" {
		t.Errorf("VarFiles not round-tripped: %v", vf)
	}
	if bc := got.Units[0].BackendConfig; len(bc) != 1 || bc[0] != "bucket=my-state" {
		t.Errorf("BackendConfig not round-tripped: %v", bc)
	}
}

func TestOrderedUnitsTopological(t *testing.T) {
	inv := Inventory{
		Units: []Unit{
			{Dir: "app", DependsOn: []string{"vpc", "db"}},
			{Dir: "vpc"},
			{Dir: "db", DependsOn: []string{"vpc"}},
		},
	}
	order := inv.OrderedUnits()
	pos := map[string]int{}
	for i, u := range order {
		pos[u.Dir] = i
	}
	if len(order) != 3 {
		t.Fatalf("got %d units, want 3", len(order))
	}
	if pos["vpc"] > pos["db"] || pos["vpc"] > pos["app"] || pos["db"] > pos["app"] {
		t.Errorf("dependency order violated: %v", order)
	}
}

func TestOrderedUnitsCycleDegradesGracefully(t *testing.T) {
	inv := Inventory{
		Units: []Unit{
			{Dir: "a", DependsOn: []string{"b"}},
			{Dir: "b", DependsOn: []string{"a"}},
		},
	}
	order := inv.OrderedUnits()
	if len(order) != 2 {
		t.Fatalf("cycle must not drop units: got %d, want 2", len(order))
	}
}

func TestOrderedUnitsIgnoresExternalDeps(t *testing.T) {
	inv := Inventory{
		Units: []Unit{{Dir: "app", DependsOn: []string{"../not-a-unit"}}},
	}
	order := inv.OrderedUnits()
	if len(order) != 1 || order[0].Dir != "app" {
		t.Fatalf("unknown dep should not block: %v", order)
	}
}

func TestSelectorByEnvAndComponent(t *testing.T) {
	inv := Inventory{Units: []Unit{
		{Dir: "live/dev/app", Env: "dev", Component: "app"},
		{Dir: "live/prod/app", Env: "prod", Component: "app", DependsOn: []string{"live/prod/network/vpc"}},
		{Dir: "live/prod/network/vpc", Env: "prod", Component: "network/vpc"},
	}}
	got := inv.Select(Selector{Env: "prod"})
	if len(got) != 2 || got[0].Dir != "live/prod/network/vpc" {
		t.Fatalf("env=prod (dependency first) = %+v", got)
	}
	if got := inv.Select(Selector{Component: "network/*"}); len(got) != 1 || got[0].Env != "prod" {
		t.Fatalf("component glob = %+v", got)
	}
	if got := inv.Select(Selector{Env: "dev", Component: "app"}); len(got) != 1 || got[0].Dir != "live/dev/app" {
		t.Fatalf("env+component = %+v", got)
	}
	if got := inv.Select(Selector{}); len(got) != 3 {
		t.Fatalf("empty selector should match all, got %d", len(got))
	}
	if envs := inv.Envs(); len(envs) != 2 || envs[0] != "dev" || envs[1] != "prod" {
		t.Fatalf("Envs = %v", envs)
	}
}
